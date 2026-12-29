// Package imagebuild makes the image a node's runners start from: a macOS VM with Tart on
// a Mac (ADR 0109), and a container image with Podman on Linux (ADR 0114, linux.go).
//
// The macOS build does all its work in a Tart home of its own inside the operator's. Everything there
// is the build's to delete, no other Tart command sees it, and the finished base leaves
// it in one rename, after every check has passed.
package imagebuild

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/filelock"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/guestbootstrap"
)

//go:embed guest/provision.sh
var provisionScript string

//go:embed guest/check.sh
var checkScript string

const (
	// helperAsset is the guest helper a macOS release carries beside `fleet`.
	helperAsset = "tart-runner-fleet-bootstrap-darwin-arm64"

	// Everything in it is deleted, so the name says whose it is.
	buildHome = "fleet-image-build"

	pullTimeout      = 24 * time.Hour
	tartTimeout      = 10 * time.Minute
	provisionTimeout = 45 * time.Minute
	checkTimeout     = 20 * time.Minute
	cleanupTimeout   = 2 * time.Minute
)

// Capabilities is what the finished image declares and check.sh proves.
var Capabilities = []string{"cocoapods", "ios-simulator-prewarmed", "jvm", "node-runtime", "xcode"}

var (
	runnerVersionGrammar = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	sha256Grammar        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ErrInvalid reports a request that cannot name an image or a runner.
var ErrInvalid = errors.New("invalid image build request")

// Request is what the operator chooses.
type Request struct {
	Name          string
	RunnerVersion string
	RunnerSHA256  string
}

func (r Request) validate() error {
	switch {
	case domain.ValidateInstanceName(r.Name) != nil:
		return fmt.Errorf("%w: %q is not a usable image name", ErrInvalid, r.Name)
	case strings.HasPrefix(r.Name, "trf-"):
		// The daemon starts no jobs while a VM it does not know carries its prefix.
		return fmt.Errorf("%w: names that begin with trf- belong to the fleet's runners", ErrInvalid)
	case !runnerVersionGrammar.MatchString(r.RunnerVersion):
		return fmt.Errorf("%w: runner version %q is not like %s", ErrInvalid, r.RunnerVersion, DefaultRunnerVersion)
	case !sha256Grammar.MatchString(r.RunnerSHA256):
		return fmt.Errorf("%w: the runner's SHA-256 is not 64 lowercase hex digits", ErrInvalid)
	}
	return nil
}

// Builder holds this host's side of a build.
type Builder struct {
	Host Host
	// Tart is the executable, TartHome the directory the finished image goes to.
	Tart, TartHome string
	// ReleaseDir is the verified fleet release the guest helper comes from.
	ReleaseDir string
	Client     *http.Client
	Out        io.Writer

	image  image
	settle time.Duration
	// bootTimeout bounds a guest's start and haltTimeout its shutdown.
	bootTimeout, haltTimeout, poll time.Duration
}

// Build makes the image or leaves nothing under its name.
func (b Builder) Build(ctx context.Context, request Request) (err error) {
	if err := request.validate(); err != nil {
		return err
	}
	destination := filepath.Join(b.TartHome, "vms", request.Name)
	if exists(destination) {
		return fmt.Errorf("a VM named %s already exists and was not changed; use it, or build another with --name.\nIf no build is running, %s can be deleted", request.Name, b.home())
	}
	if err := b.directories(); err != nil {
		return err
	}
	lock, err := filelock.TryAcquire(filepath.Join(b.home(), "build.lock"))
	if err != nil {
		return fmt.Errorf("another image build is running: %w", err)
	}
	defer func() { _ = lock.Close() }()
	// What an interrupted build left takes the space the next one needs.
	if err := b.discard(ctx); err != nil {
		return err
	}
	cached := b.image.cachePath(b.home())
	missing := b.Host.Missing(ctx)
	if err := autoupdate.VerifyNamedChecksum(filepath.Join(b.ReleaseDir, "SHA256SUMS"), b.ReleaseDir, helperAsset); err != nil {
		missing = append(missing, fmt.Sprintf("run fleet from an installed release (INSTALL.md); %s in %s: %v",
			helperAsset, b.ReleaseDir, err))
	}
	if len(missing) > 0 {
		return errors.New("this host is not ready to build an image:\n  - " + strings.Join(missing, "\n  - "))
	}
	inputs := filepath.Join(b.home(), "inputs")
	if err := os.MkdirAll(inputs, 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(b.home(), "build.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- fixed name in the build's own directory.
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	b.Out = io.MultiWriter(b.Out, log)
	defer func() {
		if err != nil {
			err = errors.Join(fmt.Errorf("%w\nNothing was named %s. Run the same command to try again. Log: %s", err, request.Name, log.Name()),
				b.discard(ctx))
		}
	}()

	b.step("Downloading the runner")
	runner := runnerDownload(request.RunnerVersion, request.RunnerSHA256)
	if err := fetch(ctx, b.Client, runner, inputs); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(b.ReleaseDir, helperAsset), filepath.Join(inputs, helperAsset)); err != nil {
		return err
	}

	b.step("Downloading macOS and Xcode from " + b.image.Repository + " (65 GB the first time)")
	if err := b.tart(ctx, pullTimeout, "pull", b.image.reference()); err != nil {
		return err
	}
	b.step("Verifying the download")
	if err := verifyImage(ctx, cached, b.image.Digest); err != nil {
		if ctx.Err() == nil {
			// Tart would take the damaged copy for a finished download next time.
			err = errors.Join(err, os.RemoveAll(cached))
		}
		return err
	}

	// A Tart command can outlive a build that was killed. With names of its own, this
	// build cannot publish what such a command still writes.
	building, checking := fmt.Sprintf("building-%d", os.Getpid()), fmt.Sprintf("checking-%d", os.Getpid())
	b.step("Installing into a VM")
	if err := b.tart(ctx, tartTimeout, "clone", b.image.reference(), building); err != nil {
		return err
	}
	if err := b.tart(ctx, tartTimeout, "set", building, "--cpu", "4", "--memory", "8192", "--random-mac"); err != nil {
		return err
	}
	guest, err := b.boot(ctx, building, log, "--dir=inputs:"+inputs+":ro")
	if err != nil {
		return err
	}
	defer guest.kill()
	manifest, _ := json.Marshal(map[string]any{"schemaVersion": guestbootstrap.CapabilityManifestSchema,
		"image": request.Name, "sealedAt": time.Now().UTC().Format(time.RFC3339), "capabilities": Capabilities}) // strings and a number always encode
	if err := b.script(ctx, provisionTimeout, building, []string{
		"XCODE_APP=" + b.image.XcodeApp, "SIMULATOR=" + b.image.Simulator,
		"RUNNER_FILE=" + runner.file(), "HELPER_FILE=" + helperAsset,
		"SETTLE_SECONDS=" + strconv.Itoa(int(b.settle.Seconds())),
		"MANIFEST=" + string(manifest), "MANIFEST_PATH=" + guestbootstrap.CapabilityManifestPath,
	}, "/bin/bash", "-lc", provisionScript); err != nil {
		return fmt.Errorf("install into the image: %w", err)
	}
	if err := b.halt(ctx, guest); err != nil {
		return err
	}

	// A job runs in a clone, so the check does too. It also keeps the image as it
	// was sealed.
	b.step("Checking a clone of the image")
	if err := b.tart(ctx, tartTimeout, "clone", building, checking); err != nil {
		return err
	}
	clone, err := b.boot(ctx, checking, log)
	if err != nil {
		return err
	}
	defer clone.kill()
	if err := b.script(ctx, checkTimeout, checking, []string{
		"PATH=" + guestbootstrap.RunnerToolchainPath("darwin"), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8",
		"SIMULATOR=" + b.image.Simulator, "RUNNER_VERSION=" + request.RunnerVersion,
		"CAPABILITY_FLAG=" + guestbootstrap.CapabilityFlag, "CAPABILITIES=" + strings.Join(Capabilities, ","),
		"CAPABILITY_MISSING=" + strconv.Itoa(guestbootstrap.ExitCapabilityMissing),
	}, "/bin/bash", "-c", checkScript); err != nil {
		return fmt.Errorf("the image failed its check: %w", err)
	}
	clone.kill()

	// `tart rename` would replace a VM that took the name in the meantime. This fails.
	if err := os.Rename(b.vm(building), destination); err != nil {
		return err
	}
	b.step("Built " + request.Name)
	for _, part := range []string{"cache", "inputs", "tmp", "vms"} {
		if err := os.RemoveAll(filepath.Join(b.home(), part)); err != nil {
			_, _ = fmt.Fprintf(b.Out, "could not free the space the build used: %v\n", err)
		}
	}
	return nil
}

// directories makes the directories of a build. It deletes the VMs in its own, so none
// of these may be a link to another. It renames one out of it, which works only within a
// volume.
func (b Builder) directories() error {
	var volume syscall.Stat_t
	for index, directory := range []string{filepath.Join(b.TartHome, "vms"), b.home(), b.vm("")} {
		var stat syscall.Stat_t
		if err := errors.Join(os.MkdirAll(directory, 0o700), syscall.Lstat(directory, &stat)); err != nil {
			return err
		}
		if index == 0 {
			volume = stat
		}
		if stat.Mode&syscall.S_IFMT != syscall.S_IFDIR || stat.Dev != volume.Dev {
			return fmt.Errorf("%s must be a directory on the same volume as %s, not a link", directory, b.TartHome)
		}
	}
	return nil
}

// Clean deletes everything builds keep beside the images they made.
func (b Builder) Clean(ctx context.Context) error {
	if err := b.directories(); err != nil {
		return err
	}
	lock, err := filelock.TryAcquire(filepath.Join(b.home(), "build.lock"))
	if err != nil {
		return fmt.Errorf("an image build is running: %w", err)
	}
	defer func() { _ = lock.Close() }()
	if err := b.discard(ctx); err != nil {
		return err
	}
	return filelock.RemoveDirectory(b.home())
}

// discard deletes the build's VMs. It outlives a cancelled build, because an
// interrupted build must not leave 50 GB behind.
func (b Builder) discard(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	vms, err := os.ReadDir(b.vm(""))
	if err != nil {
		return err
	}
	for _, vm := range vms {
		if !vm.IsDir() {
			continue
		}
		name := vm.Name()
		if !strings.HasPrefix(name, "building-") && !strings.HasPrefix(name, "checking-") {
			return fmt.Errorf("%s was not made by a build; move it to another Tart directory first", b.vm(name))
		}
		// It fails for a VM that is not running, which is the usual case.
		_ = b.quiet(ctx, "stop", name)
		// Tart refuses to delete a VM that still runs. It also refuses what is left of
		// an interrupted deletion, but nothing runs without its configuration.
		if err := b.tart(ctx, cleanupTimeout, "delete", name); err != nil && exists(filepath.Join(b.vm(name), "config.json")) {
			return fmt.Errorf("could not delete %s: %w", b.vm(name), err)
		}
		if err := os.RemoveAll(b.vm(name)); err != nil {
			return err
		}
	}
	return nil
}

// home is the build's own Tart home. It lies inside the operator's, so that the
// finished image can leave it by a rename.
func (b Builder) home() string { return filepath.Join(b.TartHome, buildHome) }

func (b Builder) vm(name string) string { return filepath.Join(b.home(), "vms", name) }

// exists counts a path that cannot be read as present: absence must be proven.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func (b Builder) step(text string) { _, _ = fmt.Fprintf(b.Out, "\n==> %s\n", text) }

func (b Builder) command(ctx context.Context, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, b.Tart, args...) // #nosec G204 G702 -- fixed verbs, validated names, no shell.
	// Tart would otherwise make room by deleting the image it is about to clone.
	command.Env = append(os.Environ(), "TART_NO_AUTO_PRUNE=1", "TART_HOME="+b.home())
	command.WaitDelay = 5 * time.Second
	return command
}

func (b Builder) tart(ctx context.Context, timeout time.Duration, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := b.command(ctx, args...)
	command.Stdout, command.Stderr = b.Out, b.Out
	if err := command.Run(); err != nil {
		return fmt.Errorf("tart %s: %w", args[0], errors.Join(err, ctx.Err()))
	}
	return nil
}

func (b Builder) quiet(ctx context.Context, args ...string) error {
	return b.command(ctx, args...).Run()
}

// script runs one guest script with its settings in the environment.
func (b Builder) script(ctx context.Context, timeout time.Duration, vm string, environment []string, shell ...string) error {
	return b.tart(ctx, timeout, append(append([]string{"exec", vm, "/usr/bin/env"}, environment...), shell...)...)
}

// guest is a running VM. Its `tart run` process lives exactly as long as it does.
type guest struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// kill powers the guest off at once. It is safe to call again.
func (g *guest) kill() {
	g.cancel()
	<-g.done
}

// boot starts a VM and waits until it runs commands.
func (b Builder) boot(ctx context.Context, name string, log *os.File, options ...string) (*guest, error) {
	run, cancel := context.WithCancel(ctx)
	command := b.command(run, append([]string{"run", name, "--no-graphics", "--no-audio", "--no-clipboard"}, options...)...)
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("tart run: %w", err)
	}
	started := &guest{name: name, cancel: cancel, done: make(chan struct{})}
	go func() {
		started.err = command.Wait()
		close(started.done)
	}()
	deadline := time.After(b.bootTimeout)
	for {
		attempt, stop := context.WithTimeout(ctx, 10*time.Second)
		err := b.quiet(attempt, "exec", name, "true")
		stop()
		if err == nil {
			return started, nil
		}
		select {
		case <-started.done:
			cancel()
			return nil, fmt.Errorf("%s stopped while starting: %w", name, errors.Join(started.err, ctx.Err()))
		case <-deadline:
			started.kill()
			return nil, fmt.Errorf("%s did not answer within %s", name, b.bootTimeout)
		case <-time.After(b.poll):
		}
	}
}

// halt shuts the guest down from inside, so its disk is consistent, and fails if it
// does not go down: a disk cut off mid-write must never become a base.
func (b Builder) halt(ctx context.Context, running *guest) error {
	b.step("Shutting " + running.name + " down")
	// The guest may go down before it answers, so only the process says it worked.
	attempt, stop := context.WithTimeout(ctx, 30*time.Second)
	_ = b.quiet(attempt, "exec", running.name, "sudo", "/sbin/shutdown", "-h", "now")
	stop()
	select {
	case <-running.done:
		return errors.Join(running.err, ctx.Err())
	case <-time.After(b.haltTimeout):
		return fmt.Errorf("%s did not shut down within %s", running.name, b.haltTimeout)
	}
}

func copyFile(source, destination string) error {
	body, err := os.ReadFile(source) // #nosec G304 -- the verified release directory.
	if err != nil {
		return err
	}
	return os.WriteFile(destination, body, 0o600)
}
