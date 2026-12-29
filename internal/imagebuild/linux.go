package imagebuild

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	runnerimage "github.com/vitalyiegorov/tart-runner-fleet/deploy/actions-cache"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
)

const (
	// DefaultLinuxName is the image of a Linux node unless the operator names another.
	DefaultLinuxName = "linux-runner-base"
	// linuxHelperAsset is the guest helper a Linux release carries beside `fleet`.
	linuxHelperAsset = "tart-runner-fleet-bootstrap-linux-amd64"
	// DefaultLinuxRunnerSHA256 is the linux-x64 archive of DefaultRunnerVersion.
	DefaultLinuxRunnerSHA256 = "54f810059f43463d2caf9d57fec2fc04fab8f57fd207c6d77be57ff7f07ba11f"
	// linuxBase is Ubuntu 24.04 of December 2026.
	linuxBase = "docker.io/library/ubuntu@sha256:541f4bc68ba6724c7bbf055e3f8e9fd1be134f690a5521a22e7904249ed82f09"

	linuxBuildTimeout = time.Hour
)

// LinuxReference is how a node's configuration names a finished image. Podman puts
// everything it builds itself under `localhost/`.
func LinuxReference(name string) string { return "localhost/" + name }

// LinuxBuilder makes the image of a Linux node's containers with Podman (ADR 0114).
type LinuxBuilder struct {
	// Podman is the executable, ReleaseDir the verified release the guest helper is in.
	Podman, ReleaseDir string
	Out                io.Writer
}

// LinuxForThisHost is a build from the release this executable belongs to.
func LinuxForThisHost(out io.Writer) (LinuxBuilder, error) {
	directory, err := releaseDirectory()
	return LinuxBuilder{Podman: "podman", ReleaseDir: directory, Out: out}, err
}

// Build makes the image or leaves nothing under its name. An image of that name stays as
// it is, because the running service may start its next container from it.
func (b LinuxBuilder) Build(ctx context.Context, request Request) error {
	if err := request.validate(); err != nil {
		return err
	}
	if err := autoupdate.VerifyNamedChecksum(filepath.Join(b.ReleaseDir, "SHA256SUMS"), b.ReleaseDir, linuxHelperAsset); err != nil {
		return fmt.Errorf("run fleet from an installed release; %s in %s: %w", linuxHelperAsset, b.ReleaseDir, err)
	}
	reference := LinuxReference(request.Name)
	if there, err := b.exists(ctx, reference); err != nil {
		return err
	} else if there {
		return fmt.Errorf("an image named %s already exists and was not changed; use it, or build another with --name", reference)
	}
	if there, err := b.exists(ctx, linuxBase); err != nil {
		return err
	} else if !there {
		// The finished image keeps what it needs of the Ubuntu image that this build pulls.
		quiet := b
		quiet.Out = io.Discard
		defer func() {
			_ = quiet.podman(context.WithoutCancel(ctx), "image", "rm", "--ignore", "--no-prune", linuxBase)
		}()
	}
	directory, err := os.MkdirTemp("", "fleet-image-build-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(directory) }()
	if err := errors.Join(os.CopyFS(directory, runnerimage.Files),
		copyFile(filepath.Join(b.ReleaseDir, linuxHelperAsset), filepath.Join(directory, "tart-runner-fleet-bootstrap"))); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(b.Out, "\n==> Building %s\n", reference)
	// Without layers there is one image at the end, and a build that fails leaves none.
	if err := b.podman(ctx, "build", "--layers=false", "--force-rm", "--tag", reference, "--file", filepath.Join(directory, "Containerfile.base"),
		"--build-arg", "BASE="+linuxBase, "--build-arg", "RUNNER_VERSION="+request.RunnerVersion,
		"--build-arg", "RUNNER_SHA256="+request.RunnerSHA256, directory); err != nil {
		return fmt.Errorf("%w\nNothing was named %s. Run the same command to try again", err, reference)
	}
	_, _ = fmt.Fprintf(b.Out, "\n==> Built %s\n", reference)
	return nil
}

// exists asks Podman for an image, whose answer that there is none is the status 1.
func (b LinuxBuilder) exists(ctx context.Context, reference string) (bool, error) {
	err := b.podman(ctx, "image", "exists", reference)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("ask Podman for %s: %w", reference, err)
	}
	return true, nil
}

func (b LinuxBuilder) podman(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, linuxBuildTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, b.Podman, args...) // #nosec G204 -- fixed verbs and validated names, no shell.
	command.Stdout, command.Stderr = b.Out, b.Out
	// Podman removes its working container when it is asked to end, not when it is killed.
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = 30 * time.Second
	if err := command.Run(); err != nil {
		return fmt.Errorf("podman %s: %w", args[0], errors.Join(err, ctx.Err()))
	}
	return nil
}
