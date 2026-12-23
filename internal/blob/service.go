// Package blob implements the content service's business operations:
// probing, uploading, thumbnail generation and computed properties.
package blob

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
	"hiromuraki.dev/content-service/internal/cache"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/repo"
)

const (
	thumbnailBudget = 180 * time.Second
	thumbnailWait   = 181 * time.Second
	computedBudget  = 300 * time.Second
	computedWait    = 301 * time.Second
	uploadWait      = 10 * time.Minute

	codeNotFound                     = "NotFoundError"
	codeTimeout                      = "TimeoutError"
	codeBadFile                      = "BadFileError"
	codeUnableToGenerateThumbnail    = "UnableToGenerateThumbnailError"
	codeUnknownComputedProperty      = "UnknownComputedPropertyError"
	codeIncompatibleComputedProperty = "IncompatibleComputedPropertyError"
)

var (
	failedThumbnailMark      = []byte("THUMBFAIL")
	incompatibleComputedMark = []byte{0xFF, 0xFF}
)

// Error is a domain error with the HTTP problem-details information attached.
// MessageKey and MessageArgs are localized by the HTTP layer.
type Error struct {
	Status      int
	Code        string
	MessageKey  string
	MessageArgs []any
	Payload     any
}

func (e *Error) Error() string { return e.Code }

func notFound(sha string) *Error {
	return &Error{Status: 404, Code: codeNotFound, MessageKey: "error.blob.not_found", Payload: map[string]string{"sha256": sha}}
}

func timeout() *Error {
	return &Error{Status: 503, Code: codeTimeout, MessageKey: "error.timeout"}
}

func badFile(expected, actual string) *Error {
	return &Error{Status: 422, Code: codeBadFile, MessageKey: "error.blob.bad_file",
		Payload: map[string]string{"expectedHash": expected, "actualHash": actual}}
}

func unableToGenerateThumbnail(sha string) *Error {
	return &Error{Status: 422, Code: codeUnableToGenerateThumbnail, MessageKey: "error.blob.thumbnail_unavailable",
		Payload: map[string]string{"sha256": sha}}
}

func unknownComputedProperty(sha, property string) *Error {
	return &Error{Status: 422, Code: codeUnknownComputedProperty, MessageKey: "error.blob.unknown_property",
		Payload: map[string]string{"sha256": sha, "property": property}}
}

func incompatibleComputedProperty(sha, property string) *Error {
	return &Error{Status: 422, Code: codeIncompatibleComputedProperty, MessageKey: "error.blob.incompatible_property",
		Payload: map[string]string{"sha256": sha, "property": property}}
}

// ThumbnailSpec is a validated {width}x{height}q{quality} value.
type ThumbnailSpec struct {
	Raw     string
	Width   int
	Height  int
	Quality int
}

// thumbnailSpecPattern mirrors the .NET ThumbnailSpec schema:
// {width}x{height}q{quality}, no leading zeros, width/height in [1,2048], quality in [1,100].
var thumbnailSpecPattern = regexp.MustCompile(`\A([1-9][0-9]*)x([1-9][0-9]*)q([1-9][0-9]{0,2})\z`)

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

func supportedProperty(property string) bool {
	switch property {
	case "md5", "sha1", "phash", "ahash":
		return true
	}
	return false
}

// Service holds the shared single-flight groups, semaphore and dependencies.
type Service struct {
	store  *repo.Repository
	cache  *cache.Store
	client *media.Client

	computeSem chan struct{}
	thumbSF    *singleflight.Group
	computeSF  *singleflight.Group
	uploadSF   *singleflight.Group
}

type thumbOutcome struct{ data []byte }
type computedOutcome struct{ value string }
type uploadOutcome struct {
	md      repo.Metadata
	created bool
}

// NewService returns a Service.
func NewService(store *repo.Repository, c *cache.Store, client *media.Client) *Service {
	return &Service{
		store:      store,
		cache:      c,
		client:     client,
		computeSem: make(chan struct{}, 32),
		thumbSF:    &singleflight.Group{},
		computeSF:  &singleflight.Group{},
		uploadSF:   &singleflight.Group{},
	}
}

// CheckCache verifies that the metadata and derived-result cache is usable.
func (s *Service) CheckCache() error { return s.cache.CheckReady() }

func mapRepoError(sha string, err error) error {
	if errors.Is(err, repo.ErrNotFound) {
		return notFound(sha)
	}
	return err
}

// Probe checks existence and returns the blob's metadata. Like the .NET
// repository probe it refreshes both metadata cache entries on every call; a
// missing content type is classified by the media service through the signed
// raw URL and falls back to application/octet-stream.
func (s *Service) Probe(ctx context.Context, sha string, source media.SourceFunc) (repo.Metadata, error) {
	md, err := s.store.Probe(ctx, sha)
	if err != nil {
		return repo.Metadata{}, mapRepoError(sha, err)
	}
	md, err = s.fillContentType(ctx, sha, md, source, "")
	if err != nil {
		return repo.Metadata{}, err
	}
	if err := s.store.StoreMetadata(sha, md); err != nil {
		return repo.Metadata{}, err
	}
	return md, nil
}

// fillContentType asks the media service for the source's type when the
// metadata cache does not have one. Classification failures fall back to the
// default content type.
func (s *Service) fillContentType(ctx context.Context, sha string, md repo.Metadata, source media.SourceFunc, fileName string) (repo.Metadata, error) {
	if md.ContentType != "" {
		return md, nil
	}
	contentType, err := s.client.Sniff(ctx, source(sha), fileName)
	if err != nil {
		contentType = media.DefaultContentType
	}
	md.ContentType = contentType
	return md, nil
}

// OpenContent opens the original bytes after verifying existence anew.
func (s *Service) OpenContent(ctx context.Context, sha string, source media.SourceFunc) (*os.File, repo.Metadata, error) {
	md, err := s.Probe(ctx, sha, source)
	if err != nil {
		return nil, repo.Metadata{}, err
	}
	f, err := s.store.OpenRead(ctx, sha)
	if err != nil {
		return nil, repo.Metadata{}, mapRepoError(sha, err)
	}
	return f, md, nil
}

// OpenRawContent opens the original bytes without reading metadata. The media
// service fetches a signed URL pointing here, so this path must not sniff the
// source and recurse back into the media service.
func (s *Service) OpenRawContent(ctx context.Context, sha string) (*os.File, error) {
	f, err := s.store.OpenRead(ctx, sha)
	if err != nil {
		return nil, mapRepoError(sha, err)
	}
	return f, nil
}

func (s *Service) acquireCompute(ctx context.Context) error {
	select {
	case s.computeSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return timeout()
	}
}

func (s *Service) releaseCompute() { <-s.computeSem }

// cacheIfAbsent mirrors the .NET cache usage: after computing, only fill the
// key when nobody has stored a value for it yet.
func (s *Service) cacheIfAbsent(key string, value []byte) error {
	existing, err := s.cache.Get(key)
	if err != nil {
		return err
	}
	if existing != nil {
		return nil
	}
	return s.cache.Put(key, value)
}

func timeoutIfCanceled(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return timeout()
	}
	return err
}

func cachedThumbnail(sha string, data []byte) ([]byte, error) {
	if bytes.Equal(data, failedThumbnailMark) {
		return nil, unableToGenerateThumbnail(sha)
	}
	return data, nil
}

// GetThumbnail returns the WebP thumbnail for sha and spec, generating and
// caching it once when cold.
func (s *Service) GetThumbnail(ctx context.Context, sha string, spec ThumbnailSpec, source media.SourceFunc) ([]byte, error) {
	if _, err := s.Probe(ctx, sha, source); err != nil {
		return nil, err
	}

	key := sha + ":thumbnail:" + spec.Raw
	if cached, err := s.cache.Get(key); err != nil {
		return nil, err
	} else if cached != nil {
		return cachedThumbnail(sha, cached)
	}

	out, _, err := sharedDo(ctx, s.thumbSF, "thumbnail:"+sha+":"+spec.Raw, thumbnailWait, func(fctx context.Context) (thumbOutcome, error) {
		bctx, cancel := context.WithTimeout(fctx, thumbnailBudget)
		defer cancel()
		data, err := s.generateThumbnail(bctx, sha, spec, source)
		if err != nil {
			var be *Error
			if errors.As(err, &be) && be.Code == codeUnableToGenerateThumbnail {
				if putErr := s.cacheIfAbsent(key, failedThumbnailMark); putErr != nil {
					return thumbOutcome{}, putErr
				}
			}
			return thumbOutcome{}, err
		}
		if putErr := s.cacheIfAbsent(key, data); putErr != nil {
			return thumbOutcome{}, putErr
		}
		return thumbOutcome{data: data}, nil
	})
	if err != nil {
		return nil, timeoutIfCanceled(err)
	}
	return out.data, nil
}

func (s *Service) generateThumbnail(ctx context.Context, sha string, spec ThumbnailSpec, source media.SourceFunc) ([]byte, error) {
	if err := s.acquireCompute(ctx); err != nil {
		return nil, err
	}
	defer s.releaseCompute()

	md, err := s.Probe(ctx, sha, source)
	if err != nil {
		return nil, err
	}
	data, err := s.client.Thumbnail(ctx, source(sha), md.ContentType, spec.Width, spec.Height, spec.Quality)
	if err != nil {
		switch {
		case errors.Is(err, media.ErrNotFound):
			return nil, notFound(sha)
		case errors.Is(err, media.ErrUnprocessable):
			return nil, unableToGenerateThumbnail(sha)
		default:
			return nil, timeout()
		}
	}
	return data, nil
}

func cachedComputed(sha, property string, data []byte) (string, error) {
	if bytes.Equal(data, incompatibleComputedMark) {
		return "", incompatibleComputedProperty(sha, property)
	}
	return hex.EncodeToString(data), nil
}

// GetComputedProperty returns the lowercase hex value of a supported computed property.
func (s *Service) GetComputedProperty(ctx context.Context, sha, property string, source media.SourceFunc) (string, error) {
	if _, err := s.Probe(ctx, sha, source); err != nil {
		return "", err
	}
	if !supportedProperty(property) {
		return "", unknownComputedProperty(sha, property)
	}

	key := sha + ":" + property
	if cached, err := s.cache.Get(key); err != nil {
		return "", err
	} else if cached != nil {
		return cachedComputed(sha, property, cached)
	}

	out, _, err := sharedDo(ctx, s.computeSF, "computed:"+sha+":"+property, computedWait, func(fctx context.Context) (computedOutcome, error) {
		bctx, cancel := context.WithTimeout(fctx, computedBudget)
		defer cancel()
		raw, err := s.computeProperty(bctx, sha, property, source)
		if err != nil {
			var be *Error
			if errors.As(err, &be) && be.Code == codeIncompatibleComputedProperty {
				if putErr := s.cacheIfAbsent(key, incompatibleComputedMark); putErr != nil {
					return computedOutcome{}, putErr
				}
			}
			return computedOutcome{}, err
		}
		if putErr := s.cacheIfAbsent(key, raw); putErr != nil {
			return computedOutcome{}, putErr
		}
		return computedOutcome{value: hex.EncodeToString(raw)}, nil
	})
	if err != nil {
		return "", timeoutIfCanceled(err)
	}
	return out.value, nil
}

func (s *Service) computeProperty(ctx context.Context, sha, property string, source media.SourceFunc) ([]byte, error) {
	if err := s.acquireCompute(ctx); err != nil {
		return nil, err
	}
	defer s.releaseCompute()

	switch property {
	case "md5", "sha1":
		f, err := s.store.OpenRead(ctx, sha)
		if err != nil {
			return nil, mapRepoError(sha, err)
		}
		defer func() { _ = f.Close() }()
		var h io.Writer
		var sum func() []byte
		if property == "md5" {
			d := md5.New()
			h, sum = d, func() []byte { return d.Sum(nil) }
		} else {
			d := sha1.New()
			h, sum = d, func() []byte { return d.Sum(nil) }
		}
		if _, err := io.Copy(h, f); err != nil {
			return nil, timeout()
		}
		return sum(), nil
	default: // phash, ahash
		var value string
		var err error
		if property == "phash" {
			value, err = s.client.PerceptualHash(ctx, source(sha))
		} else {
			value, err = s.client.AverageHash(ctx, source(sha))
		}
		if err != nil {
			switch {
			case errors.Is(err, media.ErrNotFound):
				return nil, notFound(sha)
			case errors.Is(err, media.ErrUnprocessable):
				return nil, incompatibleComputedProperty(sha, property)
			default:
				return nil, timeout()
			}
		}
		hash, err := hex.DecodeString(value)
		if err != nil {
			return nil, timeout()
		}
		return hash, nil
	}
}

// UploadResult is the metadata plus whether this request created the blob.
type UploadResult struct {
	SizeInBytes int64
	ContentType string
	Created     bool
}

// Upload registers content at the claimed sha256. Existing content returns
// Created=false without reading body. Concurrent first uploads coalesce so that
// exactly one caller observes Created=true.
func (s *Service) Upload(ctx context.Context, sha, fileName string, body io.Reader, source media.SourceFunc) (UploadResult, error) {
	md, err := s.store.Probe(ctx, sha)
	if err == nil {
		md, err = s.fillContentType(ctx, sha, md, source, "")
		if err != nil {
			return UploadResult{}, err
		}
		if err := s.store.StoreMetadata(sha, md); err != nil {
			return UploadResult{}, err
		}
		return UploadResult{SizeInBytes: md.SizeInBytes, ContentType: md.ContentType}, nil
	}
	if !errors.Is(err, repo.ErrNotFound) {
		return UploadResult{}, mapRepoError(sha, err)
	}

	out, leader, err := sharedDo(ctx, s.uploadSF, sha, uploadWait, func(fctx context.Context) (uploadOutcome, error) {
		md, err := s.store.Probe(fctx, sha)
		if err == nil {
			md, err = s.fillContentType(fctx, sha, md, source, "")
			if err != nil {
				return uploadOutcome{}, err
			}
			if err := s.store.StoreMetadata(sha, md); err != nil {
				return uploadOutcome{}, err
			}
			return uploadOutcome{md: md}, nil
		}
		if !errors.Is(err, repo.ErrNotFound) {
			return uploadOutcome{}, mapRepoError(sha, err)
		}

		md, created, err := s.store.Put(fctx, body, sha)
		if err != nil {
			var mismatch *repo.HashMismatchError
			if errors.As(err, &mismatch) {
				return uploadOutcome{}, badFile(mismatch.Expected, mismatch.Actual)
			}
			return uploadOutcome{}, err
		}
		// PutAsync in the .NET implementation always sniffs a newly written blob
		// with the uploaded fileName, even when stale metadata was cached before.
		if created {
			md.ContentType = ""
			md, err = s.fillContentType(fctx, sha, md, source, fileName)
		} else {
			md, err = s.fillContentType(fctx, sha, md, source, "")
		}
		if err != nil {
			return uploadOutcome{}, err
		}
		if err := s.store.StoreMetadata(sha, md); err != nil {
			return uploadOutcome{}, err
		}
		return uploadOutcome{md: md, created: created}, nil
	})
	if err != nil {
		return UploadResult{}, timeoutIfCanceled(err)
	}
	return UploadResult{
		SizeInBytes: out.md.SizeInBytes,
		ContentType: out.md.ContentType,
		Created:     out.created && leader,
	}, nil
}

// sharedDo runs fn under x/sync/singleflight's duplicate suppression, giving
// each caller its own wait budget and cancellation. The factory runs on a
// context detached from the caller's cancellation so a caller that goes away
// cannot cancel work other callers are waiting for.
//
// The leader result reports whether this call executed the factory. It is
// tracked per call so the upload path can let exactly that caller claim 201.
func sharedDo[T any](
	ctx context.Context,
	group *singleflight.Group,
	key string,
	timeout time.Duration,
	fn func(context.Context) (T, error),
) (value T, leader bool, err error) {
	var zero T
	executed := &atomic.Bool{}
	resultCh := group.DoChan(key, func() (any, error) {
		executed.Store(true)
		factoryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		return fn(factoryCtx)
	})

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case result := <-resultCh:
		if result.Err != nil {
			return zero, false, result.Err
		}
		typed, ok := result.Val.(T)
		if !ok {
			return zero, false, fmt.Errorf("shared work returned %T, want %T", result.Val, zero)
		}
		return typed, executed.Load(), nil
	case <-ctx.Done():
		return zero, false, ctx.Err()
	case <-timer.C:
		return zero, false, context.DeadlineExceeded
	}
}
