// Package setup makes a Mac or a Linux machine with no fleet into one that serves a GitHub
// organization or repository, and takes it away again (ADR 0110, ADR 0114). The two differ
// only in their platform.
//
// It only connects what other packages do. Its own state is one record of what it
// created: without that record an installation is somebody else's, and neither
// command changes it.
package setup

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/filelock"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/credentials"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/hostpaths"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/provision"
)

const (
	repositoryName  = "vitalyiegorov/tart-runner-fleet"
	recordFile      = "setup.json"
	keyFile         = "github-app.pem"
	maxRepositories = 20
	// The two words an operator types. Turning on authority is an explicit step
	// (AGENTS.md), and so is removing a node.
	startWord  = "start"
	removeWord = "remove"
)

// scopePattern is an organization, or an owner and a repository, as GitHub allows
// them to be named.
var scopePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}(/[A-Za-z0-9._-]*[A-Za-z0-9_-][A-Za-z0-9._-]*)?$`)

// guestNumber is the end of every name the daemon gives.
var guestNumber = regexp.MustCompile(`^[0-9a-f]{16}$`)

// record is what setup created. It holds no secret.
type record struct {
	// Scope is `organization` or `owner/repository`.
	Scope               string `json:"scope"`
	OwnedByOrganization bool   `json:"ownedByOrganization"`
	// Node names this installation in GitHub: its App and its scale sets.
	Node     string `json:"node"`
	ClientID string `json:"clientId"`
	Slug     string `json:"slug"`
	// ImageRunner is the runner version of the image whose build setup has started, also
	// when a later release of setup goes on. Without it no image build left anything, and
	// no scale set exists.
	ImageRunner string `json:"imageRunner"`
}

func (r record) organization() bool { return !strings.Contains(r.Scope, "/") }

// scaleSet names one of this node's scale sets.
func (r record) scaleSet(label string) string { return r.Node + "-" + label }

// own gives a name on this machine the random end of the node's own name, so that a guest
// or image of that name can only be this node's.
func (r record) own(name string) string {
	return name + "-" + r.Node[strings.LastIndex(r.Node, "-")+1:]
}

// owns says whether a guest is one of this node's daemon, or its image.
func (s Setup) owns(r record, guest string) bool {
	return guest == r.own(s.platform.image) || slices.ContainsFunc(s.platform.labels, func(label string) bool {
		number, found := strings.CutPrefix(guest, "trf-"+r.own(label)+"-")
		return found && guestNumber.MatchString(number)
	})
}

// Setup is one machine and everything setup may touch on it.
type Setup struct {
	platform   platform
	Layout     hostpaths.Layout
	ReleaseDir string
	Version    string
	In         *bufio.Reader
	Out        io.Writer
	// Web and API are GitHub's two addresses.
	Web, API string
	HTTP     *http.Client
	Command  autoupdate.Command
	Machine  func(context.Context) (Machine, error)
	// Remote is the address by which the operator reached this machine over ssh, if they did.
	Remote string
	// Missing lists what the operator must fix first. A machine that still needs the
	// base image needs more.
	Missing func(ctx context.Context, buildsImage bool) []string
	// Guests lists the VMs or containers here, and the finished image as one that is stopped.
	Guests     func(context.Context) ([]executor.Instance, error)
	BuildImage func(context.Context, string) error
	// CleanBuild removes what image builds keep outside the image itself, if they do.
	CleanBuild func(context.Context) error
	Provision  func(githubscaleset.GitHubAppAdminConfig) (provision.Client, error)
	Retirer    func(githubscaleset.GitHubAppAdminConfig) (provision.Retirer, error)
	// HealthAddress is the daemon's fixed port. An answer on it is a controller.
	HealthAddress string
	Poll          time.Duration
	// ReadyAttempts, Poll apart, is how long a new daemon may take to be healthy.
	ReadyAttempts int
	// Doctor is the operator interface's own.
	Doctor func(context.Context)
}

// release is where install.sh unpacks this release.
func (s Setup) release() string { return filepath.Join(s.Layout.Root, "releases", s.Version) }

func (s Setup) say(format string, args ...any) { _, _ = fmt.Fprintf(s.Out, format, args...) }

// uninstall is the command that removes this installation. install.sh and every
// update keep the link in it.
func (s Setup) uninstall() string {
	return `"` + filepath.Join(s.Layout.Root, autoupdate.CurrentGenerationLink, "fleet") + `" uninstall`
}

func (s Setup) state(name string) string { return filepath.Join(s.Layout.StateDir, name) }

// Run installs the node. Every step finds what an interrupted run left, so the
// same command continues it.
func (s Setup) Run(ctx context.Context) error {
	_, done, err := s.begin()
	if err != nil || done {
		return err
	}
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	// Another setup may have finished before the lock was free.
	r, done, err := s.begin()
	if err != nil || done {
		return err
	}
	machine, shapes, built, err := s.check(ctx, r)
	if err != nil {
		return err
	}

	if r == nil {
		if r, err = s.createApp(ctx); err != nil {
			return err
		}
	}
	if !built {
		r.ImageRunner = imagebuild.DefaultRunnerVersion
	}
	key, err := s.key(ctx)
	if err != nil {
		return err
	}
	defer key.Destroy()
	place, err := s.awaitInstallation(ctx, *r, key)
	if err != nil {
		return err
	}
	repositories, err := s.repositories(ctx, *r, place, key)
	if err != nil {
		return err
	}
	cfg, err := nodeConfig(s.platform, shapes, *r, place.ID, repositories, s.state(keyFile))
	if err != nil {
		return fmt.Errorf("the configuration for this machine: %w", err)
	}
	s.describe(*r, machine, shapes, repositories)
	if err := s.confirm(ctx, startWord, "setup is not finished; run it again to go on, or undo it with:\n  "+s.uninstall()); err != nil {
		return err
	}
	if !built {
		s.say("\nThat was the last question. %s\nIf it stops, run setup again to go on.\n", s.platform.building)
		if err := s.write(*r); err != nil {
			return err
		}
		if err := s.BuildImage(ctx, r.own(s.platform.image)); err != nil {
			return err
		}
	}
	// The daemon of an interrupted run may have a job, also one of another release.
	if _, err := s.leftovers(ctx, *r); err != nil {
		return err
	}
	if err := s.provision(ctx, cfg); err != nil {
		return err
	}
	host, err := s.host()
	if err != nil {
		return err
	}
	s.say("\nStarting the service.\n")
	if err := host.Install(ctx, autoupdate.Generation{Version: s.Version, Mode: "authority", ReleaseDir: s.release(),
		ConfigPath: s.Layout.ConfigPath, Endpoint: s.Layout.Endpoint()}); err != nil {
		return fmt.Errorf("the service is not installed yet; run setup again: %w\nIts log: %s", err, s.state(s.platform.log))
	}
	s.Doctor(ctx)
	s.finish(repositories)
	return nil
}

// begin reads the record, and says when there is nothing for setup to do.
func (s Setup) begin() (*record, bool, error) {
	r, err := s.read()
	if err != nil {
		return nil, false, err
	}
	if r != nil {
		if !exists(s.state(autoupdate.InstalledGenerationFile)) {
			return r, false, nil
		}
		s.say("This machine already runs jobs for %s. Nothing was changed.\n", r.Scope)
		return r, true, nil
	}
	if path := s.fleet(); path != "" {
		s.say("A fleet is already installed on this account (%s). Nothing was changed.\n", path)
		return nil, true, nil
	}
	return nil, false, nil
}

// fleet names a file that only an installed fleet has, or nothing.
func (s Setup) fleet() string {
	for _, path := range []string{s.Layout.ConfigPath, s.state("fleet.db")} {
		if exists(path) {
			return path
		}
	}
	return s.service()
}

// service names the file that starts an installed fleet, or nothing.
func (s Setup) service() string {
	for _, name := range s.platform.services {
		if path := filepath.Join(s.Layout.UnitsDir, name); exists(path) {
			return path
		}
	}
	return ""
}

// check proves that this machine can be a node before anything is created. It says whether
// an interrupted run has built the image.
func (s Setup) check(ctx context.Context, r *record) (Machine, size, bool, error) {
	var missing []string
	machine, err := s.Machine(ctx)
	if err != nil {
		return machine, size{}, false, fmt.Errorf("this machine cannot be measured: %w", err)
	}
	shapes, err := s.platform.fit(machine)
	if err != nil {
		missing = append(missing, err.Error())
	}
	guests, guestsErr := s.Guests(ctx)
	built := false
	for _, guest := range guests {
		built = built || r != nil && guest.Name == r.own(s.platform.image)
		if strings.HasPrefix(guest.Name, "trf-") && (r == nil || !s.owns(*r, guest.Name)) {
			missing = append(missing, fmt.Sprintf("the %s %s belongs to another fleet, and the service starts no job beside it; delete it with `%s`",
				s.platform.guest, guest.Name, strings.Join(s.platform.remove(guest.Name), " ")))
		}
	}
	// An interrupted build holds space that only the next one can free and count.
	missing = append(missing, s.Missing(ctx, !built && (r == nil || r.ImageRunner == ""))...)
	// The build of a macOS image measures the disk itself.
	need := shapes.freeDiskGB
	if !built {
		need += s.platform.imageGB
	}
	if shapes.freeDiskGB > 0 && (built || s.platform.imageGB > 0) {
		if machine.StoreGB < need {
			missing = append(missing, fmt.Sprintf("%d GB of free disk space is required; this machine has %d GB", need, machine.StoreGB))
		} else if machine.FreeGB < shapes.freeDiskGB {
			missing = append(missing, fmt.Sprintf("%d GB of free space is required on the system disk; it has %d GB", shapes.freeDiskGB, machine.FreeGB))
		}
	}
	if guestsErr != nil && len(missing) == 0 {
		missing = append(missing, "the "+s.platform.guest+"s cannot be listed: "+guestsErr.Error())
	}
	// The home directory may be a link, and the release was found behind it.
	here, _ := os.Stat(s.ReleaseDir)
	if installed, _ := os.Stat(s.release()); !os.SameFile(here, installed) {
		missing = append(missing, "run setup from an installed release, which install.sh does; this one is "+s.ReleaseDir)
	}
	// Until setup installed a service, a daemon that answers is not its own.
	if s.service() == "" {
		if connection, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", s.HealthAddress); err == nil {
			_ = connection.Close()
			missing = append(missing, "another fleet, perhaps of another account, answers on "+s.HealthAddress+"; one machine runs one")
		}
	}
	if len(missing) > 0 {
		return machine, shapes, built, errors.New("this machine is not ready:\n  - " + strings.Join(missing, "\n  - "))
	}
	return machine, shapes, built, nil
}

// createApp asks whom to serve and creates the GitHub App for it.
func (s Setup) createApp(ctx context.Context) (*record, error) {
	if exists(s.state(keyFile)) {
		return nil, fmt.Errorf("%s is a key that setup has no record of and would replace; move it away first", s.state(keyFile))
	}
	s.say("Which GitHub organization or repository should this machine run jobs for?\nName an organization, or one repository as owner/name: ")
	scope, err := s.answer(ctx)
	if err != nil {
		return nil, err
	}
	scope = strings.Trim(strings.TrimPrefix(scope, "https://github.com/"), "/")
	if !scopePattern.MatchString(scope) {
		return nil, fmt.Errorf("%q names no organization or repository", scope)
	}
	owner, _, repository := strings.Cut(scope, "/")
	organization, err := s.organization(ctx, owner)
	if err != nil {
		return nil, err
	}
	if !repository && !organization {
		return nil, fmt.Errorf("%s is a personal account, and GitHub gives those no shared runners; name one repository, like %s/app", owner, owner)
	}
	r := record{Scope: scope, OwnedByOrganization: organization}
	// GitHub allows 34 characters, and App names are unique across GitHub.
	r.Node = strings.TrimSuffix(fmt.Sprintf("unyoke-%.20s", strings.ToLower(owner)), "-") + "-" + random(3)
	if !r.organization() {
		s.say("\nWhen GitHub asks where to install the App, choose \"Only select repositories\" and only %s.\n", r.Scope)
	}
	app, err := s.register(ctx, r)
	if err != nil {
		return nil, err
	}
	r.ClientID, r.Slug = app.ClientID, app.Slug
	// The key goes first: a record without its key could not be continued.
	err = autoupdate.AtomicWrite(s.state(keyFile), []byte(app.Key+"\n"), 0o600)
	if err == nil {
		err = s.write(r)
	}
	if err != nil {
		_ = os.Remove(s.state(recordFile)) // it may be there although writing it failed
		_ = os.Remove(s.state(keyFile))
		return nil, fmt.Errorf("the App was created but could not be saved; delete it at %s: %w", app.URL, err)
	}
	return &r, nil
}

// describe says what the operator is about to turn on.
func (s Setup) describe(r record, machine Machine, shapes size, repositories []repository) {
	s.say("\nThis machine (%d cores, %d GB) will run GitHub Actions jobs for:\n", machine.CPU, machine.MemoryGB)
	public := false
	for _, repository := range repositories {
		note := ""
		if !repository.Private {
			note, public = "  (public)", true
		}
		s.say("  %s%s\n", repository.FullName, note)
	}
	if public {
		s.say("Anyone can open a pull request on a public repository, and its code would run here. In the\n" +
			"repository's Actions settings, require approval for all outside contributors.\n")
	}
	if r.organization() {
		s.say("Which repositories can use this machine is decided by the organization's Default runner group\n" +
			"(Settings > Actions > Runner groups). A job of any repository it allows can take a runner here, so\n" +
			"limit it to the ones above. It keeps public repositories out until you allow them.\n")
	}
	s.say("Each job gets a new %s, deleted after it:\n", s.platform.fresh)
	for _, shape := range shapes.shapes {
		s.say("  %-14s %d cores, %d GB, up to %d at once\n", shape.label, shape.cpu, shape.memoryGB, shape.n)
	}
	s.say("From then on the service registers runners at GitHub and creates and deletes its own %ss, without\n"+
		"asking, whenever %s.\n", s.platform.guest, s.platform.awake)
}

// provision creates the scale sets, or finds the ones an interrupted run created,
// and writes the configuration with their IDs.
func (s Setup) provision(ctx context.Context, cfg config.Config) error {
	s.say("\nRegistering this machine's runners at GitHub.\n")
	result, err := provision.Run(ctx, provision.Request{Config: cfg, Apply: true, Version: s.Version, Open: s.Provision,
		LoadKey: func(ctx context.Context, _, _, _ string) (*githubscaleset.PrivateKeySecret, error) { return s.key(ctx) }})
	if err != nil {
		return fmt.Errorf("register runners: %w", err)
	}
	var body bytes.Buffer
	if err := config.Encode(&body, result.Config); err != nil {
		return err
	}
	return autoupdate.AtomicWrite(s.Layout.ConfigPath, body.Bytes(), 0o600)
}

// finish gives the operator a first workflow.
func (s Setup) finish(repositories []repository) {
	s.say(`
To try it, put this in .github/workflows/%[1]s.yml of %[2]s:

name: %[1]s
on: pull_request
jobs:
  hello:
    # Code from a fork never runs on your machine.
    if: github.event.pull_request.head.repo.full_name == github.repository
    runs-on: [self-hosted, %[3]s]
    steps:
      - run: %[4]s

%[5]s
  Status:    "%[6]s/current/fleet" doctor
  Uninstall: %[7]s

`, s.platform.workflow, repositories[0].FullName, s.platform.example, s.platform.try, s.platform.advice, s.Layout.Root, s.uninstall())
}

// Remove takes away everything Run created.
func (s Setup) Remove(ctx context.Context) error {
	absent := errors.New("`fleet setup` did not install a fleet on this account; nothing was changed")
	if s.fleet() != "" && !exists(s.state(recordFile)) || !exists(s.Layout.Root) {
		return absent
	}
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	r, err := s.read()
	if err != nil {
		return err
	}
	if r == nil {
		// Setup ended before it created anything. Only what install.sh made is deleted,
		// because somebody may have begun to configure a node by hand here.
		releases := filepath.Join(s.Layout.Root, "releases")
		downloads, err := os.ReadDir(releases)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		s.say("Setup has created nothing yet. This deletes the downloads in %s:\n", releases)
		for _, download := range downloads {
			s.say("  %s\n", download.Name())
		}
		if err := s.confirm(ctx, removeWord, "nothing was changed"); err != nil {
			return err
		}
		if s.fleet() != "" {
			return absent // somebody configured one while the question was open
		}
		if err := os.RemoveAll(releases); err != nil {
			return err
		}
		// The link is install.sh's if its release is gone now. A directory goes only when it
		// is empty.
		link := filepath.Join(s.Layout.Root, autoupdate.CurrentGenerationLink)
		if _, err := os.Stat(link); errors.Is(err, fs.ErrNotExist) {
			_ = os.Remove(link)
		}
		for _, path := range []string{s.state("setup.lock"), s.Layout.StateDir, s.Layout.Root} {
			_ = os.Remove(path)
		}
		return nil
	}
	key, err := s.key(ctx)
	if err != nil {
		return err
	}
	defer key.Destroy()
	found, err := s.idle(ctx, *r, key)
	if err != nil {
		return err
	}
	if found.installation == 0 {
		s.say("GitHub does not accept the App of this machine on %s: it is not installed there, it was deleted, or this machine's clock is wrong.\n"+
			"So nothing can be deleted at GitHub. If its Actions settings still list runners named %s, delete them there.\n", r.Scope, r.Node)
	}
	s.say("This stops the service, deletes its runners at GitHub, and deletes its %ss, its image and %s.\n", s.platform.guest, s.Layout.Root)
	if err := s.confirm(ctx, removeWord, "nothing was changed"); err != nil {
		return err
	}
	installation := found.installation
	recheck := func() (presence, error) {
		again, err := s.idle(ctx, *r, key)
		if err == nil && again.installation != installation {
			err = errors.New("GitHub's answer about the App's installation has changed")
		}
		return again, err
	}
	// The question may have been open for hours.
	if _, err := recheck(); err != nil {
		return fmt.Errorf("nothing was changed; run uninstall again: %w", err)
	}
	host, err := s.host()
	if err != nil {
		return err
	}
	err = host.Remove(ctx)
	var authority *filelock.Lock
	if err == nil {
		authority, err = s.awaitStop(ctx)
	}
	if err != nil {
		return fmt.Errorf("the service may be stopped; run uninstall again, or setup to keep this machine: %w", err)
	}
	defer func() { _ = authority.Close() }()
	// The service is gone, so what is here now is all there will be.
	found, err = recheck()
	if err != nil {
		return fmt.Errorf("the service is stopped, but not removed; run uninstall again: %w\n"+
			"A %s that has no job on GitHub's Actions page does not end by itself now; end it with `%s`", err, s.platform.guest, s.platform.stop)
	}
	if err := s.leaveGitHub(ctx, *r, key, found); err != nil {
		return fmt.Errorf("the service is stopped, but GitHub still knows this machine; run uninstall again: %w", err)
	}
	for _, name := range found.guests {
		remove := s.platform.remove(name)
		if _, err := s.Command.Run(ctx, remove[0], remove[1:]...); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(remove, " "), err)
		}
	}
	if r.ImageRunner != "" && s.CleanBuild != nil {
		if err := s.CleanBuild(ctx); err != nil {
			return fmt.Errorf("what the image build left: %w", err)
		}
	}
	if err := filelock.RemoveDirectory(s.Layout.Root); err != nil {
		return fmt.Errorf("everything else is gone; delete this directory yourself: %w", err)
	}
	s.browse(ctx, "This machine is clean. GitHub lets only you delete the App itself, under Advanced", s.apps(*r)+"/"+r.Slug+"/advanced")
	return nil
}

// leftovers names the guests setup or its service created. One that runs, or whose
// state is not known, may be doing a job, so it stops the removal. So does a fleet that
// somebody configured by hand since setup last looked.
func (s Setup) leftovers(ctx context.Context, r record) ([]string, error) {
	if _, err := s.read(); err != nil {
		return nil, err
	}
	guests, err := s.Guests(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the %ss: %w", s.platform.guest, err)
	}
	var names []string
	for _, guest := range guests {
		if !s.owns(r, guest.Name) {
			continue
		}
		if guest.Power != domain.InstancePowerStopped {
			return nil, fmt.Errorf("the %s %s may still be running a job; run this again when it has ended", s.platform.guest, guest.Name)
		}
		names = append(names, guest.Name)
	}
	return names, nil
}

// awaitStop waits for the daemon to let go of its authority, which the kernel takes
// from a process that ended (ADR 0106), and holds it, so that none can start again.
func (s Setup) awaitStop(ctx context.Context) (*filelock.Lock, error) {
	for attempt := 0; ; attempt++ {
		lock, err := filelock.TryAcquire(s.state("fleet.db.authority.lock"))
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, filelock.ErrHeld) || attempt >= s.ReadyAttempts {
			return nil, fmt.Errorf("the service did not stop: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(s.Poll):
		}
	}
}

// presence is what is left of this node on the machine and at GitHub. Without an
// installation GitHub's part is empty.
type presence struct {
	guests       []string
	installation int64
	client       provision.Retirer
	sets         []int
}

// idle proves that this node has no job, and says what there is to remove. A job that
// GitHub gave one of its scale sets has no other machine to run on, so it stops the removal
// even before it has a guest.
func (s Setup) idle(ctx context.Context, r record, key *githubscaleset.PrivateKeySecret) (presence, error) {
	guests, err := s.leftovers(ctx, r)
	if err != nil {
		return presence{}, err
	}
	place, err := s.installation(ctx, r, key)
	// Before the image build there is no scale set, and GitHub shows none of a repository
	// that was named by mistake.
	if err != nil || place.ID == 0 || r.ImageRunner == "" {
		return presence{guests: guests, installation: place.ID}, err
	}
	client, err := s.Retirer(githubscaleset.GitHubAppAdminConfig{GitHubConfigURL: "https://github.com/" + r.Scope, ClientID: r.ClientID,
		InstallationID: place.ID, PrivateKey: key, System: "tart-runner-fleet", Version: s.Version, Subsystem: "setup"})
	if err != nil {
		return presence{}, err
	}
	found := presence{guests: guests, installation: place.ID, client: client}
	sets, err := client.List(ctx, "")
	if err != nil {
		return presence{}, fmt.Errorf("list the runners of %s (if it is gone, uninstall the App at GitHub first): %w", r.Scope, err)
	}
	for _, set := range sets {
		if !slices.ContainsFunc(s.platform.labels, func(label string) bool { return set.Name == r.scaleSet(label) }) {
			continue
		}
		jobs, err := client.Statistics(ctx, set.ID)
		if err != nil {
			return presence{}, err
		}
		if jobs.AssignedJobs > 0 || jobs.RunningJobs > 0 || jobs.BusyRunners > 0 {
			return presence{}, fmt.Errorf("GitHub still has jobs for %s; run uninstall again when they have ended or are canceled", set.Name)
		}
		found.sets = append(found.sets, set.ID)
	}
	return found, nil
}

// leaveGitHub deletes this node's scale sets and uninstalls its App.
func (s Setup) leaveGitHub(ctx context.Context, r record, key *githubscaleset.PrivateKeySecret, found presence) error {
	if found.installation == 0 {
		return nil
	}
	for _, id := range found.sets {
		if err := found.client.Delete(ctx, id); err != nil {
			return err
		}
	}
	token, err := key.AppJWT(r.ClientID, time.Now())
	if err != nil {
		return err
	}
	_, err = s.call(ctx, http.MethodDelete, fmt.Sprintf("/app/installations/%d", found.installation), token, nil)
	return err
}

func (s Setup) host() (autoupdate.ManagedHost, error) {
	return autoupdate.NewHost(autoupdate.LocalHostConfig{RootDir: s.Layout.Root, StateDir: s.Layout.StateDir,
		LaunchAgentsDir: s.Layout.UnitsDir, Domain: s.Layout.ServiceDomain, Repository: repositoryName,
		ReadyAttempts: s.ReadyAttempts, ReadyDelay: s.Poll}, s.Command)
}

func (s Setup) lock() (*filelock.Lock, error) {
	// Uninstall would delete a link and leave the key behind it.
	for _, directory := range []string{s.Layout.Root, s.Layout.StateDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return nil, err
		}
		if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
			return nil, cmp.Or(err, fmt.Errorf("%s must be a directory, not a link", directory))
		}
	}
	lock, err := filelock.TryAcquire(s.state("setup.lock"))
	if err != nil {
		return nil, fmt.Errorf("another setup is running: %w", err)
	}
	return lock, nil
}

func (s Setup) key(ctx context.Context) (*githubscaleset.PrivateKeySecret, error) {
	secret, err := credentials.PrivateKeyFile{}.Load(ctx, s.state(keyFile))
	if err != nil {
		return nil, err
	}
	defer secret.Destroy()
	return githubscaleset.NewPrivateKeySecret(secret.Reveal()), nil
}

// answer reads one line. An operator who left is not an operator who agreed.
func (s Setup) answer(ctx context.Context) (string, error) {
	type reply struct {
		line string
		err  error
	}
	// A read from a terminal cannot be cancelled, and Ctrl-C must end the wait.
	replies := make(chan reply, 1)
	go func() {
		line, err := s.In.ReadString('\n')
		replies <- reply{line, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-replies:
		if r.err != nil {
			return "", fmt.Errorf("no answer: %w", r.err)
		}
		return strings.TrimSpace(r.line), nil
	}
}

func (s Setup) confirm(ctx context.Context, word, otherwise string) error {
	s.say("\nType %s to go on: ", word)
	line, err := s.answer(ctx)
	if err != nil || line != word {
		return errors.Join(errors.New(otherwise), err)
	}
	return nil
}

// read returns nil when setup created nothing here.
func (s Setup) read() (*record, error) {
	body, err := os.ReadFile(s.state(recordFile)) // #nosec G304 -- fixed name in this node's own state.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var r record
	if err == nil {
		err = json.Unmarshal(body, &r)
	}
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", s.state(recordFile), err)
	}
	// Someone may have configured a node by hand after a setup that did not finish.
	file, err := os.Open(s.Layout.ConfigPath)
	if errors.Is(err, fs.ErrNotExist) {
		// Setup writes its configuration before anything else of a fleet exists.
		if path := s.fleet(); path != "" {
			return nil, fmt.Errorf("%s belongs to a fleet that setup did not install; nothing was changed", path)
		}
		return &r, nil
	}
	var cfg config.Config
	if err == nil {
		defer func() { _ = file.Close() }()
		cfg, err = config.Decode(file)
	}
	if err != nil || cfg.GitHub.SessionOwner != r.Node {
		return nil, errors.Join(fmt.Errorf("%s is not the configuration that setup wrote; nothing was changed", s.Layout.ConfigPath), err)
	}
	return &r, nil
}

func (s Setup) write(r record) error {
	body, _ := json.Marshal(r) // strings and booleans always encode
	return autoupdate.AtomicWrite(s.state(recordFile), body, 0o600)
}

// exists counts a path that cannot be read as present: absence must be proven.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}
