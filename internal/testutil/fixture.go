// Package testutil provides common helpers for tests.
package testutil

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// CopyFixture makes an independent copy of a small, read-only fixture tree.
// The fixture contains directories and regular files. Keep its file modes
// and never share inodes between the original and a test's writable copy.
func CopyFixture(dst, src string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Mkdir(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("fixture entry %s is not a regular file", rel)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, content, info.Mode().Perm())
	})
}
