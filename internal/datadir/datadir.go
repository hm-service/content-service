// Package datadir prepares and probes the content service's data directory.
package datadir

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

const (
	privateDirMode  = 0o700
	privateFileMode = 0o600
)

// Prepare creates the data directory and its temporary upload directory, then
// tightens permissions for everything already in the tree.
func Prepare(root string) error {
	for _, dir := range []string{root, filepath.Join(root, "temp")} {
		if err := os.MkdirAll(dir, privateDirMode); err != nil {
			return fmt.Errorf("create data directory: %w", err)
		}
	}

	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch mode := entry.Type(); {
		case mode.IsDir():
			return os.Chmod(path, privateDirMode)
		case mode.IsRegular():
			return os.Chmod(path, privateFileMode)
		default:
			return nil
		}
	})
	if err != nil {
		return fmt.Errorf("tighten data directory permissions: %w", err)
	}
	return nil
}

// Check verifies the data directory's permissions and that a file can be
// created, written, read back, and removed.
func Check(root string) error {
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("stat data directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("data directory is not a directory")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("data directory permissions are %04o, want 0700", info.Mode().Perm())
	}
	return probe(root)
}

func probe(root string) error {
	f, err := os.CreateTemp(root, "__probe-*")
	if err != nil {
		return fmt.Errorf("create data directory probe: %w", err)
	}
	name := f.Name()
	removed := false
	defer func() {
		if !removed {
			_ = os.Remove(name)
		}
	}()

	if _, err := f.WriteString("ready"); err != nil {
		_ = f.Close()
		return fmt.Errorf("write data directory probe: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close data directory probe: %w", err)
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return fmt.Errorf("read data directory probe: %w", err)
	}
	if string(data) != "ready" {
		return fmt.Errorf("data directory probe read back unexpected bytes")
	}
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("remove data directory probe: %w", err)
	}
	removed = true
	return nil
}
