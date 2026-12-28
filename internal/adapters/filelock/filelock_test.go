package filelock

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const helperPath = "FILELOCK_TEST_PATH"

// TestHelperHoldsLock is not a test of its own: it is the other process.
func TestHelperHoldsLock(t *testing.T) {
	path := os.Getenv(helperPath)
	if path == "" {
		t.Skip("runs only as the child of TestAKilledHolderFreesTheLock")
	}
	if _, err := TryAcquire(path); err != nil {
		t.Fatal(err)
	}
	// A guest outlives the controller that started it, and must not keep its lock.
	guest := exec.Command("sleep", "60")
	if err := guest.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Printf("held %d\n", guest.Process.Pid)
	time.Sleep(time.Minute)
}

// The property the lease row could never give: a holder that is killed, with no
// chance to release anything, blocks nobody, not even through a surviving child.
func TestAKilledHolderFreesTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authority.lock")
	child := exec.Command(os.Args[0], "-test.run=^TestHelperHoldsLock$")
	child.Env = append(os.Environ(), helperPath+"="+path)
	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	var guest int
	if _, err := fmt.Fscanf(output, "held %d\n", &guest); err != nil {
		_ = child.Process.Kill()
		t.Fatalf("child did not report its lock: %v", err)
	}
	defer func() { _ = syscall.Kill(guest, syscall.SIGKILL) }()
	if _, err := TryAcquire(path); !errors.Is(err, ErrHeld) {
		t.Errorf("lock held by a live process: err = %v, want ErrHeld", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	lock, err := TryAcquire(path)
	if err != nil {
		t.Fatalf("lock of a killed process was not free: %v", err)
	}
	if err := syscall.Kill(guest, 0); err != nil {
		t.Fatalf("the guest did not outlive the lock holder: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCloseFreesTheLockAndKeepsThePrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authority.lock")
	first, err := TryAcquire(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryAcquire(path); !errors.Is(err, ErrHeld) {
		t.Fatalf("second holder err = %v, want ErrHeld", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lock file after release: %v, %v", info, err)
	}
	second, err := TryAcquire(path)
	if err != nil {
		t.Fatalf("released lock was not free: %v", err)
	}
	_ = second.Close()
}

func TestAnUnusablePathIsNotAHeldLock(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(directory, "absent", "authority.lock"), link} {
		if _, err := TryAcquire(path); err == nil || errors.Is(err, ErrHeld) {
			t.Fatalf("TryAcquire(%s) = %v, want an open failure", path, err)
		}
	}
}

func TestAReplacedLockFileIsAnotherLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authority.lock")
	first, err := TryAcquire(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	replaced, err := TryAcquire(path)
	if err != nil {
		t.Fatal(err)
	}
	if first.Inode() == replaced.Inode() {
		t.Fatalf("two files share the identity %d", first.Inode())
	}
	_ = replaced.Close()
	again, err := TryAcquire(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if again.Inode() != replaced.Inode() {
		t.Fatalf("one file has the identities %d and %d", replaced.Inode(), again.Inode())
	}
}

// A daemon that must keep its authority until it exits simply never calls Close.
// The garbage collector must not close the lock for it.
func TestAForgottenLockStaysHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authority.lock")
	if _, err := TryAcquire(path); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := TryAcquire(path); !errors.Is(err, ErrHeld) {
		t.Fatalf("forgotten lock: err = %v, want ErrHeld", err)
	}
}

// Whoever takes the lock while its directory is deleted must not lose their files.
func TestARemovedDirectoryTakesItsLockAlong(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "build")
	locked := filepath.Join(directory, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := TryAcquire(filepath.Join(directory, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := RemoveDirectory(directory); os.Geteuid() != 0 && (err == nil || !strings.Contains(err.Error(), directory+".removed")) {
		t.Fatalf("what is left is not named: %v", err)
	}
	if _, err := os.Lstat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the name is still taken: %v", err)
	}
	_ = os.Chmod(filepath.Join(directory+".removed", "locked"), 0o700)
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RemoveDirectory(directory); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(filepath.Dir(directory)); err != nil || len(left) != 0 {
		t.Fatalf("left %v, %v", left, err)
	}
	if err := RemoveDirectory(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a directory that is not there: %v", err)
	}
}
