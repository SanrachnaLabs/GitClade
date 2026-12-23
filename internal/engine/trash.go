package engine

import (
	"errors"
	"os"
	"syscall"
)

// With trash.keepDays at 0, maintain would take an entry that a delete or an
// undelete is still filling or emptying, and may yet have to put back. Such a
// command holds a shared lock on the entry's folder, and maintain an exclusive
// one while it removes it; neither waits for any other entry.

// holdTrash keeps maintain off the entry until release is called. It waits
// while maintain is removing it. An entry that isn't there needs no lock.
func holdTrash(entry string) (release func()) {
	folder, err := os.Open(entry)
	if err != nil {
		return func() {}
	}
	// Without flock on folders (some network disks) the command still runs.
	for errors.Is(syscall.Flock(int(folder.Fd()), syscall.LOCK_SH), syscall.EINTR) {
	}
	return func() { releaseTrash(folder) }
}

// claimTrash is maintain's side: ok is false while a command holds the entry.
func claimTrash(entry string) (release func(), ok bool) {
	folder, err := os.Open(entry)
	if err != nil {
		return func() {}, true // removing it reports what is wrong
	}
	if errors.Is(syscall.Flock(int(folder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK) {
		_ = folder.Close()
		return nil, false
	}
	return func() { releaseTrash(folder) }, true
}

// releaseTrash unlocks first: a process that another goroutine is just starting
// may hold a copy of the open folder, and would keep the lock a moment longer.
func releaseTrash(folder *os.File) {
	_ = syscall.Flock(int(folder.Fd()), syscall.LOCK_UN)
	_ = folder.Close()
}
