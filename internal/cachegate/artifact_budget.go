package cachegate

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

var errArtifactSpace = errors.New("artifact write budget unavailable")

// errArtifactInodes is a filesystem whose free inodes are below the 5% floor.
var errArtifactInodes = errors.New("free inodes below 5%")

// writeBudget is shared by cache, artifact and npm writes on one filesystem.
// reserve includes a conservative journal/copy peak. Unknown space fails closed.
type writeBudget struct {
	mu              sync.Mutex
	floor, reserved int64
	probe           func() (int64, error)
	refused         atomic.Int64
}

func (b *writeBudget) reserve(size int64) (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	free, err := b.probe()
	if refusal := b.refusal(size, free, err); refusal != nil {
		b.refused.Add(1)
		return nil, refusal
	}
	b.reserved += size
	return func() { b.mu.Lock(); b.reserved -= size; b.mu.Unlock() }, nil
}

// refusal says why a write of size cannot be reserved, or nil when it can. Caller
// holds mu. A guest reads the reason in its upload's error, so a full disk on the
// owner is not mistaken for GitHub's service (issue #559).
func (b *writeBudget) refusal(size, free int64, err error) error {
	switch {
	case size < 0:
		return errArtifactSpace
	case errors.Is(err, errArtifactInodes):
		return budgetRefusal("disk below its 5% free-inode floor")
	case err != nil:
		return budgetRefusal("free disk space unreadable")
	case free < b.floor:
		shownFree, shownFloor := gigabytes(free), gigabytes(b.floor)
		if shownFree == shownFloor {
			shownFree, shownFloor = fmt.Sprintf("%d bytes", free), fmt.Sprintf("%d bytes", b.floor)
		}
		return budgetRefusal(fmt.Sprintf("disk below write floor (%s free < %s)", shownFree, shownFloor))
	case size > free || b.reserved > free-size || b.floor > free-size-b.reserved:
		return budgetRefusal(fmt.Sprintf("write would cross the disk's write floor (%s free, %s pending, %s floor)",
			gigabytes(free), gigabytes(b.reserved+size), gigabytes(b.floor)))
	}
	return nil
}

// budgetRefusal is a refused reservation with its cause. It is errArtifactSpace, so
// every caller still answers the retryable 503 the actions toolkit backs off on.
type budgetRefusal string

func (r budgetRefusal) Error() string      { return "artifact store: " + string(r) }
func (budgetRefusal) Is(target error) bool { return target == errArtifactSpace }

// gigabytes renders bytes in decimal gigabytes, as df -H does.
func gigabytes(bytes int64) string { return fmt.Sprintf("%.1f GB", float64(bytes)/1e9) }

// budgetWriter reserves before every write, retaining reservations until the
// entire publication finishes. It protects unknown-length npm streams too.
type budgetWriter struct {
	io.Writer
	budget   *writeBudget
	releases []func()
}

func (w *budgetWriter) Write(p []byte) (int, error) {
	release, err := w.budget.reserve(int64(len(p))*3 + 4096)
	if err != nil {
		return 0, err
	}
	w.releases = append(w.releases, release)
	return w.Writer.Write(p)
}
func (w *budgetWriter) close() {
	for _, release := range w.releases {
		release()
	}
}
