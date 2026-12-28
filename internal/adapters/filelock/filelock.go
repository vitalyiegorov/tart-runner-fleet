// Package filelock is one host's exclusive right to act, held as a kernel file
// lock (ADR 0106).
//
// The kernel ties the lock to the open file and closes it with the process, so
// it needs no renewal, no clock and no disk write, and it is free the instant
// its holder dies.
package filelock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ErrHeld reports that another open file, normally another process, holds the lock.
var ErrHeld = errors.New("file lock is held")

// Lock is a held lock. It lasts until Close or the end of the process. It keeps
// the bare descriptor because the garbage collector closes a forgotten os.File,
// and a caller may hold this lock until exit by never closing it.
type Lock struct {
	descriptor int
	inode      uint64
}

// TryAcquire takes the exclusive lock on path without waiting. The file is
// created if absent and is never removed: deleting it would let a second holder
// lock a new file under the same name.
func TryAcquire(path string) (*Lock, error) {
	var descriptor int
	if err := uninterrupted(func() (err error) {
		descriptor, err = syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
		return err
	}); err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	err := uninterrupted(func() error { return syscall.Flock(descriptor, syscall.LOCK_EX|syscall.LOCK_NB) })
	var stat syscall.Stat_t
	if err == nil {
		err = syscall.Fstat(descriptor, &stat)
	}
	if err == nil {
		return &Lock{descriptor: descriptor, inode: stat.Ino}, nil
	}
	_ = syscall.Close(descriptor)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = ErrHeld
	}
	return nil, fmt.Errorf("lock file: %w", err)
}

// RemoveDirectory deletes a directory in which the caller holds a lock. The directory
// first gets another name, in one step, so whoever takes the lock next starts in a
// directory of their own.
func RemoveDirectory(path string) error {
	removed := path + ".removed"
	if err := errors.Join(os.RemoveAll(removed), os.Rename(path, removed)); err != nil {
		return err
	}
	if err := os.RemoveAll(removed); err != nil {
		return fmt.Errorf("delete %s: %w", removed, err)
	}
	return nil
}

// Inode names the locked file itself rather than its path: a file that replaced
// it has another number for as long as this lock is held.
func (l *Lock) Inode() uint64 { return l.inode }

// Close releases the lock. Call it at most once: the kernel may give the
// descriptor's number to another file right after.
func (l *Lock) Close() error { return syscall.Close(l.descriptor) }

// uninterrupted repeats a system call that a signal cut short.
func uninterrupted(call func() error) error {
	for {
		if err := call(); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
