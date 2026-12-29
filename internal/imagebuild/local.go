package imagebuild

import (
	"context"
	"errors"
	"fmt"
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
	directory, err := releaseDirectory()
	if err != nil {
		return Builder{}, err
	}
	home := tart.TartHome()
	if !filepath.IsAbs(home) {
		return Builder{}, fmt.Errorf("the Tart directory %q is not an absolute path; set HOME or TART_HOME", home)
	}
	own := filepath.Join(home, buildHome)
	return Builder{
		Host: Host{
			Platform:     runtime.GOOS + "/" + runtime.GOARCH,
			MacOSVersion: app.HostProductVersion,
			TartVersion:  tartVersion,
			FreeBytes: func() (uint64, error) {
				return freeBytes(home, defaultImage.cachePath(own), defaultImage.partialPath(own))
			},
		},
		Tart: "tart", TartHome: home, ReleaseDir: directory,
		Client: &http.Client{Timeout: 30 * time.Minute}, Out: out,
		image: defaultImage, settle: 3 * time.Minute, bootTimeout: 10 * time.Minute, haltTimeout: 5 * time.Minute, poll: 2 * time.Second,
	}, nil
}

// releaseDirectory is where the release this executable belongs to was unpacked.
func releaseDirectory() (string, error) {
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	return filepath.Dir(executable), err
}

func tartVersion(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "tart", "--version").Output()
	return strings.TrimSpace(string(output)), err
}

// freeBytes is the free space of a directory's volume, plus what a finished or partial
// download already takes, up to its full size: clones count their shared blocks again.
func freeBytes(directory string, downloads ...string) (uint64, error) {
	var volume syscall.Statfs_t
	err := syscall.Statfs(directory, &volume)
	if errors.Is(err, fs.ErrNotExist) { // Tart has not run on this account yet
		err = syscall.Statfs(filepath.Dir(directory), &volume)
	}
	if err != nil {
		return 0, err
	}
	var stored uint64
	for _, download := range downloads {
		if err := filepath.WalkDir(download, func(path string, _ fs.DirEntry, err error) error {
			var file syscall.Stat_t
			if err = errors.Join(err, syscall.Lstat(path, &file)); err == nil {
				stored += uint64(file.Blocks) * 512 // #nosec G115 -- a block count is positive.
			}
			return err
		}); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
	}
	return volume.Bavail*uint64(volume.Bsize) + min(stored, downloadBytes), nil // #nosec G115 -- a block size is positive.
}
