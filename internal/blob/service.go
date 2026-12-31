// Package blob implements immutable originals and disposable thumbnail objects.
package blob

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"time"

	"golang.org/x/sync/singleflight"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/namespace"
	"hiromuraki.dev/content-service/internal/repo"
)

var (
	ErrMismatch         = errors.New("unexpected content digest")
	ErrInvalidThumbnail = errors.New("invalid thumbnail response")
)

// ThumbnailSpec is a validated {width}x{height}@{quality} value.
type ThumbnailSpec struct {
	Raw     string
	Width   int
	Height  int
	Quality int
}

// thumbnailSpecPattern accepts the following grammar:
// {width}x{height}@{quality}, no leading zeros, width/height in [1,2048], quality in [1,100].
var thumbnailSpecPattern = regexp.MustCompile(`\A([1-9][0-9]*)x([1-9][0-9]*)@([1-9][0-9]{0,2})\z`)

// ParseThumbnailSpec validates the spec syntax and its numeric ranges.
func ParseThumbnailSpec(raw string) (ThumbnailSpec, bool) {
	var spec ThumbnailSpec
	m := thumbnailSpecPattern.FindStringSubmatch(raw)
	if m == nil {
		return spec, false
	}
	w, err1 := strconv.Atoi(m[1])
	h, err2 := strconv.Atoi(m[2])
	quality, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return spec, false
	}
	if w < 1 || w > 2048 || h < 1 || h > 2048 || quality < 1 || quality > 100 {
		return spec, false
	}
	return ThumbnailSpec{Raw: raw, Width: w, Height: h, Quality: quality}, true
}

type Service struct {
	store           *repo.Repository
	client          *media.Client
	thumbs, uploads singleflight.Group
	compute, ingest chan struct{}
}

func NewService(store *repo.Repository, client *media.Client) *Service {
	return &Service{store: store, client: client, compute: make(chan struct{}, 32), ingest: make(chan struct{}, 8)}
}

func blobKey(ns namespace.Name, sha string) string { return ns.String() + "/" + sha }

func (s *Service) Ready(ctx context.Context) error { return s.store.Ready(ctx) }
func (s *Service) Head(ctx context.Context, ns namespace.Name, sha string) (repo.Metadata, error) {
	return s.store.Head(ctx, blobKey(ns, sha))
}
func (s *Service) Download(ctx context.Context, ns namespace.Name, sha string) (string, error) {
	return s.store.Download(ctx, blobKey(ns, sha))
}

func (s *Service) Thumbnail(ctx context.Context, ns namespace.Name, sha string, spec ThumbnailSpec) (string, error) {
	key := "_cache/" + blobKey(ns, sha) + "/thumbnail/" + spec.Raw + ".webp"
	err := sharedDo(ctx, &s.thumbs, key, 3*time.Minute, func(ctx context.Context) error {
		if _, err := s.store.Head(ctx, key); !errors.Is(err, repo.ErrMissing) {
			return err
		}
		select {
		case s.compute <- struct{}{}:
			defer func() { <-s.compute }()
		case <-ctx.Done():
			return ctx.Err()
		}
		md, err := s.Head(ctx, ns, sha)
		if err != nil {
			return err
		}
		source, err := s.store.Source(ctx, blobKey(ns, sha))
		if err != nil {
			return err
		}
		data, err := s.client.Thumbnail(ctx, media.Source(source), md.Type, spec.Width, spec.Height, spec.Quality)
		if err != nil {
			return err
		}
		if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
			return ErrInvalidThumbnail
		}
		err = s.store.Create(ctx, key, bytes.NewReader(data), int64(len(data)), "image/webp", digest(data))
		if errors.Is(err, repo.ErrExists) {
			return nil
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return s.store.Download(ctx, key)
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func (s *Service) sniff(ctx context.Context, f *os.File, size int64, name string) (string, error) {
	if size == 0 {
		return media.DefaultContentType, nil
	}
	prefix := make([]byte, min(size, media.SniffLength))
	if _, err := f.ReadAt(prefix, 0); err != nil {
		return "", err
	}
	typ, err := s.client.Sniff(ctx, prefix, name)
	if err != nil {
		return "", fmt.Errorf("type detection unavailable: %v", err)
	}
	return typ, nil
}

// Each request verifies its own bytes before joining the shared commit. Do
// not let a different request's valid body hide a digest mismatch.
func (s *Service) Upload(ctx context.Context, ns namespace.Name, sha, name string, body io.Reader) (bool, error) {
	select {
	case s.ingest <- struct{}{}:
		defer func() { <-s.ingest }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	f, err := os.CreateTemp("", "cs-upload-*")
	if err != nil {
		return false, err
	}
	defer func() {
		if err := f.Close(); err != nil {
			slog.Warn("closing upload file failed", "error", err)
		}
		if err := os.Remove(f.Name()); err != nil {
			slog.Warn("removing upload file failed", "error", err)
		}
	}()
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, h), body)
	if err != nil {
		return false, err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != sha {
		return false, ErrMismatch
	}
	key := blobKey(ns, sha)
	created := false
	// Do is synchronous: the leader owns f until the S3 request has finished.
	_, err, _ = s.uploads.Do(key, func() (any, error) {
		commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer cancel()
		if _, err := s.store.Head(commit, key); !errors.Is(err, repo.ErrMissing) {
			return nil, err
		}
		typ, err := s.sniff(commit, f, size, name)
		if err != nil {
			return nil, err
		}
		err = s.store.Create(commit, key, io.NewSectionReader(f, 0, size), size, typ, sha)
		if errors.Is(err, repo.ErrExists) {
			return nil, nil
		}
		created = err == nil
		return nil, err
	})
	return created, err
}

// A caller may leave independently. Bound shared work even if all callers leave.
func sharedDo(ctx context.Context, group *singleflight.Group, key string, timeout time.Duration, fn func(context.Context) error) error {
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result := group.DoChan(key, func() (any, error) {
		work, stop := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer stop()
		return nil, fn(work)
	})
	select {
	case r := <-result:
		return r.Err
	case <-wait.Done():
		return wait.Err()
	}
}
