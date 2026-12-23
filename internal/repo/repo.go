// Package repo implements content-addressed blob storage under DATA_DIR.
package repo

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"hiromuraki.dev/content-service/internal/cache"
)

// ErrNotFound is returned when the content does not exist.
var ErrNotFound = errors.New("repository: blob not found")

// HashMismatchError reports that the uploaded bytes do not match the claimed sha256.
type HashMismatchError struct {
	Expected string
	Actual   string
}

func (e *HashMismatchError) Error() string {
	return "repository: sha256 mismatch: claimed " + e.Expected + ", got " + e.Actual
}

// Metadata is the stored description of a blob.
type Metadata struct {
	SizeInBytes int64
	ContentType string
}

// Repository stores blobs at DATA_DIR/blob/aa/bb/{sha256} and caches their metadata.
type Repository struct {
	dataDir string
	cache   *cache.Store
}

// New returns a Repository rooted at dataDir.
func New(dataDir string, c *cache.Store) *Repository {
	return &Repository{dataDir: dataDir, cache: c}
}

func (r *Repository) blobPath(sha string) string {
	return filepath.Join(r.dataDir, "blob", sha[:2], sha[2:4], sha)
}

// GetURI returns the local path of a blob. It does not check existence.
func (r *Repository) GetURI(sha string) string { return r.blobPath(sha) }

// Probe reports whether the blob exists. Metadata is returned only when both
// cache entries are present; a missing size entry also drops a cached content
// type so the service refreshes the complete pair, as the .NET repository does.
func (r *Repository) Probe(ctx context.Context, sha string) (Metadata, error) {
	path := r.blobPath(sha)
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Metadata{}, ErrNotFound
		}
		return Metadata{}, err
	}

	ctValue, err := r.cache.Get(sha + ":metadata:content_type")
	if err != nil {
		return Metadata{}, err
	}
	sizeValue, err := r.cache.Get(sha + ":metadata:size_in_bytes")
	if err != nil {
		return Metadata{}, err
	}
	if len(sizeValue) == 8 {
		return Metadata{
			SizeInBytes: int64(binary.BigEndian.Uint64(sizeValue)),
			ContentType: string(ctValue),
		}, nil
	}
	// The .NET repository treats either missing half of the cached metadata as a
	// miss and refreshes both halves through the media service. Leave the type
	// empty here so Service.Probe does the same instead of trusting half a row.
	return Metadata{SizeInBytes: info.Size()}, nil
}

// StoreMetadata persists the content type and byte size of an existing blob.
func (r *Repository) StoreMetadata(sha string, md Metadata) error {
	if err := r.cache.Put(sha+":metadata:content_type", []byte(md.ContentType)); err != nil {
		return err
	}
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(md.SizeInBytes))
	return r.cache.Put(sha+":metadata:size_in_bytes", size[:])
}

// OpenRead opens the blob for streaming.
func (r *Repository) OpenRead(ctx context.Context, sha string) (*os.File, error) {
	path := r.blobPath(sha)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return f, nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// Put streams src to a temporary file while hashing, verifies the claimed sha256,
// and atomically moves the file into its content-addressed location. The bool
// confirms that this call created the blob (false means it already existed).
// The returned Metadata may have an empty ContentType until the caller stores it.
func (r *Repository) Put(ctx context.Context, src io.Reader, sha string) (Metadata, bool, error) {
	path := r.blobPath(sha)
	if _, err := os.Stat(path); err == nil {
		md, err := r.Probe(ctx, sha)
		return md, false, err
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Metadata{}, false, err
	}

	tempDir := filepath.Join(r.dataDir, "temp")
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		return Metadata{}, false, err
	}
	tmp, err := os.CreateTemp(tempDir, sha+"-")
	if err != nil {
		return Metadata{}, false, err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, hasher), ctxReader{ctx: ctx, r: src}); err != nil {
		_ = tmp.Close()
		return Metadata{}, false, err
	}
	if err := tmp.Close(); err != nil {
		return Metadata{}, false, err
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != sha {
		return Metadata{}, false, &HashMismatchError{Expected: sha, Actual: actual}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Metadata{}, false, err
	}
	// Someone else may have committed the same blob while we were writing.
	if _, err := os.Stat(path); err == nil {
		md, err := r.Probe(ctx, sha)
		return md, false, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return Metadata{}, false, fmt.Errorf("commit blob: %w", err)
	}
	committed = true

	md, err := r.Probe(ctx, sha)
	if err != nil {
		return Metadata{}, false, err
	}
	return md, true, nil
}
