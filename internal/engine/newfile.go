package engine

// Putting a file where none may be replaced: what a clone moves into its target
// and what an archive export falls back to when the file system has no hard
// links.

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// linkUnavailable says whether a failed os.Link is worth retrying as a copy.
// File systems report "no hard links here" in too many ways to list, so only
// the errors that clearly mean something else are left out.
func linkUnavailable(err error) bool {
	return !errors.Is(err, fs.ErrExist) && !errors.Is(err, syscall.ENOSPC) && !errors.Is(err, syscall.EDQUOT)
}

// copyNewFile creates dst, which must not exist, and copies src into it. It
// never replaces anything, and on failure it removes the file it created.
func copyNewFile(ctx context.Context, dst string, src io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, contextReader{ctx, src})
	if err == nil {
		err = f.Chmod(mode)
	}
	// Taken while the file is open, to remove only our own file.
	created, statErr := f.Stat()
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil && statErr == nil {
		if now, e := os.Lstat(dst); e == nil && os.SameFile(created, now) {
			_ = os.Remove(dst)
		}
	}
	return err
}

// contextReader stops a copy when its context is cancelled.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
