package datadir

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPrepareAndCheck(t *testing.T) {
	root := filepath.Join(t.TempDir(), "data")
	nested := filepath.Join(root, "blob", "aa")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(nested, "blob")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := Prepare(root); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := Check(root); err != nil {
		t.Fatalf("Check after Prepare: %v", err)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{root: 0o700, filepath.Join(root, "temp"): 0o700, nested: 0o700, file: 0o600} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Errorf("%s mode = %04o, want %04o", path, got, want)
			}
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "__probe-") {
			t.Fatalf("probe file left behind: %s", entry.Name())
		}
	}
}

func TestCheckRejectsMissingDirectory(t *testing.T) {
	if err := Check(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("Check accepted a missing directory")
	}
}

func TestCheckRejectsLooseDirectoryPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		return
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Check(root); err == nil {
		t.Fatal("Check accepted directory permissions 0755")
	}
}
