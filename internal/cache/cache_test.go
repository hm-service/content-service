package cache

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCheckReady(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.CheckReady(); err != nil {
		t.Fatalf("CheckReady: %v", err)
	}
	value, err := store.Get(readyProbeKey)
	if err != nil {
		t.Fatal(err)
	}
	if value != nil {
		t.Fatalf("probe key left in cache: %q", value)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("cache db mode = %04o, want 0600", got)
		}
	}
}

func TestCheckReadyAfterClose(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckReady(); err == nil {
		t.Fatal("CheckReady succeeded after Close")
	}
}
