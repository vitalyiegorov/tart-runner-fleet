package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/credentials"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/hostpaths"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/provision"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/reconcile"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/scalesetaudit"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/setup"
)

const (
	exitSuccess     = 0
	exitFailure     = 1
	exitUsage       = 2
	exitNotFound    = 3
	exitUnavailable = 4
	exitDegraded    = 5
	exitUnsafe      = 6
	// recreateConfirmation is the exact token `scale-sets recreate` requires. It
	// names the mutation, as every other guarded confirmation in this surface
	// does, so no confirmation can be copied from one command to another.
	recreateConfirmation = "recreate-scale-set"
	// retireConfirmation is the exact token `scale-sets retire` requires.
	retireConfirmation  = "retire-scale-set"
	updateReadyAttempts = 150
	updateReadyDelay    = 2 * time.Second
)

// defaultVersion is reported when no build identity was injected, which is the
// case for `go run` and for tests.
const defaultVersion = "dev"

type apiClient interface {
	Status(context.Context) (adminapi.StatusEnvelope, error)
	Probe(context.Context, bool) (adminapi.Check, error)
	Metrics(context.Context) (string, error)
	Discharge(context.Context, adminapi.DischargeRequest) (adminapi.DischargeResult, error)
	Traffic(context.Context, time.Duration) (adminapi.TrafficEnvelope, error)
	FailedJobs(context.Context, time.Duration) (adminapi.FailedJobsEnvelope, error)
}

type dependencies struct {
	validateLocalHost        func(config.Config) error
	newClient                func(string, time.Duration) (apiClient, error)
	openConfig               func(string) (io.ReadCloser, error)
	loadPrivateKey           func(context.Context, string, string, string) (*githubscaleset.PrivateKeySecret, error)
	openProvision            func(githubscaleset.GitHubAppAdminConfig) (provision.Client, error)
	openReconcilingProvision func(githubscaleset.GitHubAppAdminConfig) (provision.Client, error)
	openAudit                func(githubscaleset.GitHubAppAdminConfig) (scalesetaudit.Client, error)
	openRunReader            func(githubscaleset.GitHubAppAdminConfig) (runReader, error)
	// openRecreate is the only port in this surface that can delete a GitHub
	// object. It is separate from openProvision so `provision` holds a client
	// that cannot delete a scale set at all (ADR 0056).
	openRecreate func(githubscaleset.GitHubAppAdminConfig) (provision.Recreater, error)
	// openRetire reaches a scope's FORMER configUrl only; it can list, count
	// and delete, never create (issue #475).
	openRetire  func(githubscaleset.GitHubAppAdminConfig) (provision.Retirer, error)
	writeConfig func(string, config.Config) error
	image       imageKind
	setup       func(context.Context, io.Writer, autoupdate.Command, string) (setup.Setup, error)
	command     autoupdate.Command
	version     string
}

// buildVersion reports the injected build identity, falling back to the
// development default when the CLI is constructed without one.
func (d dependencies) buildVersion() string {
	if d.version == "" {
		return defaultVersion
	}
	return d.version
}

type loadedSecret interface {
	Reveal() string
	Destroy()
}

type secretLoader func(context.Context, string, string, string) (loadedSecret, error)

func privateKeyLoader(load secretLoader) func(context.Context, string, string, string) (*githubscaleset.PrivateKeySecret, error) {
	return func(ctx context.Context, service, account, path string) (*githubscaleset.PrivateKeySecret, error) {
		secret, err := load(ctx, service, account, path)
		if err != nil {
			return nil, err
		}
		if secret == nil {
			return nil, operations.ErrInvalid
		}
		key := githubscaleset.NewPrivateKeySecret(secret.Reveal())
		secret.Destroy()
		return key, nil
	}
}

func defaultDependencies() dependencies {
	appKey := credentials.GitHubAppKey{}
	return dependencies{
		validateLocalHost: func(cfg config.Config) error {
			return app.ValidateLocalHost(cfg, runtime.GOOS, os.Stat, app.HostProductVersion)
		},
		newClient: func(endpoint string, timeout time.Duration) (apiClient, error) {
			return adminapi.NewClient(endpoint, timeout)
		},
		openConfig: func(path string) (io.ReadCloser, error) {
			return os.Open(path) // #nosec G304 -- explicit operator-selected config path.
		},
		loadPrivateKey: privateKeyLoader(func(ctx context.Context, service, account, path string) (loadedSecret, error) {
			return appKey.Load(ctx, service, account, path)
		}),
		openProvision: func(cfg githubscaleset.GitHubAppAdminConfig) (provision.Client, error) {
			return githubscaleset.NewProvisioner(cfg)
		},
		openReconcilingProvision: func(cfg githubscaleset.GitHubAppAdminConfig) (provision.Client, error) {
			provisioner, err := githubscaleset.NewProvisioner(cfg)
			if err != nil {
				return nil, err
			}
			provisioner.ReconcileDrift = true
			return provisioner, nil
		},
		openAudit: func(cfg githubscaleset.GitHubAppAdminConfig) (scalesetaudit.Client, error) {
			return githubscaleset.NewAuditor(cfg)
		},
		openRunReader: func(cfg githubscaleset.GitHubAppAdminConfig) (runReader, error) {
			return githubscaleset.NewRunReader(cfg)
		},
		openRecreate: func(cfg githubscaleset.GitHubAppAdminConfig) (provision.Recreater, error) {
			return githubscaleset.NewRecreater(cfg)
		},
		openRetire: func(cfg githubscaleset.GitHubAppAdminConfig) (provision.Retirer, error) {
			return githubscaleset.NewRetirer(cfg)
		},
		writeConfig: atomicWriteConfig,
		image:       imageFor(runtime.GOOS),
		setup: func(ctx context.Context, out io.Writer, command autoupdate.Command, version string) (setup.Setup, error) {
			return setup.ForThisHost(ctx, os.Stdin, out, command, version)
		},
		command: execCommand{},
		version: defaultVersion,
	}
}

// Execute runs the operator command surface. The caller owns process exit and
// signal handling; version is injected by the single fleet entry point so the
// CLI and the daemon can never report different builds.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer, version string) int {
	deps := defaultDependencies()
	deps.version = version
	return executeWith(ctx, args, stdout, stderr, deps)
}

func execute(args []string, stdout, stderr io.Writer) int {
	return executeWith(context.Background(), args, stdout, stderr, defaultDependencies())
}

func executeWith(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	connectionArgs, args := splitLeadingConnectionArgs(args)
	if len(args) == 0 {
		writeHelp(stderr)
		return exitUsage
	}
	switch args[0] {
	case "help", "--help", "-h":
		writeHelp(stdout)
		return exitSuccess
	case "version":
		return runVersion(args[1:], stdout, stderr, deps.buildVersion())
	case "api-version":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "usage: fleet api-version")
			return exitUsage
		}
		fmt.Fprintln(stdout, adminapi.APIVersion)
		return exitSuccess
	case "config":
		return runConfig(args[1:], stdout, stderr, deps)
	case "image":
		return runImage(ctx, args[1:], stdout, stderr, deps)
	case "setup", "uninstall":
		return runSetup(ctx, args, stdout, stderr, deps)
	case "scale-sets":
		return runScaleSets(ctx, args[1:], stdout, stderr, deps)
	case "update":
		return runUpdate(ctx, args[1:], stdout, stderr, deps)
	case "validate-config":
		return runConfig(append([]string{"validate"}, args[1:]...), stdout, stderr, deps)
	case "operations":
		// `operations` stays the read-only view; only the explicit `discharge`
		// subcommand mutates, so the guarded path can never be reached by a typo in
		// an observation command.
		if len(args) > 1 && args[1] == "discharge" {
			return runDischarge(ctx, connectionArgs, args[2:], stdout, stderr, deps)
		}
		return runRemote(ctx, args[0], appendConnectionArgs(connectionArgs, args[1:]), stdout, stderr, deps)
	case "traffic":
		return runTraffic(ctx, connectionArgs, args[1:], stdout, stderr, deps)
	case "lost-jobs":
		return runLostJobs(ctx, connectionArgs, args[1:], stdout, stderr, deps)
	case "status", "queues", "instances", "observations", "health", "doctor", "metrics":
		return runRemote(ctx, args[0], appendConnectionArgs(connectionArgs, args[1:]), stdout, stderr, deps)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		writeHelp(stderr)
		return exitUsage
	}
}

func appendConnectionArgs(connectionArgs, args []string) []string {
	remoteArgs := make([]string, 0, len(connectionArgs)+len(args))
	remoteArgs = append(remoteArgs, connectionArgs...)
	return append(remoteArgs, args...)
}

// runDischarge is the only mutating operator command. It mirrors the guarded
// convention of `scale-sets provision`: an exact --confirm token, a non-empty
// --reason, and a fail-closed refusal. The daemon re-checks every guard, so this
// is defence in depth and not the safety boundary.
//
// --reap-instance is separate and additive because it is the destructive half: it
// retires the phantom's durable row and then removes its stopped VM, in that
// order. The reverse order would leave a live row owning an absent VM, which turns
// the whole instance observation Unavailable and blocks planning host-wide with no
// VM left to prove anything (see docs/OPERATIONS.md).
func runDischarge(ctx context.Context, connectionArgs, args []string, stdout, stderr io.Writer, deps dependencies) int {
	flags := flag.NewFlagSet("fleet operations discharge", flag.ContinueOnError)
	flags.SetOutput(stderr)
	operation := flags.String("operation", "", "dead-lettered operation ID from `fleet operations`")
	instance := flags.String("instance", "", "owning instance ID the operation names")
	reap := flags.Bool("reap-instance", false, "also retire the instance row and delete its stopped VM")
	confirm := flags.String("confirm", "", "exact mutation confirmation")
	reason := flags.String("reason", "", "operator reason recorded in the audit log")
	opts, code := parseRemoteInto(flags, append(connectionArgs, args...), stderr)
	if code != exitSuccess {
		return code
	}
	if *operation == "" || *instance == "" {
		fmt.Fprintln(stderr, "usage: fleet operations discharge --operation ID --instance ID [--reap-instance] --confirm "+
			adminapi.DischargeConfirmation+" --reason \"text\"")
		return exitUsage
	}
	if *confirm != adminapi.DischargeConfirmation || strings.TrimSpace(*reason) == "" {
		fmt.Fprintln(stderr, "unsafe discharge: require --confirm "+adminapi.DischargeConfirmation+" and a non-empty --reason")
		return exitUnsafe
	}
	client, err := deps.newClient(opts.endpoint, opts.timeout)
	if err != nil {
		fmt.Fprintf(stderr, "connect: %v\n", err)
		return exitUnavailable
	}
	result, err := client.Discharge(ctx, adminapi.DischargeRequest{OperationID: *operation, InstanceID: *instance,
		ReapInstance: *reap, Confirm: *confirm, Reason: *reason})
	if err != nil {
		return dischargeError(stderr, err)
	}
	if opts.output == "json" {
		if err := writeJSON(stdout, result); err != nil {
			return exitFailure
		}
		return exitSuccess
	}
	fmt.Fprintf(stdout, "discharged %s\ninstance %s\noperation discharged %t\ninstance reaped %t\nvm deleted %t\n",
		result.OperationID, result.InstanceID, result.OperationDischarged, result.InstanceReaped, result.VMDeleted)
	return exitSuccess
}

// dischargeError reports the daemon's own bounded refusal code. A refused
// mutation is exit 6 (unsafe) so a script can never read it as success, except an
// unknown operation, which is exit 3 (not-found) because the operator simply named
// something that is not there.
func dischargeError(stderr io.Writer, err error) int {
	var refusal adminapi.Refusal
	if errors.As(err, &refusal) {
		fmt.Fprintf(stderr, "discharge refused: %s\n", refusal.Code)
		if refusal.Code == adminapi.RefusalUnknownOperation {
			return exitNotFound
		}
		return exitUnsafe
	}
	return remoteError(stderr, err)
}

type execCommand struct{}

func (execCommand) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput() // #nosec G204 -- arguments are validated release/update fields, never shell text.
}

func runUpdate(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	if len(args) == 0 || (args[0] != "adopt" && args[0] != "apply-latest" && args[0] != "finish-updater-handoff") {
		fmt.Fprintln(stderr, "usage: fleet update adopt|apply-latest|finish-updater-handoff [guarded flags]")
		return exitUsage
	}
	operation := args[0]
	flags := flag.NewFlagSet("fleet update "+operation, flag.ContinueOnError)
	flags.SetOutput(stderr)
	layout := hostpaths.Default()
	root := flags.String("root", layout.Root, "immutable installation root")
	stateDir := flags.String("state-dir", layout.StateDir, "fleet state directory")
	launchAgentsDir := flags.String("launch-agents-dir", layout.UnitsDir, "per-user service definition directory")
	repository := flags.String("repo", "vitalyiegorov/tart-runner-fleet", "GitHub release repository")
	mode := flags.String("mode", "authority", "preserved controller mode")
	configPath := flags.String("config", layout.ConfigPath, "persisted fleet configuration")
	endpoint := flags.String("endpoint", layout.Endpoint(), "local readiness endpoint")
	domain := flags.String("domain", layout.ServiceDomain, "per-user service supervisor domain")
	confirm := flags.String("confirm", "", "exact mutation confirmation")
	releaseDir := flags.String("release-dir", "", "current immutable release directory (adopt only)")
	interval := flags.Duration("interval", 5*time.Minute, "production release poll interval")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return exitUsage
	}
	wantConfirm := "automatic-release-update"
	switch operation {
	case "adopt":
		wantConfirm = "adopt-current-generation"
	case "finish-updater-handoff":
		wantConfirm = "automatic-updater-handoff"
	}
	if *confirm != wantConfirm {
		fmt.Fprintf(stderr, "unsafe update: require --confirm %s\n", wantConfirm)
		return exitUnsafe
	}
	host, err := autoupdate.NewHost(autoupdate.LocalHostConfig{RootDir: *root, StateDir: *stateDir,
		LaunchAgentsDir: *launchAgentsDir, Domain: *domain, Repository: *repository, UpdateInterval: *interval,
		ReadyAttempts: updateReadyAttempts, ReadyDelay: updateReadyDelay}, deps.command)
	if err != nil {
		fmt.Fprintf(stderr, "configure updater: %v\n", err)
		return exitFailure
	}
	if operation == "adopt" {
		if *releaseDir == "" {
			fmt.Fprintln(stderr, "adopt requires --release-dir")
			return exitUsage
		}
		candidate := autoupdate.Generation{Version: filepath.Base(filepath.Clean(*releaseDir)), Mode: *mode,
			ReleaseDir: *releaseDir, ConfigPath: *configPath, Endpoint: *endpoint}
		if err := host.Adopt(ctx, candidate); err != nil {
			fmt.Fprintf(stderr, "adopt generation: %v\n", err)
			return exitFailure
		}
		fmt.Fprintf(stdout, "automatic production updates enabled for %s\n", candidate.Version)
		return exitSuccess
	}
	if operation == "finish-updater-handoff" {
		if *releaseDir == "" {
			fmt.Fprintln(stderr, "finish-updater-handoff requires --release-dir")
			return exitUsage
		}
		candidate := autoupdate.Generation{Version: filepath.Base(filepath.Clean(*releaseDir)), Mode: *mode,
			ReleaseDir: *releaseDir, ConfigPath: *configPath, Endpoint: *endpoint}
		if err := host.FinishUpdaterHandoff(ctx, candidate); err != nil {
			fmt.Fprintf(stderr, "finish automatic updater handoff: %v\n", err)
			return exitFailure
		}
		fmt.Fprintf(stdout, "automatic updater handoff complete: %s\n", candidate.Version)
		return exitSuccess
	}
	if *releaseDir != "" {
		fmt.Fprintln(stderr, "--release-dir is valid only with adopt")
		return exitUsage
	}
	release, err := autoupdate.LatestProductionRelease(ctx, *root, *repository, deps.command, autoupdate.CurrentTarget())
	if err != nil {
		fmt.Fprintf(stderr, "resolve production release: %v\n", err)
		return exitFailure
	}
	candidate := autoupdate.Generation{Version: release.Version, Mode: *mode, ReleaseDir: release.Dir,
		ConfigPath: *configPath, Endpoint: *endpoint}
	applyErr := (autoupdate.Controller{Host: host}).Apply(ctx, candidate)
	// Collect superseded downloads whether or not this run adopted anything, and
	// that ordering is the whole of issue #287. The updater downloads and verifies
	// every release BEFORE the quiescence gate decides, so a node that never
	// reaches quiescence downloads forever and adopts nothing: the mac studio held
	// 26 generations, several GiB, while refusing every job for a 2 GiB disk
	// shortfall. A collector that only ran after a successful adoption would have
	// freed nothing there.
	pruneReleases(ctx, host, *root, stdout)
	if applyErr != nil {
		fmt.Fprintf(stderr, "apply production release: %v\n", applyErr)
		return exitFailure
	}
	fmt.Fprintf(stdout, "production generation is current: %s\n", release.Version)
	return exitSuccess
}

// pruneReleases reclaims the disk superseded generations hold, and says what it
// took. Unknown service references defer collection visibly; removal remains
// best-effort. Housekeeping never changes the release transaction result.
func pruneReleases(ctx context.Context, host autoupdate.ManagedHost, root string, stdout io.Writer) {
	current, err := host.Current(ctx)
	if err != nil {
		return
	}
	referenced, err := host.ReferencedReleases(ctx)
	if err != nil {
		fmt.Fprintln(stdout, "release pruning deferred: service references unavailable")
		return
	}
	if removed := autoupdate.PruneReleases(root, current.Version, autoupdate.DefaultRetainedReleases, referenced...); len(removed) > 0 {
		fmt.Fprintf(stdout, "pruned %d superseded release(s): %s\n", len(removed), strings.Join(removed, " "))
	}
}

func runScaleSets(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	if len(args) > 0 && args[0] == "audit" {
		return runScaleSetAudit(ctx, args[1:], stdout, stderr, deps)
	}
	if len(args) > 0 && args[0] == "recreate" {
		return runScaleSetRecreate(ctx, args[1:], stdout, stderr, deps)
	}
	if len(args) > 0 && args[0] == "retire" {
		return runScaleSetRetire(ctx, args[1:], stdout, stderr, deps)
	}
	if len(args) == 0 || args[0] != "provision" {
		fmt.Fprintln(stderr, "usage: fleet scale-sets provision --config path [--output table|json] [--apply --write --confirm provision-scale-sets --reason text] [--reconcile-drift]")
		fmt.Fprintln(stderr, "       fleet scale-sets audit --config path [--output table|json] [--strict]")
		fmt.Fprintln(stderr, "       fleet scale-sets recreate NAME --config path [--scope name] "+
			"--confirm recreate-scale-set --reason text")
		fmt.Fprintln(stderr, "       "+retireUsage)
		return exitUsage
	}
	flags := flag.NewFlagSet("fleet scale-sets provision", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "", "fleet configuration path")
	output := flags.String("output", "table", "output format: table or json")
	apply := flags.Bool("apply", false, "create missing scale sets after a complete drift-free plan")
	write := flags.Bool("write", false, "atomically persist returned IDs to the configuration")
	confirm := flags.String("confirm", "", "exact mutation confirmation")
	reason := flags.String("reason", "", "operator reason recorded outside secret material")
	reconcileDrift := flags.Bool("reconcile-drift", false,
		"repair an existing scale set whose GitHub object no longer matches configuration")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *path == "" || (*output != "table" && *output != "json") {
		return exitUsage
	}
	if *apply && (!*write || *confirm != "provision-scale-sets" || strings.TrimSpace(*reason) == "") {
		fmt.Fprintln(stderr, "unsafe apply: require --write --confirm provision-scale-sets and a non-empty --reason")
		return exitUnsafe
	}
	if !*apply && (*write || *confirm != "" || *reason != "") {
		fmt.Fprintln(stderr, "mutation flags require --apply")
		return exitUsage
	}
	cfg, code := readConfig(*path, stderr, deps)
	if code != exitSuccess {
		return code
	}
	// Repairing an existing GitHub object is a strictly larger authority than
	// creating a missing one, so it needs its own opt-in rather than riding along
	// on the provision confirmation.
	open := deps.openProvision
	if *reconcileDrift {
		open = deps.openReconcilingProvision
	}
	result, err := provision.Run(ctx, provision.Request{Config: cfg, Apply: *apply, ReconcileDrift: *reconcileDrift,
		LoadKey: deps.loadPrivateKey, Open: open, Version: deps.buildVersion()})
	if err != nil {
		fmt.Fprintf(stderr, "provision scale sets: %v\n", err)
		if errors.Is(err, operations.ErrConflict) || errors.Is(err, operations.ErrUncertain) {
			return exitUnsafe
		}
		return exitFailure
	}
	if *apply {
		if err := deps.writeConfig(*path, result.Config); err != nil {
			fmt.Fprintf(stderr, "persist config: %v\n", err)
			return exitFailure
		}
	}
	if *output == "json" {
		if err := writeJSON(stdout, result.Changes); err != nil {
			return exitFailure
		}
	} else {
		for _, change := range result.Changes {
			fmt.Fprintf(stdout, "%s\t%s\t%s\t%d\t%s\n", change.Scope, change.Profile, change.Name, change.ID, change.Action)
		}
	}
	return exitSuccess
}

// runScaleSetAudit reads the scale sets GitHub holds for every configured scope
// and reports the ones this node does not serve.
//
// It is read-only and bounded: one listing per scope, one read per parked set,
// no loop. What it produces is EVIDENCE, not a verdict: one node reads GitHub's
// per-set statistics, and on 2026-09-21 an ordinary backlog queued behind a
// sibling's capacity read exactly like a stranding from here (ADR 0054
// amendment). So the default exit is 0 with the findings printed, and only
// --strict -- for an operator who accepts the false positive -- exits 5.
//
// Exit 4 is an audit that was unavailable or could not produce a trustworthy
// result: an unreachable GitHub, a missing credential, an answer too uncertain
// to classify. It is never reported as a pass, because "GitHub did not answer"
// and "no set is parked" are the two states issue #164 was lost between. Only a
// malformed request is exit 2.
func runScaleSetAudit(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	flags := flag.NewFlagSet("fleet scale-sets audit", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "", "fleet configuration path")
	output := flags.String("output", "table", "output format: table or json")
	strict := flags.Bool("strict", false, "exit 5 when a parked set holds work with no registered runner")
	endpoint := flags.String("endpoint", adminapi.DefaultEndpoint(),
		"local endpoint of the daemon that observes this node's own sets")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *path == "" ||
		(*output != "table" && *output != "json") {
		return exitUsage
	}
	cfg, code := readConfig(*path, stderr, deps)
	if code != exitSuccess {
		return code
	}
	local, observed := localScaleSetObservation(ctx, deps, *endpoint)
	result, err := scalesetaudit.Run(ctx, scalesetaudit.Request{Config: cfg, LoadKey: deps.loadPrivateKey,
		Open: deps.openAudit, Version: deps.buildVersion(), Now: time.Now, Local: local})
	if err != nil {
		fmt.Fprintf(stderr, "audit scale sets: %v\n", err)
		if errors.Is(err, operations.ErrInvalid) {
			return exitUsage
		}
		return exitUnavailable
	}
	if *output == "json" {
		if err := writeJSON(stdout, result.ScaleSets); err != nil {
			return exitFailure
		}
	} else {
		for _, set := range result.ScaleSets {
			fmt.Fprintf(stdout, "%s\t%d\t%s\t%s\tassigned=%d\tbusy=%d\tregistered=%d\tidle=%d\n",
				set.Scope, set.ID, set.Name, set.State, set.Assigned, set.Busy, set.Registered, set.Idle)
		}
	}
	// The bound finding is a verdict and exits 5 on its own, with or without
	// --strict: every term in it is this node's own reading of an object this
	// node polls, which is exactly what the parked evidence can never be.
	wedged := result.Wedged()
	for _, set := range wedged {
		fmt.Fprintln(stderr, set.WedgedReason())
	}
	if !observed && unjudgedBoundSets(result) > 0 {
		fmt.Fprintf(stderr, "%d bound sets were not judged: this node could not be observed at %s, and an "+
			"unobserved instance count is not an absent instance\n", unjudgedBoundSets(result), endpointOrDefault(*endpoint))
	}
	strandings := result.Strandings()
	for _, set := range strandings {
		fmt.Fprintln(stderr, set.Reason())
	}
	if len(strandings) > 0 {
		fmt.Fprintf(stderr, "evidence: %d parked set(s) hold work with no registered runner; "+
			"a sibling node may be serving them -- run this audit on every node before acting\n", len(strandings))
		if *strict {
			return exitDegraded
		}
	}
	if len(wedged) > 0 {
		return exitDegraded
	}
	return exitSuccess
}

func endpointOrDefault(endpoint string) string {
	if strings.TrimSpace(endpoint) == "" {
		return adminapi.DefaultEndpoint()
	}
	return endpoint
}

// unjudgedBoundSets counts the sets this node serves that read like issue #336
// -- GitHub holds work for them and no runner is registered -- and that the
// audit could not judge, because nothing could say whether this node holds an
// instance for them or how long the reading has stood.
func unjudgedBoundSets(result scalesetaudit.Result) int {
	unjudged := 0
	for _, set := range result.ScaleSets {
		if set.State == scalesetaudit.Bound && set.Assigned > 0 && set.Busy > 0 && set.Registered == 0 &&
			set.Instances == nil {
			unjudged++
		}
	}
	return unjudged
}

// localScaleSetObservation asks the daemon on this node what it sees of the
// sets this node serves. Only the daemon can answer: the instance count is its
// own, and the clock a stranding has to outlive is kept across its audits,
// which one command run cannot reconstruct.
//
// A daemon that cannot be reached, or that reports nothing about a set, leaves
// that set UNOBSERVED. The command says so rather than reading silence as "no
// instance", which would turn every ordinary boot into a finding.
func localScaleSetObservation(ctx context.Context, deps dependencies, endpoint string) (
	func(string, int) (scalesetaudit.Observation, bool), bool) {
	client, err := deps.newClient(endpointOrDefault(endpoint), 5*time.Second)
	if err != nil {
		return nil, false
	}
	status, err := client.Status(ctx)
	if err != nil {
		return nil, false
	}
	stranded := make(map[scalesetaudit.Key]adminapi.StrandedScaleSet, len(status.Data.StrandedScaleSets))
	for _, row := range status.Data.StrandedScaleSets {
		stranded[scalesetaudit.Key{Scope: row.Scope, ID: row.ScaleSetID}] = row
	}
	return func(scope string, id int) (scalesetaudit.Observation, bool) {
		row, flagged := stranded[scalesetaudit.Key{Scope: scope, ID: id}]
		if !flagged {
			return scalesetaudit.Observation{}, false
		}
		// The daemon publishes a row only for a set it has already judged against
		// every term, so the two counts the predicate re-derives here are the ones
		// that row stands on: no instance, and an empty queue.
		return scalesetaudit.Observation{Instances: 0, Queued: 0, HoldingSince: row.HoldingSince}, true
	}, true
}

// runScaleSetRecreate deletes one runner scale set on GitHub and provisions a
// replacement under the same name, then writes the new id into the
// configuration.
//
// It is the second guarded operator mutation in this surface, and it follows
// `operations discharge` exactly: an exact --confirm token, a non-empty
// --reason, and a fail-closed refusal. It is needed because a stranded bound
// set cannot be repaired in place -- GitHub's counters for the object are the
// fault (issue #336, ADR 0056) -- and until now the only remedy was a program
// an operator compiled in /tmp against the SDK.
//
// It does NOT restart the daemon. Binding the new id is a service action with
// its own evidence, and a command that deletes a GitHub object and restarts the
// controller in one breath leaves nobody able to say which half failed.
func runScaleSetRecreate(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	flags := flag.NewFlagSet("fleet scale-sets recreate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "", "fleet configuration path")
	scope := flags.String("scope", "", "scope name, when one scale-set name is carried by more than one scope")
	confirm := flags.String("confirm", "", "exact mutation confirmation")
	reason := flags.String("reason", "", "operator reason recorded outside secret material")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "usage: fleet scale-sets recreate NAME --config path [--scope name] "+
			"--confirm recreate-scale-set --reason text")
		return exitUsage
	}
	name := args[0]
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *path == "" {
		return exitUsage
	}
	if *confirm != recreateConfirmation || strings.TrimSpace(*reason) == "" {
		fmt.Fprintf(stderr, "unsafe recreate: require --confirm %s and a non-empty --reason\n", recreateConfirmation)
		return exitUnsafe
	}
	cfg, code := readConfig(*path, stderr, deps)
	if code != exitSuccess {
		return code
	}
	result, err := provision.Recreate(ctx, provision.RecreateRequest{Config: cfg, Scope: *scope, Name: name,
		LoadKey: deps.loadPrivateKey, Open: deps.openRecreate, Version: deps.buildVersion()})
	if err != nil {
		fmt.Fprintf(stderr, "recreate scale set: %v\n", err)
		return scaleSetMutationExit(err)
	}
	// The substitution is reported BEFORE the write is attempted. The GitHub
	// object already exists at this point, and an operator whose disk refused
	// the write still has to bind the replacement by hand -- which they cannot
	// do without its id.
	fmt.Fprintf(stdout, "%s\t%s\t%s\t%d -> %d\n", result.Scope, result.Profile, result.Name, result.OldID, result.NewID)
	// The write is the only durable effect on this node: a configuration still
	// naming the deleted id would leave the daemon polling nothing.
	if err := deps.writeConfig(*path, result.Config); err != nil {
		fmt.Fprintf(stderr, "persist config: %v\n", err)
		fmt.Fprintf(stderr, "scale set %d exists on GitHub: write its id into %s by hand, then restart the daemon\n",
			result.NewID, *path)
		return exitFailure
	}
	fmt.Fprintf(stdout, "restart the daemon so it binds scale set %d; this command does not restart it\n", result.NewID)
	return exitSuccess
}

const retireUsage = "fleet scale-sets retire NAME --config path --scope name --from configUrl " +
	"--confirm retire-scale-set --reason text"

// runScaleSetRetire deletes one runner scale set still registered at a scope's
// FORMER configUrl, after the scope moved -- for example from a repository to
// an organization (issue #475, ADR 0090). Without it the old set keeps its
// labels and no listener, and GitHub can assign it jobs nobody will run.
//
// It is the third guarded mutation in this surface and mirrors recreate: an
// exact --confirm token, a non-empty --reason, and fail-closed refusals. It
// never touches the configuration and never restarts anything.
func runScaleSetRetire(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	flags := flag.NewFlagSet("fleet scale-sets retire", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "", "fleet configuration path")
	scope := flags.String("scope", "", "the scope that used to register the set at --from")
	from := flags.String("from", "", "the scope's former GitHub configUrl, where the old set is registered")
	confirm := flags.String("confirm", "", "exact mutation confirmation")
	reason := flags.String("reason", "", "operator reason recorded outside secret material")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "usage: "+retireUsage)
		return exitUsage
	}
	name := args[0]
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *path == "" || *scope == "" || *from == "" {
		fmt.Fprintln(stderr, "usage: "+retireUsage)
		return exitUsage
	}
	if *confirm != retireConfirmation || strings.TrimSpace(*reason) == "" {
		fmt.Fprintf(stderr, "unsafe retire: require --confirm %s and a non-empty --reason\n", retireConfirmation)
		return exitUnsafe
	}
	cfg, code := readConfig(*path, stderr, deps)
	if code != exitSuccess {
		return code
	}
	result, err := provision.Retire(ctx, provision.RetireRequest{Config: cfg, Scope: *scope, Name: name, From: *from,
		LoadKey: deps.loadPrivateKey, OpenAudit: deps.openAudit, Open: deps.openRetire, Version: deps.buildVersion()})
	if err != nil {
		fmt.Fprintf(stderr, "retire scale set: %v\n", err)
		return scaleSetMutationExit(err)
	}
	fmt.Fprintf(stdout, "%s\t%s\t%s\t%d retired\n", result.Scope, result.Name, result.From, result.ID)
	return exitSuccess
}

// scaleSetMutationExit is the one mapping from a guarded scale-set mutation's
// refusal to its exit code.
func scaleSetMutationExit(err error) int {
	switch {
	case errors.Is(err, operations.ErrNotFound):
		return exitNotFound
	case errors.Is(err, operations.ErrConflict), errors.Is(err, operations.ErrUncertain):
		return exitUnsafe
	case errors.Is(err, operations.ErrInvalid):
		return exitUsage
	}
	return exitFailure
}

// readConfig is the one way this surface opens a configuration: open, decode,
// close, and report each failure as itself.
func readConfig(path string, stderr io.Writer, deps dependencies) (config.Config, int) {
	file, err := deps.openConfig(path)
	if err != nil {
		fmt.Fprintf(stderr, "open config: %v\n", err)
		return config.Config{}, exitFailure
	}
	cfg, decodeErr := config.Decode(file)
	closeErr := file.Close()
	if decodeErr != nil {
		fmt.Fprintf(stderr, "invalid config: %v\n", decodeErr)
		return config.Config{}, exitFailure
	}
	if closeErr != nil {
		fmt.Fprintf(stderr, "close config: %v\n", closeErr)
		return config.Config{}, exitFailure
	}
	return cfg, exitSuccess
}

func atomicWriteConfig(path string, cfg config.Config) error {
	return atomicWriteConfigWith(path, cfg, atomicConfigOps{
		createTemp: func(directory, pattern string) (atomicConfigFile, error) { return os.CreateTemp(directory, pattern) },
		remove:     os.Remove,
		rename:     os.Rename,
	})
}

type atomicConfigFile interface {
	io.Writer
	Name() string
	Chmod(os.FileMode) error
	Sync() error
	Close() error
}

type atomicConfigOps struct {
	createTemp func(string, string) (atomicConfigFile, error)
	remove     func(string) error
	rename     func(string, string) error
}

func atomicWriteConfigWith(path string, cfg config.Config, ops atomicConfigOps) error {
	directory := filepath.Dir(path)
	temporary, err := ops.createTemp(directory, ".fleet-config-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	remove := true
	defer func() {
		if remove {
			_ = ops.remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := config.Encode(temporary, cfg); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := ops.rename(temporaryPath, path); err != nil {
		return err
	}
	remove = false
	return nil
}

func splitLeadingConnectionArgs(args []string) (connectionArgs, remaining []string) {
	for len(args) > 0 {
		switch {
		case args[0] == "--endpoint" || args[0] == "--timeout":
			connectionArgs = append(connectionArgs, args[0])
			args = args[1:]
			if len(args) == 0 {
				return connectionArgs, nil
			}
			connectionArgs = append(connectionArgs, args[0])
			args = args[1:]
		case strings.HasPrefix(args[0], "--endpoint=") || strings.HasPrefix(args[0], "--timeout="):
			connectionArgs = append(connectionArgs, args[0])
			args = args[1:]
		default:
			return connectionArgs, args
		}
	}
	return connectionArgs, args
}

type remoteOptions struct {
	endpoint     string
	timeout      time.Duration
	output       string
	requireReady bool
	// requireHealthy is the release transaction's gate (ADR 0052): the daemon is
	// working, whether or not it is admitting. --require-ready keeps its older,
	// stronger meaning for everyone whose question is "will this node take work".
	requireHealthy bool
}

func parseRemote(command string, args []string, stderr io.Writer) (remoteOptions, int) {
	flags := flag.NewFlagSet("fleet "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	return parseRemoteInto(flags, args, stderr)
}

// parseRemoteInto adds the shared connection and output flags to a caller's flag
// set, so a guarded command accepts exactly the same --endpoint/--timeout/--output
// grammar as an observation command without restating it.
func parseRemoteInto(flags *flag.FlagSet, args []string, stderr io.Writer) (remoteOptions, int) {
	opts := remoteOptions{}
	flags.StringVar(&opts.endpoint, "endpoint", adminapi.DefaultEndpoint(), "local unix:// or loopback http:// endpoint")
	flags.DurationVar(&opts.timeout, "timeout", 5*time.Second, "request timeout (maximum 30s)")
	flags.StringVar(&opts.output, "output", "table", "output format: table or json")
	flags.StringVar(&opts.output, "o", "table", "output format: table or json")
	flags.BoolVar(&opts.requireReady, "require-ready", false, "exit 5 unless the controller is ready")
	flags.BoolVar(&opts.requireHealthy, "require-healthy", false, "exit 5 unless the controller is healthy (ticking; may have withdrawn its sessions)")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		if err == nil {
			fmt.Fprintln(stderr, "unexpected positional arguments")
		}
		return remoteOptions{}, exitUsage
	}
	if opts.output != "table" && opts.output != "json" {
		fmt.Fprintf(stderr, "invalid output %q: use table or json\n", opts.output)
		return remoteOptions{}, exitUsage
	}
	if opts.timeout <= 0 || opts.timeout > 30*time.Second {
		fmt.Fprintln(stderr, "invalid timeout: use a duration between 0 and 30s")
		return remoteOptions{}, exitUsage
	}
	return opts, exitSuccess
}

func runRemote(ctx context.Context, command string, args []string, stdout, stderr io.Writer, deps dependencies) int {
	opts, code := parseRemote(command, args, stderr)
	if code != exitSuccess {
		return code
	}
	client, err := deps.newClient(opts.endpoint, opts.timeout)
	if err != nil {
		fmt.Fprintf(stderr, "connect: %v\n", err)
		return exitUnavailable
	}
	switch command {
	case "metrics":
		metrics, err := client.Metrics(ctx)
		if err != nil {
			return remoteError(stderr, err)
		}
		fmt.Fprint(stdout, metrics)
		return exitSuccess
	case "health":
		return runHealth(ctx, client, opts.output, stdout, stderr)
	case "doctor":
		return runDoctor(ctx, client, opts.output, stdout, stderr)
	default:
		status, err := client.Status(ctx)
		if err != nil {
			return remoteError(stderr, err)
		}
		if opts.output == "json" {
			if err := writeJSON(stdout, viewFor(command, status)); err != nil {
				return remoteError(stderr, err)
			}
		} else {
			renderCommand(stdout, command, status)
		}
		if opts.requireReady && !status.Data.Ready.OK {
			return exitDegraded
		}
		if opts.requireHealthy && !status.Data.EffectiveHealthy().OK {
			return exitDegraded
		}
		return exitSuccess
	}
}

func viewFor(command string, status adminapi.StatusEnvelope) any {
	switch command {
	case "queues":
		if len(status.Data.ScopeQueues) > 0 {
			return struct {
				Profiles []adminapi.Queue      `json:"profiles"`
				Scopes   []adminapi.ScopeQueue `json:"scopes"`
			}{Profiles: status.Data.Queues, Scopes: status.Data.ScopeQueues}
		}
		return status.Data.Queues
	case "instances":
		return status.Data.Instances
	case "operations":
		return status.Data.Operations
	case "observations":
		return status.Data.Observations
	default:
		return status
	}
}

func runHealth(ctx context.Context, client apiClient, output string, stdout, stderr io.Writer) int {
	live, err := client.Probe(ctx, false)
	if err != nil {
		return remoteError(stderr, err)
	}
	ready, err := client.Probe(ctx, true)
	if err != nil {
		return remoteError(stderr, err)
	}
	result := struct {
		APIVersion string         `json:"apiVersion"`
		Live       adminapi.Check `json:"live"`
		Ready      adminapi.Check `json:"ready"`
	}{adminapi.APIVersion, live, ready}
	if output == "json" {
		_ = writeJSON(stdout, result)
	} else {
		renderCheck(stdout, "live", live)
		renderCheck(stdout, "ready", ready)
	}
	if !live.OK || !ready.OK {
		return exitDegraded
	}
	return exitSuccess
}

// reservationDetail says what the fleet is standing capacity by for, in one
// line, whether or not the check passes. A passing check with no detail would
// leave the reservation exactly as unobservable as it was before issue #226.
// runnerVersionDetail renders what each base image carries. A failing check
// reports the reasons the daemon computed; a passing one still lists every
// image and the floor it cleared, because the acceptance criterion of issue #206
// is that the version in service is visible without SSH-ing into a guest, and a
// bare "ok" would leave it exactly as invisible as it was.
func runnerVersionDetail(status adminapi.Status, check adminapi.Check) string {
	if !check.OK {
		return joinReasons(check)
	}
	if len(status.RunnerImages) == 0 {
		return "not reported by this daemon"
	}
	carried := make([]string, 0, len(status.RunnerImages))
	for _, image := range status.RunnerImages {
		carried = append(carried, image.Platform+" "+image.Version)
	}
	return fmt.Sprintf("%s (floor %s)", strings.Join(carried, ", "), status.RunnerImages[0].Floor)
}

// cacheGateDetail renders the gate verdict: the reasons when it fails, the
// posture when it passes, and "not reported" when the daemon published no check.
func cacheGateDetail(status adminapi.Status, check adminapi.Check) string {
	switch {
	case status.CacheGateCheck == nil || status.CacheGate == nil:
		return "not reported by this daemon"
	case !check.OK:
		return joinReasons(check)
	case status.CacheGate.URL == "":
		return "no gate configured; guests use what their image says"
	}
	if status.CacheGate.NPMRegistry != "" {
		return "verified " + status.CacheGate.URL + "; npm cache " + status.CacheGate.NPMRegistry
	}
	return "verified " + status.CacheGate.URL
}

// imageToolsDetail renders the tool-drift verdict on the runner-version row's
// terms: the reasons when it fails, what each image carries when it passes, and
// "not reported" — never a pass — when the daemon published no check.
func imageToolsDetail(status adminapi.Status, check adminapi.Check) string {
	if status.ImageToolCheck == nil {
		return "not reported by this daemon"
	}
	if !check.OK {
		return joinReasons(check)
	}
	if len(status.ImageTools) == 0 {
		return "no base image is booted on this node"
	}
	carried := make([]string, 0, len(status.ImageTools))
	for _, image := range status.ImageTools {
		tools := "none declared"
		if len(image.Declared) > 0 {
			tools = strings.Join(image.Declared, " ")
		}
		carried = append(carried, image.Platform+" "+tools)
	}
	return strings.Join(carried, "; ") + "; every pinned version is carried"
}

// guestConsoleDetail states the node's posture in one line, whether or not the
// check passes, on the same terms as runnerVersionDetail: a bare "ok" would
// leave the question — can a dead guest leave evidence? — as invisible as it
// was before issue #259.
func updateDrainDetail(status adminapi.Status, check adminapi.Check) string {
	if !check.OK {
		// A drain that has already reached zero instances is either one gate away
		// from applying or stuck, and those two look identical from a queue. Say
		// which: ADR 0052 lets a withdrawn but healthy node take the release, so
		// the only remaining blocker worth naming is unhealthiness, and an
		// operator watching a drain that can never end deserves the reason rather
		// than the wait (#320).
		if liveInstances(status) == 0 {
			healthy := status.EffectiveHealthy()
			if healthy.OK {
				return joinReasons(check) + "; zero instances and healthy: the release may apply now"
			}
			return joinReasons(check) + "; zero instances but not healthy (" + joinReasons(healthy) +
				"): the candidate is blocked until this node ticks cleanly again"
		}
		return joinReasons(check)
	}
	if status.UpdateDrain == nil {
		return "not reported by this daemon"
	}
	if status.UpdateDrain.Candidate != "" {
		return "candidate " + status.UpdateDrain.Candidate + " waiting, admitting normally"
	}
	return "running the newest generation on disk"
}

// liveInstances totals the instances this node publishes. It is the same count
// the update transaction's quiescence gate reads, so the doctor row and the
// gate agree about whether anything is running.
func liveInstances(status adminapi.Status) int {
	live := 0
	for _, instance := range status.Instances {
		live += instance.Count
	}
	return live
}

func sessionYieldDetail(status adminapi.Status, check adminapi.Check) string {
	if !check.OK {
		return joinReasons(check)
	}
	if status.SessionYield == nil {
		return "not reported by this daemon"
	}
	return "holding its scale-set sessions"
}

// membershipDetail says where this node stands under ADR 0063 whichever way the
// check reads, because a set the node excluded on purpose and a set nobody is
// offering work to look identical from the queues.
func membershipDetail(status adminapi.Status, check adminapi.Check) string {
	if !check.OK {
		return joinReasons(check)
	}
	member := status.Membership
	if member == nil {
		return "no membership declared, or not reported by this daemon"
	}
	if len(check.Reasons) == 0 {
		return member.Mode + ": every bound scale set is serving"
	}
	return member.Mode + ", " + member.State + ": " + joinReasons(check)
}

func guestConsoleDetail(status adminapi.Status, check adminapi.Check) string {
	if !check.OK {
		return joinReasons(check)
	}
	console := status.GuestConsole
	if console == nil {
		return "not reported by this daemon"
	}
	if !console.BootsLinuxGuests {
		return "no Linux guests booted on this node"
	}
	if !console.SerialLogConfigured {
		return "serial console NOT captured"
	}
	return "serial console captured"
}

func oomProtectionDetail(status adminapi.Status, check adminapi.Check) string {
	if !check.OK {
		return joinReasons(check)
	}
	posture := status.OOMProtection
	if posture == nil {
		return "not reported by this daemon"
	}
	if !posture.RunsContainerGuests || posture.GuestOOMScoreAdj == nil {
		return "not applicable: this node runs no Linux container guests"
	}
	if posture.RequiredOOMScoreAdj == nil {
		return fmt.Sprintf("guests run at oom_score_adj %d", *posture.GuestOOMScoreAdj)
	}
	return fmt.Sprintf("guests run at oom_score_adj %d (needs %d or lower)", *posture.GuestOOMScoreAdj, *posture.RequiredOOMScoreAdj)
}

func reservationDetail(status adminapi.Status, check adminapi.Check) string {
	if !check.OK {
		return joinReasons(check)
	}
	held := status.Reservation
	if held == nil {
		return "no reservation held" + envelopeSuffix(status)
	}
	return fmt.Sprintf("%s (%s) held %s on the %s axis%s", held.Demand, held.Profile,
		renderSeconds(held.HeldSeconds), axisOrUnjudged(held.Axis), envelopeSuffix(status))
}

// envelopeSuffix names the capacity the axis was decided against, so the line an
// operator reads is a complete argument rather than half of one.
//
// It is the aged vector that is quoted, because that is the envelope a
// reservation's axis is judged in. The young vector follows only when the two
// differ — they differ by exactly the advisory CPU-idle clamp, so on a quiet
// host they are equal and repeating the same numbers would be noise. Issue #263
// is what a missing suffix costs: a `vector` hold whose head demonstrably fitted
// every published number, argued over SSH for hours, because the envelope the
// tick actually used was never written down.
func envelopeSuffix(status adminapi.Status) string {
	envelope := status.Envelope
	if envelope == nil {
		return ""
	}
	suffix := fmt.Sprintf(", envelope %s", renderVector(envelope.AgedCPU, envelope.AgedMemoryMiB, envelope.AgedSlots))
	if envelope.AgedCPU != envelope.CPU || envelope.AgedMemoryMiB != envelope.MemoryMiB || envelope.AgedSlots != envelope.Slots {
		suffix += fmt.Sprintf(" aged, %s young", renderVector(envelope.CPU, envelope.MemoryMiB, envelope.Slots))
	}
	return suffix
}

func renderVector(cpu, memoryMiB, slots int) string {
	return fmt.Sprintf("%d cpu / %d MiB / %d slots", cpu, memoryMiB, slots)
}

// readyDetail says in one line why a node is not ready. The readiness reasons name
// only the symptom, such as critical_observation_stale. The observations carry the
// cause, and an operator who does not know that spends the outage looking for it
// (issue #160). Observations that failed alike are counted together, because an
// outage fails every GitHub session at once.
func readyDetail(status adminapi.Status) string {
	reasons := joinReasons(status.Ready)
	if status.Ready.OK {
		return reasons
	}
	counts := map[string]int{}
	// An observation that stopped being renewed keeps its last answer, "fresh". Its
	// age is what gives it away.
	var oldest adminapi.Observation
	for _, observation := range status.Observations {
		if observation.Freshness == "fresh" {
			if observation.AgeSeconds > oldest.AgeSeconds {
				oldest = observation
			}
			continue
		}
		name := observation.Name
		if strings.HasPrefix(name, "github-rest-") {
			name = "GitHub queue"
		} else if strings.HasPrefix(name, "github-") {
			name = "GitHub session"
		}
		cause := name + " " + observation.Freshness
		if observation.Detail != "" {
			cause += ": " + observation.Detail
		}
		counts[cause]++
	}
	if slices.Contains(status.Ready.Reasons, "critical_observation_expired") && oldest.Name != "" {
		counts[oldest.Name+" last renewed "+formatAge(oldest.AgeSeconds)+" ago"]++
	}
	if len(counts) == 0 {
		return reasons
	}
	causes := make([]string, 0, len(counts))
	for cause, count := range counts {
		if count > 1 {
			cause = fmt.Sprintf("%d x %s", count, cause)
		}
		causes = append(causes, cause)
	}
	slices.Sort(causes)
	return strings.Join(causes, "; ") + " (" + reasons + ")"
}

// admissionDetail says whether this node is taking work, and how close it is to
// stopping.
//
// A daemon that predates the check says so rather than printing a bare "ok". The
// distinction is the whole point of issue #286: silence read as health is what
// let the mac studio refuse every job for two and a half hours behind ten
// passing checks, and a check that cannot tell "healthy" from "not asked" would
// reproduce that with an extra line.
func admissionDetail(status adminapi.Status, check adminapi.Check) string {
	if status.AdmissionCheck == nil {
		return "not reported by this daemon"
	}
	if detail := joinReasons(check); detail != "" && detail != "ok" {
		return detail
	}
	return "admitting; no configured floor is near"
}

// ingestDetail says whether GitHub is holding work this node's sessions have not
// been offered. An older daemon says so rather than printing a bare "ok", for
// the reason the admission line does: a check that cannot tell "healthy" from
// "not asked" reproduces the silence issue #292 is about.
func ingestDetail(status adminapi.Status, check adminapi.Check) string {
	if status.IngestCheck == nil {
		return "not reported by this daemon"
	}
	if detail := joinReasons(check); detail != "" && detail != "ok" {
		return detail
	}
	return "every set is being offered the work GitHub has for it"
}

// parkedScaleSetDetail says whether a scale set GitHub is holding work for is
// one this node does not serve.
//
// Three states, never two. A daemon that predates the check says so. A daemon
// that publishes it and has never completed an audit says "not audited" -- an
// observe-mode node never audits, and rendering that as health is exactly the
// PASS issue #164 spent 4.5 hours reading.
//
// The row never FAILS (ADR 0054 amendment, 2026-09-21). One node cannot tell a
// stranding from a sibling's ordinary backlog: on 2026-09-21 three of the mac
// mini's bound sets read `assigned>0 busy>0 registered=0` from the Linux node
// while their jobs were merely queued behind the mini's capacity. So the line
// carries the reading as evidence and names the confirmation step.
func parkedScaleSetDetail(status adminapi.Status, check adminapi.Check) string {
	if status.ParkedScaleSetCheck == nil {
		return "not reported by this daemon"
	}
	if status.ParkedScaleSetsAuditedAt == nil {
		return "not audited"
	}
	if detail := joinReasons(check); detail != "" && detail != "ok" {
		return fmt.Sprintf("evidence: %d parked set(s) hold work (%s); a sibling may be serving them -- "+
			"confirm with `fleet scale-sets audit` on every node before acting", len(check.Reasons), detail)
	}
	return "no parked scale set holds work"
}

// axisOrUnjudged renders a plan that judged nothing as a word rather than as an
// empty gap in the sentence.
func axisOrUnjudged(axis string) string {
	if axis == "" {
		return "unjudged"
	}
	return axis
}

// imageSignalDetail renders the display-only findings, or says there are none.
func imageSignalDetail(status adminapi.Status) string {
	if len(status.ImageSignals) == 0 {
		return "none"
	}
	details := make([]string, 0, len(status.ImageSignals))
	for _, signal := range status.ImageSignals {
		details = append(details, signal.Detail)
	}
	return strings.Join(details, "; ")
}

func runDoctor(ctx context.Context, client apiClient, output string, stdout, stderr io.Writer) int {
	status, err := client.Status(ctx)
	if err != nil {
		return remoteError(stderr, err)
	}
	metrics, err := client.Metrics(ctx)
	if err != nil {
		return remoteError(stderr, err)
	}
	queueSLO := status.Data.EffectiveQueueSLO()
	occupancy := status.Data.EffectiveOccupancy()
	reservation := status.Data.EffectiveReservationCheck()
	progress := status.Data.EffectiveProgress()
	guests := status.Data.EffectiveGuestLiveness()
	runners := status.Data.EffectiveRunnerVersionCheck()
	tools := status.Data.EffectiveImageToolCheck()
	gate := status.Data.EffectiveCacheGateCheck()
	console := status.Data.EffectiveGuestConsoleCheck()
	yield := status.Data.EffectiveSessionYieldCheck()
	member := status.Data.EffectiveMembershipCheck()
	admission := status.Data.EffectiveAdmissionCheck()
	ingest := status.Data.EffectiveIngestCheck()
	parked := status.Data.EffectiveParkedScaleSetCheck()
	drain := status.Data.EffectiveUpdateDrainCheck()
	emptyExits := status.Data.EffectiveEmptyExitCheck()
	oom := status.Data.EffectiveOOMProtectionCheck()
	checks := []doctorCheck{
		{Name: "admin API", OK: status.APIVersion == adminapi.APIVersion, Detail: status.APIVersion},
		{Name: "daemon live", OK: status.Data.Live.OK, Detail: joinReasons(status.Data.Live)},
		{Name: "scheduler ready", OK: status.Data.Ready.OK, Detail: readyDetail(status.Data)},
		// The admission check precedes the queue SLO deliberately: a node refusing
		// every job is the CAUSE of a breached queue, and on 2026-08-25 the mac
		// studio starved the fleet for two and a half hours while doctor reported
		// 10 of 11 OK and named only the symptom (issue #286). It prints the
		// guardrail margin even when it passes, because the studio's free disk slid
		// 72 -> 54 GiB over six hours and nothing made that visible until it
		// arrived.
		{Name: "admission", OK: admission.OK, Detail: admissionDetail(status.Data, admission)},
		// The ingest check precedes the queue SLO for the same reason admission
		// does: a scale set GitHub has stopped offering jobs to produces an EMPTY
		// node queue, so the SLO has nothing to breach and every signal reads
		// healthy from this node's own chair. On 2026-08-26 that state ran for four
		// hours and the only observer who could see it was a human reading GitHub
		// (issue #292).
		{Name: "ingest delivery", OK: ingest.OK, Detail: ingestDetail(status.Data, ingest)},
		// The parked check sits beside ingest delivery because it is the other half
		// of the same blindness: ingest reports a set this node SERVES that GitHub
		// has stopped offering work to, and this reports a set GitHub is holding
		// work for that this node does not serve at all. On 2026-08-04 scale set 7
		// held two assigned jobs for 4.5 hours while every signal on both nodes read
		// healthy, because no signal was about a set nobody polls (issue #164).
		//
		// Unlike ingest, it never fails: a node cannot distinguish a stranding from
		// a sibling's backlog, so this row is evidence for an operator and the
		// verdict belongs to the fleet-wide view (ADR 0054 amendment, 2026-09-21).
		{Name: "parked scale sets", OK: true, Detail: parkedScaleSetDetail(status.Data, parked)},
		{Name: "queue SLO", OK: queueSLO.OK, Detail: joinReasons(queueSLO)},
		{Name: "occupancy", OK: occupancy.OK, Detail: joinReasons(occupancy)},
		// The reservation check names the head, its repository, and the axis
		// holding it. It PASSES for a reservation that lends the vector it cannot
		// use — that is the ordinary, cheap case on both of ADR 0017's and ADR
		// 0038's axes — and fails only for one standing capacity down. Issue #226
		// was invisible in production because none of this was published at all.
		{Name: "reservation", OK: reservation.OK, Detail: reservationDetail(status.Data, reservation)},
		// The progress check names an operation that keeps failing and an instance
		// that keeps being held, with the step, the attempt count, and the elapsed
		// time. On 2026-08-10 `fleet doctor` reported only the queue symptom and
		// PASS occupancy, and the cause could only be read by copying the SQLite
		// file off the host (issue #233).
		{Name: "drain progress", OK: progress.OK, Detail: joinReasons(progress)},
		// The guest-liveness check names an instance whose guest stopped executing
		// while the backend still reported it running, the job that died with it,
		// and the probe timeline. On 2026-08-16 eight runners died exactly this way
		// and the fleet produced no artifact of any kind: the only record was a
		// drain that followed GitHub's failure by minutes (issue #236).
		{Name: "guest liveness", OK: guests.OK, Detail: joinReasons(guests)},
		// The runner-version check names what actions/runner release each base
		// image carries and the floor GitHub's minimum version enforcement judges
		// it against. It prints the versions even when it passes, because until
		// issue #206 the only way to learn them was to SSH into a guest — and a
		// runner too old to register does not fail loudly, it simply stops being
		// given jobs, which on this fleet is indistinguishable from a quiet day.
		{Name: "runner version", OK: runners.OK, Detail: runnerVersionDetail(status.Data, runners)},
		// The image-tools row names every exact tool version a scale set pins
		// that its guest image does not carry. Such a job still succeeds; it
		// downloads the tool first, over the node's uplink, on every run — 315 MB
		// per Maestro shard in issue #414 while every other row read healthy. It
		// prints what each image carries even when it passes (ADR 0079).
		{Name: "image tools", OK: tools.OK, Detail: imageToolsDetail(status.Data, tools)},
		// The cache-gate row says where this node's Tart guests send cache and
		// artifact calls. A roaming node fails it and still works: its guests use
		// GitHub, which spends the uplink and the repository's cache quota.
		{Name: "cache gate", OK: gate.OK, Detail: cacheGateDetail(status.Data, gate)},
		// The guest-console check says whether a Linux guest's kernel can leave
		// evidence when it dies mid-job. Three incidents (#236, #258, #259) ended
		// at *trigger unidentified* because the serial sink was off on every node,
		// so the lapse itself is now a doctor finding rather than an operator's
		// memory. It prints its posture even when it passes.
		{Name: "guest console", OK: console.OK, Detail: guestConsoleDetail(status.Data, console)},
		// Whether the host OOM killer would take a CI job step before a larger
		// non-fleet process. The protection is root-level setup applied by hand
		// on each Linux host, so its absence is said here (#548, ADR 0104).
		{Name: "oom protection", OK: oom.OK, Detail: oomProtectionDetail(status.Data, oom)},
		// A node that withdrew its sessions is not broken and not serving. It was
		// indistinguishable from a healthy idle one for the eleven hours of #292,
		// so it says so here whichever way it reads.
		{Name: "session yield", OK: yield.OK, Detail: sessionYieldDetail(status.Data, yield)},
		// A scale set this node excluded is the same silence as a withdrawn node,
		// one binding wide (ADR 0063), so it is said here whichever way it reads.
		{Name: "membership", OK: member.OK, Detail: membershipDetail(status.Data, member)},
		// A node draining toward its own update is healthy and admitting nothing.
		// Said plainly here, because an empty queue on a healthy host is exactly
		// what a fault looks like (#230).
		{Name: "update drain", OK: drain.OK, Detail: updateDrainDetail(status.Data, drain)},
		// Queued work whose instances keep exiting without a job. The queue SLO names
		// the symptom and this names the loop behind it (ADR 0094).
		{Name: "empty exits", OK: emptyExits.OK, Detail: joinReasons(emptyExits)},
		// Display-only, so it never fails: naming these is all they earn, because a job
		// can write the log one is read from and dispatch elsewhere can cause the other.
		{Name: "image signals", OK: true, Detail: imageSignalDetail(status.Data)},
		// The policy row never fails. It states WHICH configuration this node is
		// running — the digest of the load-bearing subset of it — because the drift
		// of issue #304 was invisible for weeks to every check either node ran, and
		// no single node can know whether its own policy is the right one. Judging
		// that is a comparison, and a comparison needs a peer.
		{Name: "policy", OK: true, Detail: policyDetail(status.Data)},
		{Name: "metrics", OK: metrics != "", Detail: "bounded endpoint responds"},
	}
	if output == "json" {
		_ = writeJSON(stdout, struct {
			APIVersion string        `json:"apiVersion"`
			Checks     []doctorCheck `json:"checks"`
		}{adminapi.APIVersion, checks})
	} else {
		renderDoctor(stdout, checks)
	}
	for _, check := range checks {
		if !check.OK {
			return exitDegraded
		}
	}
	return exitSuccess
}

func runVersion(args []string, stdout, stderr io.Writer, version string) int {
	flags := flag.NewFlagSet("fleet version", flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("output", "table", "output format: table or json")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || (*output != "table" && *output != "json") {
		if *output != "table" && *output != "json" {
			fmt.Fprintln(stderr, "invalid output: use table or json")
		}
		return exitUsage
	}
	if *output == "json" {
		_ = writeJSON(stdout, struct {
			Version    string `json:"version"`
			APIVersion string `json:"apiVersion"`
		}{version, adminapi.APIVersion})
	} else {
		fmt.Fprintln(stdout, version)
	}
	return exitSuccess
}

// runConfig dispatches the configuration surface. `validate` judges a
// file against the rules of this release; `policy` reports what a file — or the
// status document a node published from one — actually decides with, which is a
// different question and the one nothing could answer before ADR 0053.
func runConfig(args []string, stdout, stderr io.Writer, deps dependencies) int {
	if len(args) > 0 && args[0] == "policy" {
		return runConfigPolicy(args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "validate" {
		fmt.Fprintln(stderr, "usage: fleet config validate [--mode observe|shadow|canary|authority] [--output table|json] <path>...")
		fmt.Fprintln(stderr, "       fleet config policy <path>...")
		return exitUsage
	}
	flags := flag.NewFlagSet("fleet config validate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	mode := flags.String("mode", string(reconcile.Observe), "controller mode: observe, shadow, canary, or authority")
	output := flags.String("output", "table", "output format: table or json")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() < 1 || (*output != "table" && *output != "json") {
		return exitUsage
	}
	controllerMode := reconcile.Mode(*mode)
	if !controllerMode.Valid() {
		fmt.Fprintln(stderr, "invalid mode: use observe, shadow, canary, or authority")
		return exitUsage
	}
	paths := flags.Args()
	nodes := make([]config.NodeConfig, 0, len(paths))
	for _, path := range paths {
		cfg, code := validateOneConfig(path, controllerMode, stderr)
		if code != exitSuccess {
			return code
		}
		if len(paths) == 1 {
			if err := deps.validateLocalHost(cfg); err != nil {
				fmt.Fprintf(stderr, "invalid local host: %v\n", err)
				return exitFailure
			}
		}
		nodes = append(nodes, config.NodeConfig{Node: filepath.Base(path), Config: cfg})
	}
	// More than one path is the only place the fleet exists as a single artifact,
	// so it is the only place ADR 0034's cross-node rules can be asserted: label
	// capability parity, and one owner per (scope, scale-set name). One path is
	// checked locally above, because one node cannot disagree with itself.
	if len(nodes) > 1 {
		if err := config.CheckFleet(nodes).Err(); err != nil {
			fmt.Fprintf(stderr, "invalid fleet:\n%v\n", err)
			return exitFailure
		}
	}
	renderConfigValidation(stdout, *output, paths)
	return exitSuccess
}

// validateOneConfig applies to one path exactly the checks `fleet config
// validate` has always applied, in the same order and with the same messages.
func validateOneConfig(path string, controllerMode reconcile.Mode, stderr io.Writer) (config.Config, int) {
	// #nosec G304 -- the operator explicitly selects the configuration file to validate.
	file, err := os.Open(path)
	if err != nil {
		fmt.Fprintf(stderr, "open config: %v\n", err)
		return config.Config{}, exitFailure
	}
	defer file.Close()
	cfg, err := config.Decode(file)
	if err != nil {
		fmt.Fprintf(stderr, "invalid config: %v\n", err)
		return config.Config{}, exitFailure
	}
	if controllerMode != reconcile.Observe {
		if err := cfg.ValidateAuthority(); err != nil {
			fmt.Fprintf(stderr, "invalid config: %v\n", err)
			return config.Config{}, exitFailure
		}
	}
	// Exercise the same binding construction fleetd runs at startup so a config
	// that passes decode/validate can never crash-loop the daemon on runtime
	// invariants (unknown profile, non-positive durable ID, identity collision).
	if err := app.ValidateBindings(cfg); err != nil {
		fmt.Fprintf(stderr, "invalid config: %v\n", err)
		return config.Config{}, exitFailure
	}
	return cfg, exitSuccess
}

// renderConfigValidation keeps the single-path result byte-identical to what it
// has always been, so an agent or script that parses it is untouched, and adds a
// plural shape only when more than one path was given.
func renderConfigValidation(stdout io.Writer, output string, paths []string) {
	if len(paths) == 1 {
		if output == "json" {
			_ = writeJSON(stdout, struct {
				Valid bool   `json:"valid"`
				Path  string `json:"path"`
			}{true, paths[0]})
			return
		}
		fmt.Fprintf(stdout, "configuration is valid: %s\n", paths[0])
		return
	}
	if output == "json" {
		_ = writeJSON(stdout, struct {
			Valid bool     `json:"valid"`
			Paths []string `json:"paths"`
		}{true, paths})
		return
	}
	for _, path := range paths {
		fmt.Fprintf(stdout, "configuration is valid: %s\n", path)
	}
	fmt.Fprintf(stdout, "fleet cross-node rules pass across %d configurations\n", len(paths))
}

func remoteError(stderr io.Writer, err error) int {
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(stderr, "request canceled")
	} else {
		fmt.Fprintf(stderr, "fleet unavailable: %v\n", err)
	}
	return exitUnavailable
}

func writeJSON(output io.Writer, value any) error {
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}

func writeHelp(output io.Writer) {
	fmt.Fprint(output, `fleet — safe operator interface for Tart Runner Fleet

READ-ONLY COMMANDS (observe/shadow safe)
  fleet status [--output table|json] [--require-ready] [--require-healthy]
  fleet queues|instances|operations|observations [--output table|json]
  fleet health|doctor [--output table|json]
  fleet metrics
  fleet traffic [--since 24h] [--output table|json]
    Bytes each repository's workflow moved per profile, from each eligible guest's own
    interface counters read at the end of its job (ADR 0080). Includes LAN
    cache traffic; subtract the cache gate's bytes for the WAN share.
  fleet lost-jobs [--since 336h] [--config path] [--output table|json]
    Jobs that GitHub gave up on because their runner went silent, why, and
    whether the fleet is to blame. Asks GitHub about each failed job (ADR 0113).
  fleet config validate [--mode observe|shadow|canary|authority] <path>...
    More than one path additionally checks the cross-node rules of ADR 0034:
    guest-capability parity behind a shared label, and one owner per scale set.
  fleet config policy <path>...
    Print the load-bearing policy a node runs with, or, with more than one path,
    the keys on which they disagree (exit 5). Each path is a node configuration
    or a status document written by fleet status --output json.
  fleet scale-sets audit --config path [--output table|json] [--strict]
    Read the scale sets GitHub holds for each configured scope and say which of
    them this node serves. A parked set holding assigned jobs or busy runners is
    printed as evidence -- a sibling node may be serving it -- and exits 5 only
    with --strict; an audit that was unavailable or could not produce a
    trustworthy result exits 4, never 0. A set this node SERVES that GitHub has
    stopped delivering for is a verdict, not evidence: it exits 5 on its own and
    names the remedy (issue #336, ADR 0056). Judging those needs the daemon
    beside it, which is what --endpoint reaches; without it they are reported as
    unjudged.
  fleet version | api-version

ONE MACHINE, FROM NOTHING
  fleet setup
    Make this Mac or Linux machine run the jobs of one GitHub organization or repository. It asks
    three things, builds what is missing and starts the service. Safe to run again
    after an interruption; it never changes an existing installation (ADR 0110, 0114).
  fleet uninstall
    Remove everything fleet setup created. Refused while a job is running.

RUNNER IMAGE
  fleet image build [--name NAME] [--runner-version X.Y.Z --runner-sha256 SHA256]
    Build the image that this machine's runners use from pinned downloads: on a Mac
    a macOS VM, on Linux a container image. It gets its name only after the runner
    in it has started. Safe to run again after an interruption; it never changes an
    existing image (ADR 0109, 0114).

GUARDED BOOTSTRAP
  fleet scale-sets provision --config path
  fleet scale-sets provision --config path --apply --write \
    --confirm provision-scale-sets --reason "operator reason"

GUARDED SCALE-SET RECREATION
  fleet scale-sets recreate NAME --config path [--scope name] \
    --confirm recreate-scale-set --reason "operator reason"
  Deletes the named scale set on GitHub and provisions a replacement with the
  same name and labels, then writes the new id into the configuration. It is
  the remedy for a set GitHub holds stale counters for (ADR 0056) and it does
  not restart the daemon: restart it yourself so the node binds the new id.

GUARDED SCALE-SET RETIREMENT
  fleet scale-sets retire NAME --config path --scope name \
    --from https://github.com/OLD/SCOPE \
    --confirm retire-scale-set --reason "operator reason"
  Deletes the set NAME still registered at a scope's FORMER configUrl, after
  the scope moved (for example from a repository to an organization). Refused
  unless --from differs from the scope's current configUrl, the replacement is
  provisioned there with the configured id, and GitHub reports the old set with
  no assigned or running job and no busy or registered runner. It does not
  change the configuration or restart anything (ADR 0090).

GUARDED DEAD-LETTER DISCHARGE
  fleet operations discharge --operation op-ID --instance trf-ID \
    --confirm discharge-dead-letter --reason "operator reason"
  fleet operations discharge --operation op-ID --instance trf-ID --reap-instance \
    --confirm discharge-dead-letter --reason "operator reason"
  --reap-instance also retires the instance row and deletes its stopped VM. It
  is refused while the VM is running. See docs/OPERATIONS.md.

GUARDED RELEASE UPDATES
  fleet update adopt --release-dir /absolute/release --mode authority \
    --confirm adopt-current-generation
  fleet update apply-latest --mode authority \
    --confirm automatic-release-update

CONNECTION
  fleet [--endpoint unix:///path/to/fleetd.sock] <remote-command>
  fleet <remote-command> [--endpoint unix:///path/to/fleetd.sock]
  --timeout 5s may appear in either position; the default endpoint uses the
  private tart-runner-fleet state directory.

EXIT CODES
  0 success  1 failure  2 usage  3 not-found  4 unavailable  5 degraded  6 unsafe

Mutations are refused unless the daemon runs in authority mode.
`)
}
