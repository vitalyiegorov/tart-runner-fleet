package setup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/tart"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/hostpaths"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/provision"
)

// serviceTart is where the LaunchAgent's own PATH finds Tart.
var serviceTart = []string{"/opt/homebrew/bin/tart", "/usr/local/bin/tart"}

// ForThisHost is a setup of this Mac and this account, from the release this
// executable belongs to.
func ForThisHost(in io.Reader, out io.Writer, command autoupdate.Command, version string) (Setup, error) {
	builder, err := imagebuild.ForThisHost(out)
	if err != nil {
		return Setup{}, err
	}
	// Before anything is written: root's files would shut this account out for good.
	if os.Geteuid() == 0 {
		return Setup{}, errors.New("run this without sudo, as the user who stays logged in")
	}
	if home := os.Getenv("TART_HOME"); home != "" {
		return Setup{}, fmt.Errorf("the service cannot see TART_HOME=%q; unset it and keep the VMs in ~/.tart", home)
	}
	layout := hostpaths.Default()
	return Setup{
		Layout: layout, ReleaseDir: builder.ReleaseDir, Version: version, In: bufio.NewReader(in), Out: out,
		Web: "https://github.com", API: "https://api.github.com", HTTP: &http.Client{Timeout: 30 * time.Second},
		Command: command,
		Machine: func(ctx context.Context) (Machine, error) { return measure(ctx, command, filepath.Dir(layout.Root)) },
		Missing: func(ctx context.Context, buildsImage bool) []string {
			missing := account(ctx, command, layout.ServiceDomain)
			if buildsImage {
				return append(missing, builder.Host.Missing(ctx)...)
			}
			return append(missing, builder.Host.Unsupported(ctx)...)
		},
		VMs: (&tart.Adapter{}).List,
		BuildImage: func(ctx context.Context, name string) error {
			return builder.Build(ctx, imagebuild.Request{Name: name, RunnerVersion: imagebuild.DefaultRunnerVersion,
				RunnerSHA256: imagebuild.DefaultRunnerSHA256})
		},
		CleanBuild: builder.Clean,
		Provision: func(cfg githubscaleset.GitHubAppAdminConfig) (provision.Client, error) {
			return githubscaleset.NewProvisioner(cfg)
		},
		Retirer: func(cfg githubscaleset.GitHubAppAdminConfig) (provision.Retirer, error) {
			return githubscaleset.NewRetirer(cfg)
		},
		// The port is fixed in the authority LaunchAgent.
		HealthAddress: "127.0.0.1:9876", Poll: 2 * time.Second, ReadyAttempts: 150,
	}, nil
}

// measure reads the size of this Mac, and of the disk that holds directory.
func measure(ctx context.Context, command autoupdate.Command, directory string) (Machine, error) {
	output, err := command.Run(ctx, "sysctl", "-n", "hw.ncpu", "hw.memsize")
	if err != nil {
		return Machine{}, err
	}
	var cpu int
	var memory int64
	if _, err := fmt.Sscan(string(output), &cpu, &memory); err != nil {
		return Machine{}, fmt.Errorf("read sysctl: %w", err)
	}
	var volume syscall.Statfs_t
	if err := syscall.Statfs(directory, &volume); err != nil {
		return Machine{}, err
	}
	// In binary units, like the daemon's own floor.
	gigabytes := func(blocks uint64) int { return int(blocks * uint64(volume.Bsize) >> 30) } // #nosec G115 -- a disk is smaller than an exabyte.
	return Machine{CPU: cpu, MemoryGB: int(memory >> 30), DiskGB: gigabytes(volume.Blocks), FreeGB: gigabytes(volume.Bavail)}, nil
}

// account lists what keeps a service of this account from running guests.
func account(ctx context.Context, command autoupdate.Command, domain string) []string {
	var missing []string
	if path, err := exec.LookPath("tart"); err == nil && !slices.Contains(serviceTart, path) {
		missing = append(missing, "the service looks for Tart in "+strings.Join(serviceTart, " and ")+", and this one is "+path)
	}
	if _, err := command.Run(ctx, "launchctl", "print", domain); err != nil {
		missing = append(missing, "this account has no desktop session; log in on the Mac itself or by Screen Sharing, not only over ssh")
	}
	return missing
}
