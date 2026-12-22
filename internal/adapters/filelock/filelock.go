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

// Lock is a held lock. It lasts until Close or the end of the process.
type Lock struct {
	file  *os.File
	inode uint64
}

// TryAcquire takes the exclusive lock on path without waiting. The file is
// created if absent and is never removed: deleting it would let a second holder
// lock a new file under the same name.
func TryAcquire(path string) (*Lock, error) {
	// #nosec G304 G703 -- the path is derived from the operator-controlled database path.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	descriptor := int(file.Fd()) // #nosec G115 -- a file descriptor fits an int.
	for {
		err = syscall.Flock(descriptor, syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	var stat syscall.Stat_t
	if err == nil {
		err = syscall.Fstat(descriptor, &stat)
	}
	if err == nil {
		return &Lock{file: file, inode: stat.Ino}, nil
	}
	_ = file.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, ErrHeld
	}
	return nil, fmt.Errorf("lock file: %w", err)
}

// Inode names the locked file itself rather than its path: a file that replaced
// it has another number for as long as this lock is held.
func (l *Lock) Inode() uint64 { return l.inode }

// Close releases the lock.
func (l *Lock) Close() error { return l.file.Close() }
