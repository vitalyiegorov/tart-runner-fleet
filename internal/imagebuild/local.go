package imagebuild

import (
	"context"
	"errors"
	"io"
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
func ForThisHost(stateDir string, out io.Writer) (Builder, error) {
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
			FreeBytes:    func() (uint64, error) { return freeBytes(home) },
		},
		Tart: "tart", TartHome: home, StateDir: stateDir, ReleaseDir: filepath.Dir(executable),
		Client: http.DefaultClient, Out: out,
		image: defaultImage, ccache: ccacheDownload,
		settle: 3 * time.Minute, bootTimeout: 10 * time.Minute, haltTimeout: 5 * time.Minute, poll: 2 * time.Second,
	}, nil
}

// tartVersion asks in the one way that costs nothing: every other command except pull
// and clone first deletes Tart's partial downloads.
func tartVersion(ctx context.Context) (string, error) {
	output, err := exec.CommandContext(ctx, "tart", "--version").Output()
	return strings.TrimSpace(string(output)), err
}

// freeBytes measures the volume a directory is on, or will be on once it exists.
func freeBytes(directory string) (uint64, error) {
	var stat syscall.Statfs_t
	for {
		err := syscall.Statfs(directory, &stat)
		if err == nil {
			return stat.Bavail * uint64(stat.Bsize), nil // #nosec G115 -- a block size is positive.
		}
		parent := filepath.Dir(directory)
		if !errors.Is(err, syscall.ENOENT) || parent == directory {
			return 0, err
		}
		directory = parent
	}
}
