package blob

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"hiromuraki.dev/content-service/internal/cache"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/repo"
)

func TestProbeRefreshesIncompleteMetadataCache(t *testing.T) {
	dir := t.TempDir()
	store, err := cache.Open(filepath.Join(dir, "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	data := []byte("cache metadata refresh")
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	path := filepath.Join(dir, "blob", sha[:2], sha[2:4], sha)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash between the two metadata writes: content type is
	// present, while size is missing. The .NET probe re-sniffs the whole pair.
	if err := store.Put(sha+":metadata:content_type", []byte("image/png")); err != nil {
		t.Fatal(err)
	}

	var sniffCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/file/type" {
			http.NotFound(w, r)
			return
		}
		sniffCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"contentType":"text/plain"}`)
	}))
	t.Cleanup(server.Close)
	client, err := media.NewClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	service := NewService(repo.New(dir, store), store, client)
	md, err := service.Probe(context.Background(), sha, func(string) media.Source {
		return media.Source("http://source.invalid/" + sha)
	})
	if err != nil {
		t.Fatal(err)
	}
	if md.ContentType != "text/plain" || md.SizeInBytes != int64(len(data)) {
		t.Fatalf("Probe metadata = %+v", md)
	}
	if got := sniffCalls.Load(); got != 1 {
		t.Fatalf("sniff calls = %d, want 1", got)
	}
	contentType, _ := store.Get(sha + ":metadata:content_type")
	if string(contentType) != "text/plain" {
		t.Fatalf("refreshed content type = %q", contentType)
	}
	size, _ := store.Get(sha + ":metadata:size_in_bytes")
	if len(size) != 8 || binary.BigEndian.Uint64(size) != uint64(len(data)) {
		t.Fatalf("refreshed size = %v", size)
	}
}
