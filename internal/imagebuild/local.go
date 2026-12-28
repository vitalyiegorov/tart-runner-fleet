package imagebuild

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/tart"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
)

// ForThisHost is a build with the pinned inputs, this machine's Tart and the guest
// helper of the release this executable belongs to.
func ForThisHost(out io.Writer) (Builder, error) {
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return Builder{}, err
	}
	home := tart.TartHome()
	return Builder{
		Host: Host{
			Platform:     runtime.GOOS + "/" + runtime.GOARCH,
			MacOSVersion: app.HostProductVersion,
			TartVersion:  tartVersion,
			FreeBytes:    func() (uint64, error) { return freeBytes(home, filepath.Join(home, buildHome)) },
		},
		Tart: "tart", TartHome: home, ReleaseDir: filepath.Dir(executable),
		Client: &http.Client{Timeout: 30 * time.Minute}, Out: out,
		image: defaultImage, ccache: ccacheDownload,
		settle: 3 * time.Minute, bootTimeout: 10 * time.Minute, haltTimeout: 5 * time.Minute, poll: 2 * time.Second,
	}, nil
}

func tartVersion(ctx context.Context) (string, error) {
	output, err := exec.CommandContext(ctx, "tart", "--version").Output()
	return strings.TrimSpace(string(output)), err
}

// freeBytes is the free space of a directory's volume, plus what is stored under held,
// up to the size of one download: clones count their shared blocks again.
func freeBytes(directory, held string) (uint64, error) {
	var volume syscall.Statfs_t
	if err := syscall.Statfs(directory, &volume); err != nil {
		return 0, err
	}
	var stored uint64
	err := filepath.WalkDir(held, func(path string, _ fs.DirEntry, err error) error {
		var file syscall.Stat_t
		if err = errors.Join(err, syscall.Lstat(path, &file)); err == nil {
			stored += uint64(file.Blocks) * 512 // #nosec G115 -- a block count is positive.
		}
		return err
	})
	return volume.Bavail*uint64(volume.Bsize) + min(stored, downloadBytes), err // #nosec G115 -- a block size is positive.
}
