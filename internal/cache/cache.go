// Package cache is the persistent key/value store used for metadata, thumbnails
// and computed properties.
package cache

import (
	"fmt"
	"os"
	"runtime"
	"time"

	bolt "go.etcd.io/bbolt"
)

var bucket = []byte("cache")

// bbolt rejects empty keys. Prefix every key so the empty string is a valid,
// unambiguous cache key, as it is in the .NET cache contract.
func encodeKey(key string) []byte {
	return append([]byte{0}, key...)
}

const readyProbeKey = "__readyz_probe"

// Store is a bbolt-backed byte key/value store. It is safe for concurrent use.
type Store struct {
	db   *bolt.DB
	path string
}

// Open opens (creating if necessary) the cache database at path.
func Open(path string) (*Store, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 3 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open cache db: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("tighten cache db permissions: %w", err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(bucket)
		return err
	}); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize cache bucket: %w", err)
	}
	return &Store{db: db, path: path}, nil
}

// Get returns a copy of the value for key, or nil when the key is absent.
func (s *Store) Get(key string) ([]byte, error) {
	var out []byte
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		if b == nil {
			return nil
		}
		if v := b.Get(encodeKey(key)); v != nil {
			// A zero-length value is present: keep the result non-nil so callers
			// can distinguish it from a missing key.
			out = make([]byte, len(v))
			copy(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("cache get %q: %w", key, err)
	}
	return out, nil
}

// Put writes key, overwriting any previous value.
func (s *Store) Put(key string, value []byte) error {
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucket).Put(encodeKey(key), value)
	}); err != nil {
		return fmt.Errorf("cache put %q: %w", key, err)
	}
	return nil
}

// Close releases the database file.
func (s *Store) Close() error { return s.db.Close() }

// CheckReady verifies the database file's permissions and that the cache bucket
// can be written, read back, and cleaned up.
func (s *Store) CheckReady() error {
	info, err := os.Stat(s.path)
	if err != nil {
		return fmt.Errorf("stat cache db: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cache db is not a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("cache db permissions are %04o, want 0600", info.Mode().Perm())
	}
	err = s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		if b == nil {
			return fmt.Errorf("cache bucket is missing")
		}
		key := encodeKey(readyProbeKey)
		if err := b.Put(key, []byte("ready")); err != nil {
			return err
		}
		if got := b.Get(key); string(got) != "ready" {
			return fmt.Errorf("cache probe read-back mismatch")
		}
		return b.Delete(key)
	})
	if err != nil {
		return fmt.Errorf("cache readiness probe: %w", err)
	}
	return nil
}
