// Package imagebuild makes one macOS base image for a node's runners (ADR 0109).
//
// The base gets its name last. Until every check has passed, the work happens in
// VMs whose names say so, and a file beside them records that this command made
// them, so the next run may delete them.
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
	// HelperAsset is the guest helper a macOS release carries beside `fleet`.
	HelperAsset = "tart-runner-fleet-bootstrap-darwin-arm64"

	buildSuffix = "-building"
	checkSuffix = "-checking"

	// recordDownloaded in the record of an unfinished build says that the build itself
	// downloaded the image, so it may delete it.
	recordDownloaded = "downloaded"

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
	case domain.ValidateInstanceName(r.Name) != nil || domain.ValidateInstanceName(r.Name+checkSuffix) != nil:
		return fmt.Errorf("%w: %q is not a usable VM name", ErrInvalid, r.Name)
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
	// Tart is the executable, TartHome the directory it keeps VMs and images in.
	Tart, TartHome string
	// StateDir keeps the lock, the record of an unfinished build, the downloads and
	// the logs.
	StateDir string
	// ReleaseDir is the verified fleet release the guest helper comes from.
	ReleaseDir string
	Client     *http.Client
	Out        io.Writer

	image  Image
	ccache Download
	settle time.Duration
	// bootTimeout bounds a guest's start and haltTimeout its shutdown.
	bootTimeout, haltTimeout, poll time.Duration
}

// WithDefaults fills in the pinned inputs and the timings.
func (b Builder) WithDefaults() Builder {
	b.image, b.ccache = defaultImage, ccacheDownload
	b.settle, b.bootTimeout, b.haltTimeout, b.poll = 3*time.Minute, 10*time.Minute, 5*time.Minute, 2*time.Second
	return b
}

// Build makes the image or leaves nothing under its name.
func (b Builder) Build(ctx context.Context, request Request) (err error) {
	if err := request.validate(); err != nil {
		return err
	}
	runner := runnerDownload(request.RunnerVersion, request.RunnerSHA256)
	building, checking := request.Name+buildSuffix, request.Name+checkSuffix

	cached := exists(b.image.cachePath(b.TartHome))
	missing := b.Host.missing(ctx, cached)
	if err := autoupdate.VerifyNamedChecksum(filepath.Join(b.ReleaseDir, "SHA256SUMS"), b.ReleaseDir, HelperAsset); err != nil {
		missing = append(missing, fmt.Sprintf("run fleet from an installed release (INSTALL.md); %s in %s: %v",
			HelperAsset, b.ReleaseDir, err))
	}
	if len(missing) > 0 {
		return errors.New("this host is not ready to build an image:\n  - " + strings.Join(missing, "\n  - "))
	}
	inputs := filepath.Join(b.StateDir, "inputs")
	if err := os.MkdirAll(inputs, 0o700); err != nil {
		return err
	}
	lock, err := filelock.TryAcquire(filepath.Join(b.StateDir, "build.lock"))
	if err != nil {
		return fmt.Errorf("another image build is running: %w", err)
	}
	defer func() { _ = lock.Close() }()

	record := filepath.Join(b.StateDir, request.Name+".unfinished")
	if b.vmExists(request.Name) {
		body, err := os.ReadFile(record) // #nosec G304 -- validated name in the private state directory.
		if err != nil {
			return fmt.Errorf("a VM named %s already exists and was not changed; use it, or build another with --name", request.Name)
		}
		// The name is given last, so an earlier run was stopped after it finished.
		b.finish(ctx, request.Name, record, string(body) == recordDownloaded)
		return nil
	}
	downloaded, err := b.resume(ctx, record, cached, building, checking)
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(b.StateDir, request.Name+".log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- validated name in the private state directory.
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	b.Out = io.MultiWriter(b.Out, log)
	defer func() {
		if err != nil {
			err = errors.Join(fmt.Errorf("%w\nNothing was named %s. Run the same command to try again. Log: %s", err, request.Name, log.Name()),
				b.discard(ctx, building, checking))
		}
	}()

	b.step("Downloading the runner and tools")
	for _, download := range []Download{runner, b.ccache} {
		if err := fetch(ctx, b.Client, download, inputs); err != nil {
			return err
		}
	}
	if err := copyFile(filepath.Join(b.ReleaseDir, HelperAsset), filepath.Join(inputs, HelperAsset)); err != nil {
		return err
	}

	b.step("Downloading macOS and Xcode from " + b.image.Repository + " (65 GB the first time)")
	if err := b.tart(ctx, "pull", b.image.reference()); err != nil {
		return err
	}
	b.step("Verifying the downloaded disk")
	if err := verifyImage(ctx, b.image.cachePath(b.TartHome), b.image.Digest); err != nil {
		return fmt.Errorf("%w\nThe downloaded image is damaged. Remove it with: tart delete %s", err, b.image.reference())
	}

	b.step("Installing into " + building)
	if err := b.tart(ctx, "clone", b.image.reference(), building); err != nil {
		return err
	}
	if err := b.tart(ctx, "set", building, "--cpu", "4", "--memory", "8192"); err != nil {
		return err
	}
	guest, err := b.boot(ctx, building, log, "--dir=inputs:"+inputs+":ro")
	if err != nil {
		return err
	}
	defer guest.kill()
	manifest, err := json.Marshal(map[string]any{"schemaVersion": guestbootstrap.CapabilityManifestSchema,
		"image": request.Name, "sealedAt": time.Now().UTC().Format(time.RFC3339), "capabilities": Capabilities})
	if err != nil {
		return err
	}
	if err := b.script(ctx, provisionTimeout, building, []string{
		"XCODE_APP=" + b.image.XcodeApp, "SIMULATOR=" + b.image.Simulator,
		"RUNNER_FILE=" + runner.file(), "CCACHE_FILE=" + b.ccache.file(), "HELPER_FILE=" + HelperAsset,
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
	if err := b.tart(ctx, "clone", building, checking); err != nil {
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
	}, "/bin/bash", "-c", checkScript); err != nil {
		return fmt.Errorf("the image failed its check: %w", err)
	}
	clone.kill()
	if err := b.tart(ctx, "delete", checking); err != nil {
		return err
	}

	if err := b.tart(ctx, "rename", building, request.Name); err != nil {
		return err
	}
	b.finish(ctx, request.Name, record, downloaded)
	return nil
}

// finish gives back the disk space only the build needed. The image is complete by
// then, so nothing here can fail the build.
func (b Builder) finish(ctx context.Context, name, record string, downloaded bool) {
	b.step("Built " + name)
	if downloaded && exists(b.image.cachePath(b.TartHome)) {
		if err := b.tart(ctx, "delete", b.image.reference()); err != nil {
			_, _ = fmt.Fprintf(b.Out, "could not remove the download: %v\nRemove it with: tart delete %s\n", err, b.image.reference())
		}
	}
	_ = os.RemoveAll(filepath.Join(b.StateDir, "inputs"))
	_ = os.Remove(record)
}

// resume deletes what an interrupted build of the same name left behind, then
// records that a build is under way. It reports whether the image download is this
// build's own, across interruptions, and so this build's to delete.
func (b Builder) resume(ctx context.Context, record string, cached bool, vms ...string) (downloaded bool, err error) {
	switch body, err := os.ReadFile(record); { // #nosec G304 -- validated name in the private state directory.
	case err == nil:
		return string(body) == recordDownloaded, b.discard(ctx, vms...)
	case !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	for _, name := range vms {
		if b.vmExists(name) {
			return false, fmt.Errorf("a VM named %s exists and this command did not make it; rename or delete it first", name)
		}
	}
	body := "cached"
	if !cached {
		body = recordDownloaded
	}
	return !cached, os.WriteFile(record, []byte(body), 0o600)
}

// discard deletes this build's own VMs. It outlives a cancelled build, because an
// interrupted build must not leave 50 GB behind.
func (b Builder) discard(ctx context.Context, vms ...string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	var failed error
	for _, name := range vms {
		if !b.vmExists(name) {
			continue
		}
		// It fails for a VM that is not running, which is the usual case.
		_ = b.quiet(ctx, "stop", name)
		if err := b.tart(ctx, "delete", name); err != nil {
			failed = errors.Join(failed, fmt.Errorf("could not delete %s: %w", name, err))
		}
	}
	return failed
}

func (b Builder) vmExists(name string) bool { return exists(filepath.Join(b.TartHome, "vms", name)) }

// exists counts a path that cannot be read as present: absence must be proven.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func (b Builder) step(text string) { _, _ = fmt.Fprintf(b.Out, "\n==> %s\n", text) }

func (b Builder) command(ctx context.Context, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, b.Tart, args...) // #nosec G204 -- fixed verbs, validated names, no shell.
	// Tart would otherwise make room by deleting images it was not asked about.
	command.Env = append(os.Environ(), "TART_NO_AUTO_PRUNE=1", "TART_HOME="+b.TartHome)
	command.WaitDelay = 5 * time.Second
	return command
}

func (b Builder) tart(ctx context.Context, args ...string) error {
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
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return b.tart(ctx, append(append([]string{"exec", vm, "/usr/bin/env"}, environment...), shell...)...)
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
