package filelock

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
	_, _ = os.Stdout.WriteString("held\n")
	time.Sleep(time.Minute)
}

// The property the lease row could never give: a holder that is killed, with no
// chance to release anything, blocks nobody.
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
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil || line != "held\n" {
		_ = child.Process.Kill()
		t.Fatalf("child reported %q, %v", line, err)
	}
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
