package repo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiromuraki.dev/content-service/internal/cache"
)

func newTestRepository(t *testing.T) *Repository {
	t.Helper()
	dir := t.TempDir()
	store, err := cache.Open(filepath.Join(dir, "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(dir, store)
}

func TestPutProbeOpenAndIdempotence(t *testing.T) {
	r := newTestRepository(t)
	ctx := context.Background()
	data := []byte("hello content repository")
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])

	md, created, err := r.Put(ctx, strings.NewReader(string(data)), sha)
	if err != nil || !created {
		t.Fatalf("Put = (%v, %v), want created=true, nil", md, err)
	}
	if md.SizeInBytes != int64(len(data)) || md.ContentType != "" {
		t.Fatalf("Put metadata = %+v, want size and an unresolved content type", md)
	}

	md.ContentType = "text/plain"
	if err := r.StoreMetadata(sha, md); err != nil {
		t.Fatalf("StoreMetadata: %v", err)
	}
	probe, err := r.Probe(ctx, sha)
	if err != nil || probe != md {
		t.Fatalf("Probe = (%+v, %v), want %+v", probe, err, md)
	}

	f, err := r.OpenRead(ctx, sha)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	_, created, err = r.Put(ctx, strings.NewReader("different bytes"), sha)
	if err != nil || created {
		t.Fatalf("second Put created=%v err=%v, want false, nil", created, err)
	}

	if err := os.Remove(r.GetURI(sha)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Probe(ctx, sha); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Probe after delete = %v, want ErrNotFound", err)
	}
}

func TestPutHashMismatchLeavesNoTrace(t *testing.T) {
	r := newTestRepository(t)
	ctx := context.Background()
	data := []byte("actual content")
	actual := sha256.Sum256(data)
	claimed := strings.Repeat("0", 64)

	_, _, err := r.Put(ctx, strings.NewReader(string(data)), claimed)
	var mismatch *HashMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("Put error = %v, want HashMismatchError", err)
	}
	if mismatch.Expected != claimed || mismatch.Actual != hex.EncodeToString(actual[:]) {
		t.Fatalf("mismatch = %+v", mismatch)
	}

	if _, err := os.Stat(r.GetURI(claimed)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mismatched blob exists: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(r.dataDir, "temp"))
	if err == nil {
		for _, e := range entries {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}
