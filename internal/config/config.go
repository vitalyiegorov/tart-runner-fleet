package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/membership"
)

type Resources struct {
	CPU       int `json:"cpu"`
	MemoryMiB int `json:"memoryMb"`
}

type Profile struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Aliases are additional runner labels that resolve to this same profile and
	// therefore to the same scale set. They exist so a resource-explicit
	// canonical label can be adopted without rewriting every consumer workflow:
	// the retired role or tier name is listed here and keeps routing (ADR 0032).
	Aliases   []string  `json:"aliases,omitempty"`
	Resources Resources `json:"-"`
	CPU       int       `json:"cpu"`
	MemoryMiB int       `json:"memoryMb"`
	// DiskGiB is a minimum virtual-disk capacity. Zero preserves the base VM
	// for backward-compatible observe-mode decoding; authority requires an
	// explicit Linux floor so ephemeral runners cannot inherit a tiny image.
	DiskGiB   int `json:"diskGb,omitempty"`
	MaxActive int `json:"maxActive,omitempty"`
	// OccupancyBudgetSeconds is the wall-clock ceiling on how long one instance
	// of this profile may hold its resource vector before the fleet reclaims it
	// (ADR 0036). It has three distinguishable states on purpose:
	//
	//	nil  -- unstated; the platform default in internal/app applies
	//	0    -- stated as unbounded; this profile is never reaped for age
	//	n>0  -- this many seconds
	//
	// Unstated must stay omitempty and must not be materialized on encode, so a
	// configuration written by a newer release is still decodable by an older
	// strict one, exactly as githubSessionFailureWindowSeconds is.
	OccupancyBudgetSeconds *int `json:"occupancyBudgetSeconds,omitempty"`
}

func (p Profile) normalized() Profile {
	if p.Resources.CPU == 0 {
		p.Resources = Resources{CPU: p.CPU, MemoryMiB: p.MemoryMiB}
	}
	return p
}

// MinOccupancyBudget and MaxOccupancyBudget bound a stated ceiling. The floor
// keeps a typo from turning the fleet into a job killer: no profile in this
// fleet runs work that finishes inside five minutes reliably enough to be
// reaped at it. The ceiling is GitHub's own maximum job duration — past six
// hours the platform has already ended the job, so a longer budget can never
// fire and is a configuration mistake rather than a policy.
const (
	MinOccupancyBudget = 5 * time.Minute
	MaxOccupancyBudget = 6 * time.Hour
)

var errOccupancyBudgetRange = errors.New("occupancy budget must be 0 (unbounded) or between 300 and 21600 seconds")

// occupancyBudgetInRange accepts an unstated ceiling and an explicitly
// unbounded one; anything else must be a duration that could plausibly fire.
func (p Profile) occupancyBudgetInRange() bool {
	if p.OccupancyBudgetSeconds == nil || *p.OccupancyBudgetSeconds == 0 {
		return true
	}
	budget := time.Duration(*p.OccupancyBudgetSeconds) * time.Second
	return budget >= MinOccupancyBudget && budget <= MaxOccupancyBudget
}

// OccupancyBudget resolves the profile's ceiling against the default for the
// platform it runs on. A stated value always wins, including a stated zero,
// which is how an operator says "this profile is never reaped for age".
func (p Profile) OccupancyBudget(platform domain.Platform) time.Duration {
	if p.OccupancyBudgetSeconds != nil {
		return time.Duration(*p.OccupancyBudgetSeconds) * time.Second
	}
	return DefaultOccupancyBudget(platform)
}

// DefaultOccupancyBudget is the ceiling for a profile whose configuration does
// not state one. The two numbers are sized to the work each platform actually
// does on this fleet rather than to a round number:
//
//   - macOS runs the builders. An App Store archive plus upload legitimately
//     takes forty-plus minutes, and a maestro device suite is comparable, so the
//     ceiling is three times the longest healthy run we have measured.
//   - Linux runs the fleet's own CI and short jobs. An hour is already far
//     outside anything that has finished normally there.
//
// Both are well inside GitHub's six-hour job maximum, so the fleet reclaims the
// vector before the platform gives up, and both are far enough above real work
// that the budget is a backstop rather than a scheduling deadline (ADR 0036).
func DefaultOccupancyBudget(platform domain.Platform) time.Duration {
	if platform == domain.PlatformMacOS {
		return 2 * time.Hour
	}
	return time.Hour
}

type Target struct {
	Type                string                 `json:"type"`
	Slug                string                 `json:"slug"`
	MaxActive           int                    `json:"maxActive"`
	SchedulingClass     domain.SchedulingClass `json:"schedulingClass,omitempty"`
	DefaultLinuxProfile string                 `json:"defaultLinuxProfile,omitempty"`
	RunnerLabels        []string               `json:"runnerLabels,omitempty"`
}

func (t Target) normalized() Target {
	if t.SchedulingClass == "" {
		t.SchedulingClass = domain.SchedulingStandard
	}
	return t
}

type Linux struct {
	BaseVM       string
	VMPrefix     string
	MaxInstances int
	Capacity     Resources
	Profiles     []Profile
	// NestedVirtualization boots Linux guests with --nested so they can host
	// hardware-accelerated VMs of their own (KVM for Android emulators).
	// Apple's Virtualization framework only offers this to Linux guests.
	NestedVirtualization bool
	// SerialLogDirectory is where each Linux guest's serial console is written on
	// the host, one file per instance. Empty is off, which is every node today and
	// is byte-for-byte the argument vector the adapter has always passed.
	//
	// It exists for issue #236: a guest kernel panicked and the panic reached
	// nobody. Turning it on is only half the fix — the base image must also name
	// the console the VM actually exposes, which is a rebuild — and the flag is
	// unverified against this fleet's tart build, so a node enables it after
	// checking `tart run --help` (ADR 0040).
	SerialLogDirectory string
	// BaseImageCapabilities declares what BaseVM provides beyond the guest
	// contract this codebase already checks. ADR 0034 §4 says the canonical label
	// cannot lie about CPU, memory, OS, and architecture because all four are
	// derived; everything else in an image is invisible here, which is how two
	// nodes came to advertise `linux-xl` while only one carried a prewarmed
	// Redroid container (issue #202). It cannot be inferred — the daemon never
	// opens the image and the consumer that needs the capability lives in another
	// repository — so it is declared, exactly like the shared-label fact beside
	// it. Absent is a byte-for-byte no-op.
	BaseImageCapabilities []string
	// BaseImageRunnerVersion is the `actions/runner` version BaseVM carries. It
	// is declared for the same reason the capabilities beside it are: the daemon
	// never opens the image, and the image build scripts seal whatever release
	// was newest at build time and then never touch it again. See ADR 0041.
	BaseImageRunnerVersion string
	// BaseImageTools declares the exact tool versions BaseVM carries in the
	// layout the consumers' setup actions read (setup-node reads
	// RUNNER_TOOL_CACHE, not PATH), as `tool@version`. It is declared for the
	// same reason the runner version beside it is, and it is judged against the
	// RequiresTools of the scale sets this image boots: a pin the image does not
	// carry is a download every job repeats over the node's uplink (ADR 0079).
	BaseImageTools []string
}

// ExecutorBackend names the execution technology of this node. It is empty on
// every node whose backend its operating system already decides -- macOS is
// Tart, and a Linux node that names none is ADR 0034's observe-only node with
// nothing to provision onto -- and it is `podman` on the x86 Linux node of
// issue #139.
type ExecutorBackend string

const (
	ExecutorNone   ExecutorBackend = ""
	ExecutorPodman ExecutorBackend = "podman"
)

// Executor is the container backend of a Linux node. It is absent from every
// other node's file, and an absent block is a node that can observe and nothing
// else -- which is exactly the state issue #138 left node B in.
//
// It is deliberately not part of the Linux block. `linux.baseVm` is a Tart base
// VM name and `linux.vmPrefix` is a Tart naming convention; neither means
// anything to a container runtime, and folding an OCI reference in beside them
// would make one key mean two things depending on the machine reading it.
type Executor struct {
	Backend ExecutorBackend
	// Image is the OCI reference every runner container is created from. On a
	// container node it takes the place of `linux.baseVm`, which stays in the
	// file because the schema requires it and means nothing there.
	Image string
	// Binary is the podman executable. Empty resolves `podman` through PATH,
	// which is what a distribution package installs.
	Binary string
	// KVMProfiles are the profile IDs whose containers are granted
	// `--device /dev/kvm`. ADR 0034 gives the device to the Android emulator
	// profile and to no other, so this is a list an operator writes down rather
	// than a fleet-wide switch.
	KVMProfiles []string
	// GPUProfiles are the profile IDs whose containers are granted the host's
	// graphics device (ADR 0116), for browser tests that draw with it.
	GPUProfiles []string
	// EmulatorSlotsDir is a dedicated local directory of shared slot-* locks.
	// Only KVM profiles receive its writable bind mount. Empty disables it.
	EmulatorSlotsDir string
	// HoldCommand keeps a created container alive and idle so the JIT bootstrap
	// can be executed inside it. Empty means the adapter's default.
	HoldCommand []string
	// YieldMemory accepts the kernel's own order when the whole machine runs out of
	// memory: it may end a job before another program. Without it the node is to protect
	// its jobs (ADR 0104), which takes root.
	YieldMemory bool
}

type MacOSAdmissionPolicy string

const (
	MacOSAdmissionShared    MacOSAdmissionPolicy = "shared"
	MacOSAdmissionExclusive MacOSAdmissionPolicy = "macos-exclusive"
)

type MacOS struct {
	Enabled         bool
	AdmissionPolicy MacOSAdmissionPolicy
	// MixedPlatformAdmission lets Linux runners fill the residual host envelope
	// beside a live macOS cohort (and a compatible macOS profile fill it beside
	// live Linux) instead of the platform-exclusive one-platform-per-tick model.
	// Default false preserves today's admission behavior byte-for-byte.
	MixedPlatformAdmission bool
	// MixedProfileCohorts lets two macOS profiles run side by side when their
	// exact vectors fit, completing for profiles what mixedPlatformAdmission did
	// for platforms. Default false preserves single-cohort drain-and-switch.
	MixedProfileCohorts  bool
	BaseVM               string
	VMPrefix             string
	Builder              Profile
	Compact              Profile
	RootDiskOptions      string
	SharedDirectoryPath  string
	NestedVirtualization bool
	// BaseImageCapabilities declares what the macOS BaseVM provides. A node has
	// two base images, and each answers only for the scale sets whose profile it
	// boots: `xcode` is a fact about the macOS image and says nothing about the
	// Linux one. See Linux.BaseImageCapabilities for why it is declared rather
	// than inferred.
	BaseImageCapabilities []string
	// BaseImageRunnerVersion is the `actions/runner` version the macOS BaseVM
	// carries. A node's two images are built by two different procedures and have
	// already drifted a whole release apart, so each declares its own.
	BaseImageRunnerVersion string
	// BaseImageTools is Linux.BaseImageTools for the macOS BaseVM.
	BaseImageTools []string
}

type Timeouts struct {
	GitHub time.Duration
	Tart   time.Duration
	Boot   time.Duration
	// Assigned bounds how long an instance may sit in the Assigned state with
	// no job ever starting before it becomes eligible for evidence-gated
	// recovery. Legitimate assignment-to-job-start is seconds; the default is
	// deliberately generous so only genuine zombies are reclaimed.
	Assigned time.Duration
}

type Guards struct {
	MinFreeDiskGiB int
	// MinFreeInodePercent is the share of the guest-storage filesystem's inodes
	// that must stay free for admission. Free bytes alone admitted a node with
	// no inode left on 2026-10-25 (issue #423, ADR 0083). A filesystem with no
	// fixed inode limit, such as btrfs, has no floor to fall below.
	MinFreeInodePercent   float64
	MinAvailableMemoryMiB int
	MaxSwapUsedMiB        int
	// MinFreeSwapMiB is the swap that must stay free while the host's tasks are
	// waiting on memory. A host whose swap is exhausted cannot page out, so the
	// swap-out rate MaxSwapUsedMiB decides on reads zero exactly when the last
	// cushion is gone; on 2026-11-30 the global OOM killer took processes in
	// seven admitted CI containers on such a host (issue #546). Zero turns the
	// reserve off.
	MinFreeSwapMiB int
	// SwapOutPagesPerSecond is the swap-out rate at or above which a host over
	// MaxSwapUsedMiB is paging out. Any page at all closed the gate on a node
	// with 23 GB available on 2026-10-28 (issue #451, ADR 0089).
	SwapOutPagesPerSecond float64
	// SwapOutHardPagesPerSecond is the swap-out rate at or above which a host
	// over MaxSwapUsedMiB is under pressure whatever its memory stall reads.
	// Omarchy paged out 9563 pages/s at a 1.67% stall on 2026-11-19 (issue
	// #480, ADR 0102). It is never below SwapOutPagesPerSecond.
	SwapOutHardPagesPerSecond float64
	// MemoryStallPercent is the memory stall (PSI `some avg10`) at or above
	// which a host over MaxSwapUsedMiB and paging out below the hard rate is
	// under pressure. Swap full of cold pages closed an idle node at 0.54% on
	// 2026-11-19 (issue #480, ADR 0102). A host that reports no stall ignores
	// it.
	MemoryStallPercent float64
	MaxLoadAverage     float64
	MinCPUIdlePercent  float64
	// PressureMemoryAccounting selects the kernel memory-pressure availability
	// signal in the macOS host probe instead of the legacy vm_stat page formula.
	// Default false preserves legacy behavior byte-for-byte; it is enabled
	// per-host in fleet.json.
	PressureMemoryAccounting bool
	// ElasticHostEnvelope sizes the fleet against the observed physical host and
	// its measured idle CPU instead of a static configured envelope, so the fleet
	// runs as a second pilot on a machine with its own interactive tenant: it
	// expands into idle capacity and yields as the host gets busy. MaxLinuxCPU and
	// MaxLinuxMemoryMiB become Linux-only caps rather than the shared
	// cross-platform envelope. Default false preserves ADR 0012 behavior
	// byte-for-byte; it is enabled per-host in fleet.json.
	ElasticHostEnvelope bool
}

const (
	defaultMinAvailableMemoryMiB = 1024
	defaultMinFreeInodePercent   = 5
	defaultMaxSwapUsedMiB        = 2048
	// defaultMinFreeSwapMiB matches defaultMinAvailableMemoryMiB: the same
	// gibibyte of cushion, kept in swap rather than in memory.
	defaultMinFreeSwapMiB    = 1024
	defaultMaxLoadAverage    = 9
	defaultMinCPUIdlePercent = 5
)

// SessionRecovery bounds how long one GitHub Actions Scale Set broker session
// may keep failing ingestion before the controller discards it and creates a
// replacement, even when the failure cannot be proven terminal. A session
// GitHub refuses to release would otherwise pin an entire scope's ingestion to
// a dead handle until an operator restarts the daemon.
type SessionRecovery struct {
	// MaxConsecutiveFailures is the number of consecutive ingest failures for
	// one binding that forces a session recreate.
	MaxConsecutiveFailures int
	// FailureWindow is the elapsed time since the first failure of the current
	// run that forces a session recreate, whichever bound is reached first.
	FailureWindow time.Duration
}

// SessionYield bounds when a node that cannot admit stops holding the scale-set
// sessions GitHub binds jobs to.
//
// GitHub binds a queued job to one scale set, and ADR 0034 gives that set one
// session, so a blocked node is not idle — it is holding work its sibling is
// not allowed to take. Withdrawing the session is the node-local half of the
// placement ADR 0036 will own: it cannot move a job already bound, only stop
// being chosen for the next one, which is why the blocked bound is minutes.
// UpdateDrain bounds how a node reaches the quiescence its own update needs.
//
// ADR 0011 refuses to swap a generation out from under running work. That gate
// can only be passed by being idle, and a node doing its job never is, so the
// busiest nodes ran the oldest code — one refused 1011 consecutive times while
// 26 releases behind (issues #230, #282). Draining stops the arrival of new
// instances so the live ones can finish; nothing running is ever interrupted.
type UpdateDrain struct {
	// Enabled is whether this node may refuse admission to reach an update.
	Enabled bool
	// PendingFor is how long a newer generation must sit unapplied on disk
	// before the node starts draining toward it.
	PendingFor time.Duration
	// MaxWait bounds the drain, so a guest that will not end cannot hold the
	// node at zero admission indefinitely.
	MaxWait time.Duration
	// Cooldown is how long the node serves normally after abandoning a drain,
	// so an unreachable quiescence cannot become permanent half capacity.
	Cooldown time.Duration
}

type SessionYield struct {
	// Enabled is whether this node may withdraw at all. A node that is the only
	// one advertising its labels loses nothing by withdrawing — the jobs it
	// cannot run wait either way — but an operator may still want it off.
	Enabled bool
	// BlockedFor is how long admission must be continuously refused, with no
	// live instance and no operation retrying, before withdrawing.
	BlockedFor time.Duration
	// HealthyFor is how long admission must be continuously allowed before
	// rejoining. Both bounds are hysteresis: a node on the edge of its disk
	// reserve must not flap sessions.
	HealthyFor time.Duration
}

const (
	defaultSessionMaxIngestFailures = 5
	defaultSessionFailureWindow     = 5 * time.Minute
	maxSessionMaxIngestFailures     = 100
	minSessionFailureWindow         = 30 * time.Second
	maxSessionFailureWindow         = time.Hour
	defaultSessionYieldBlockedFor   = 10 * time.Minute
	defaultSessionYieldHealthyFor   = 2 * time.Minute
	minSessionYieldBound            = 30 * time.Second
	maxSessionYieldBound            = time.Hour
	defaultUpdateDrainPendingFor    = 30 * time.Minute
	defaultUpdateDrainMaxWait       = 2 * time.Hour
	defaultUpdateDrainCooldown      = time.Hour
	minUpdateDrainBound             = time.Minute
	maxUpdateDrainBound             = 24 * time.Hour
	// maxParkedScaleSetAuditMinutes is a day. A cadence beyond that is indistinguishable
	// from off and would leave a stranding unreported for longer than any job lives.
	maxParkedScaleSetAuditMinutes = 1440
	// alwaysDeclarableSlots is the slot count every node may declare whatever its
	// vectors: the old fixed ceiling, under which every production file was
	// written, so no running configuration becomes invalid (ADR 0077).
	alwaysDeclarableSlots = 4
	// maxSlots bounds what one controller drives concurrently -- lifecycle
	// workers, guest boots, runner registrations -- however large the host.
	maxSlots = 16
)

// GuestLiveness bounds how long a `running` instance may go on holding its
// vector after its guest has stopped answering at all.
//
// It exists for issue #236: a `--privileged` container panicked its guest's
// kernel through `/proc/sysrq-trigger`, the panicked kernel hung forever, and
// the fleet held 6 CPU / 12288 MiB per instance until GitHub's own grace timer
// failed the job sixteen to eighteen minutes later — eight times, with no daemon
// log line for any of them. `tart list` reported the VM `running` throughout;
// `tart exec` was refused within seconds.
//
// The two bounds are what separate a dead guest from a slow one, and they are
// operator-visible because that judgement is the whole risk of the mechanism.
type GuestLiveness struct {
	// ConsecutiveRefusals is how many probes in an unbroken run must be refused
	// outright before the guest is called dead. Only a refused transport counts;
	// a probe that answered, and one that ran out of its own deadline against a
	// saturated guest, both clear the run.
	ConsecutiveRefusals int
	// Window is how long that unbroken run must have lasted, so a control loop
	// that ticks quickly can never convert seconds of silence into a verdict.
	Window time.Duration
	// ProbeTimeout bounds one probe. It is deliberately short: the probe is a
	// trivial command, and a long deadline would spend the tick waiting on a guest
	// that has nothing to say. Exceeding it is an inconclusive observation, never
	// a refusal.
	ProbeTimeout time.Duration
}

const (
	// Five refusals over ninety seconds against a twenty-second poll interval is
	// roughly a hundred seconds to a verdict, against the sixteen to eighteen
	// minutes GitHub took. It is far longer than any guest-agent restart and far
	// shorter than the shortest job this fleet has ever run.
	defaultGuestLivenessRefusals    = 5
	defaultGuestLivenessWindow      = 90 * time.Second
	defaultGuestLivenessProbe       = 5 * time.Second
	minGuestLivenessRefusals        = 3
	maxGuestLivenessRefusals        = 100
	minGuestLivenessWindow          = 30 * time.Second
	maxGuestLivenessWindow          = time.Hour
	minGuestLivenessProbeTimeout    = time.Second
	maxGuestLivenessProbeTimeout    = time.Minute
	guestLivenessDisabledRefusals   = -1
	guestLivenessDisabledWindowSecs = -1
)

// Enabled reports whether this node probes its guests at all. An operator
// disables the mechanism by stating `guestLivenessRefusals: -1`, which is a
// statement rather than an omission: an absent setting is the default bound,
// exactly as an absent occupancy budget is the platform default (ADR 0036).
func (g GuestLiveness) Enabled() bool {
	return g.ConsecutiveRefusals > 0 && g.Window > 0 && g.ProbeTimeout > 0
}

// validate refuses a bound that would make the mechanism either trigger-happy or
// useless. The floors are what stop a typo turning the fleet into a job killer:
// fewer than three refusals is one guest-agent restart away from a false
// positive, and a window under thirty seconds is shorter than a single tick on
// some nodes. The ceilings are what stop a bound that can never fire being
// mistaken for one that protects anything.
func (g GuestLiveness) validate() error {
	if !g.Enabled() {
		if g.ConsecutiveRefusals != 0 || g.Window != 0 || g.ProbeTimeout != 0 {
			return errors.New("guest liveness must state a refusal count, a window, and a probe timeout, or none of the three")
		}
		return nil
	}
	if g.ConsecutiveRefusals < minGuestLivenessRefusals || g.ConsecutiveRefusals > maxGuestLivenessRefusals {
		return errors.New("guest liveness refusals must be between 3 and 100")
	}
	if g.Window < minGuestLivenessWindow || g.Window > maxGuestLivenessWindow {
		return errors.New("guest liveness window must be between 30 and 3600 seconds")
	}
	if g.ProbeTimeout < minGuestLivenessProbeTimeout || g.ProbeTimeout > maxGuestLivenessProbeTimeout {
		return errors.New("guest liveness probe timeout must be between 1 and 60 seconds")
	}
	return nil
}

const (
	ScopeRepository   = "repository"
	ScopeOrganization = "organization"
)

type GitHubApp struct {
	ClientID        string `json:"clientId"`
	KeychainService string `json:"keychainService"`
	KeychainAccount string `json:"keychainAccount"`
	PrivateKeyFile  string `json:"privateKeyFile,omitempty"`
}

type GitHubInstallation struct {
	Name           string `json:"name"`
	InstallationID int64  `json:"installationId"`
}

// GitHubScope is one GitHub Actions registration boundary. A scale set cannot
// cross this boundary or the GitHub App installation that owns it. Its
// ScaleSets list is also the scope's opt-in: a scope exposes exactly the
// profile variants it lists, so adding a variant to the fleet costs one scale
// set in the scopes that want it rather than one in every scope (ADR 0032).
type GitHubScope struct {
	Name         string     `json:"name"`
	Kind         string     `json:"kind"`
	ConfigURL    string     `json:"configUrl"`
	Installation string     `json:"installation"`
	RunnerGroup  string     `json:"runnerGroup,omitempty"`
	Targets      []string   `json:"targets"`
	ScaleSets    []ScaleSet `json:"scaleSets"`
}

type GitHub struct {
	OrphanRequeue OrphanRequeue `json:"orphanRequeue,omitzero"`
	// Legacy single-scope fields remain decodable for observe-mode and rolling
	// migration. Authority mode rejects mixing them with the scoped model.
	ConfigURL       string     `json:"configUrl"`
	Owner           string     `json:"owner"`
	ClientID        string     `json:"clientId"`
	InstallationID  int64      `json:"installationId"`
	KeychainService string     `json:"keychainService"`
	KeychainAccount string     `json:"keychainAccount"`
	ScaleSets       []ScaleSet `json:"scaleSets"`

	SessionOwner string `json:"sessionOwner"`
	// CanonicalJobInventory enables the bounded REST job inventory and replaces
	// scale-set lookahead with truthful advertised capacity. It is deliberately
	// opt-in so a release can land before GitHub App permissions and the live
	// configuration are migrated together through shadow and canary gates.
	CanonicalJobInventory bool `json:"canonicalJobInventory,omitempty"`
	// ParkedScaleSetAuditMinutes is how often the authority re-reads the scale
	// sets GitHub holds for each configured scope and reports the ones this node
	// does not serve (issue #164, ADR 0054). Absent is the default cadence and an
	// explicit 0 disables the audit, which is why it is a pointer: the two cases
	// must not collide, exactly as they must not for an occupancy budget.
	//
	// The cadence is deliberately slow. A parked set holding work is a state that
	// persists for hours, and the audit costs one admin-API listing per scope
	// plus one read per parked set, so paying that on the poll interval would buy
	// nothing and spend the rate limit the sessions need.
	ParkedScaleSetAuditMinutes *int                 `json:"parkedScaleSetAuditMinutes,omitempty"`
	App                        GitHubApp            `json:"app"`
	Installations              []GitHubInstallation `json:"installations"`
	Scopes                     []GitHubScope        `json:"scopes"`
}

type ScaleSet struct {
	Profile     string   `json:"profile"`
	Name        string   `json:"name,omitempty"`
	ID          int      `json:"id"`
	MaxCapacity int      `json:"maxCapacity"`
	Labels      []string `json:"labels,omitempty"`
	// SharedLabels declares that another node owns a scale set advertising these
	// same labels in this same scope. ADR 0034 as amended permits that topology
	// because GitHub places the work itself, but the REST inventory lane cannot
	// see the peer: it attributes repository-wide queued jobs by label match, so
	// without this declaration both nodes would derive demand for one job
	// (issue #153). It cannot be inferred — a node is not aware of another node
	// by construction — so it is declared, exactly like the inventory flag it
	// requires.
	SharedLabels bool `json:"sharedLabels,omitempty"`
	// RequiresCapabilities declares what the labels below need from the guest
	// image, beyond the resource vector the canonical label already states. It is
	// the requiring half of Linux.BaseImageCapabilities and, like SharedLabels, it
	// records a fact no artifact of this fleet can derive: the requirement lives
	// in a consumer's workflow in another repository. Absent is a byte-for-byte
	// no-op.
	RequiresCapabilities []string `json:"requiresCapabilities,omitempty"`
	// RequiresTools declares the exact tool versions the consumers behind these
	// labels pin, as `tool@version`. Unlike a capability it is not a gate: a
	// guest that lacks one still runs the job after downloading the tool, so a
	// gap is a `fleet doctor` finding rather than a refusal (ADR 0079). Absent
	// is a byte-for-byte no-op.
	RequiresTools []string `json:"requiresTools,omitempty"`
}

type Config struct {
	PollInterval   time.Duration
	ReservationAge time.Duration
	// HostBudget is an explicit ceiling on the TOTAL admission envelope of this
	// node -- every platform charged against it together -- for a machine the
	// fleet shares with work it does not own. It is a static bound at idle, which
	// is precisely what the host pressure guardrails cannot express: those read
	// whole-host signals and narrow admission as a co-tenant gets busy, so they
	// protect the co-tenant dynamically but leave the fleet free to take the
	// entire machine whenever the co-tenant happens to be quiet.
	//
	// The zero value means unset and imposes no bound, which is today's behavior
	// byte-for-byte: the envelope stays the physical machine (or the configured
	// constant under the static model). Rollback is removing the setting.
	HostBudget Resources
	// RunnerVersionFloor overrides the `actions/runner` version this node's base
	// images are judged against. Empty means DefaultRunnerVersionFloor, which is
	// what GitHub's minimum version enforcement announcement states. It is an
	// override rather than a constant alone because GitHub also requires each new
	// release be installed within 30 days of publication, so the number an
	// operator must act on moves at least monthly and must be raisable without
	// cutting a fleet release. See ADR 0041.
	RunnerVersionFloor string
	// GuestArch is the architecture of every guest this node boots, and so the
	// architecture component of every canonical label it derives (ADR 0032 §1,
	// ADR 0034 §4). Empty means arm64, which is what every Apple-silicon node the
	// fleet has ever run boots, so an absent declaration derives exactly the
	// labels those nodes already advertise. An x86_64 node declares `amd64` and
	// derives `trf-linux-amd64-*` (issue #269).
	//
	// It is declared rather than probed for the same reason the base image's
	// capabilities beside it are: `fleet config validate` decodes a file and
	// never touches a host, and a node's configuration is written, rendered, and
	// checked on machines other than the one that will run it.
	// CacheGate is the LAN cache gate this node's guests use, and the optional npm
	// registry it gives them (ADR 0078, 0093). Empty on a node that checks none.
	CacheGate       CacheGate
	GuestArch       string
	Linux           Linux
	Executor        Executor
	MacOS           MacOS
	GitHub          GitHub
	Timeouts        Timeouts
	Guards          Guards
	SessionRecovery SessionRecovery
	SessionYield    SessionYield
	// Membership is how this node declares its place in the fleet (ADR 0063):
	// absent runs no membership watchdog, which is the node this code was
	// before; stationary and roaming run it with the ladder their mode derives.
	Membership  membership.Mode
	UpdateDrain UpdateDrain
	// GuestLiveness bounds how long an instance whose guest has stopped answering
	// may go on holding its vector (ADR 0040). An absent block is the shipped
	// default bound, not an absent one.
	GuestLiveness GuestLiveness
	Targets       []Target
	// Priority declares which demand outranks which and how fast a waiting
	// demand escalates (issue #224). An absent block is the fleet this code
	// always was: one default tier and aged FIFO.
	Priority Priority
	// StateDir is the directory this configuration was loaded from, which is the
	// node's own state directory. It is populated at load time by the daemon and
	// is NEVER serialised: it describes where a file was found, not anything an
	// operator writes down, so `Encode` has no counterpart for it and a decoded
	// configuration always carries the empty string.
	//
	// It exists so a backend that must materialise something on disk has a place
	// the node already owns. The first of those is the narrowed `/proc` view a
	// container is shown (issue #291).
	StateDir string
}

type wireExecutor struct {
	Backend          ExecutorBackend `json:"backend"`
	Image            string          `json:"image,omitempty"`
	Binary           string          `json:"binary,omitempty"`
	KVMProfiles      []string        `json:"kvmProfiles,omitempty"`
	GPUProfiles      []string        `json:"gpuProfiles,omitempty"`
	EmulatorSlotsDir string          `json:"emulatorSlotsDir,omitempty"`
	HoldCommand      []string        `json:"holdCommand,omitempty"`
	YieldMemory      bool            `json:"yieldMemory,omitempty"`
}

type wireConfig struct {
	BaseVM string `json:"baseVm"`
	// BaseImageCapabilities is omitted when empty so a node that declares none
	// encodes no key at all, which is what keeps this feature a byte-for-byte
	// no-op for a release older than it decoding with DisallowUnknownFields.
	BaseImageCapabilities []string `json:"baseImageCapabilities,omitempty"`
	// BaseImageRunnerVersion and RunnerVersionFloor are omitted when empty for
	// the same reason, so a node that declares neither encodes exactly the file
	// it encoded before issue #206.
	BaseImageRunnerVersion string `json:"baseImageRunnerVersion,omitempty"`
	RunnerVersionFloor     string `json:"runnerVersionFloor,omitempty"`
	// BaseImageTools is omitted when empty for the same reason (ADR 0079).
	BaseImageTools []string `json:"baseImageTools,omitempty"`
	// GuestArch is omitted when empty for the same reason: an Apple-silicon node
	// declares nothing and encodes the file it encoded before issue #269.
	GuestArch string `json:"guestArch,omitempty"`
	// CacheGate is omitted when empty so a node with no gate encodes the file it
	// encoded before (ADR 0078).
	CacheGate             *CacheGate `json:"cacheGate,omitempty"`
	VMPrefix              string     `json:"vmPrefix"`
	PollSeconds           int        `json:"pollSeconds"`
	MaxLinuxWhenMacOSIdle int        `json:"maxLinuxWhenMacosIdle"`
	MaxLinuxCPU           int        `json:"maxLinuxCpu"`
	MaxLinuxMemoryMiB     int        `json:"maxLinuxMemoryMb"`
	// HostBudget is a pointer so an unset budget is absent from the encoded file
	// rather than present as a zero object: a release older than this setting
	// decodes with DisallowUnknownFields and would refuse the key outright.
	HostBudget              *Resources `json:"hostBudget,omitempty"`
	LinuxReservationAgeSecs int        `json:"linuxReservationAgeSeconds"`
	LinuxProfiles           []Profile  `json:"linuxProfiles"`
	// Executor is a pointer so a node with no container backend encodes no key
	// at all: a release older than issue #139 decodes with DisallowUnknownFields
	// and would refuse the block outright.
	Executor                  *wireExecutor `json:"executor,omitempty"`
	LinuxNestedVirtualization bool          `json:"linuxNestedVirtualization,omitempty"`
	LinuxSerialLogDirectory   string        `json:"linuxSerialLogDirectory,omitempty"`
	MinFreeDiskGiB            int           `json:"minFreeDiskGb"`
	// MinFreeInodePercent is omitted while it holds the shipped default, so a
	// rewritten file stays decodable by a release older than issue #423.
	MinFreeInodePercent   float64 `json:"minFreeInodePercent,omitempty"`
	MinAvailableMemoryMiB int     `json:"minAvailableMemoryMb,omitempty"`
	MaxSwapUsedMiB        int     `json:"maxSwapUsedMb,omitempty"`
	// MinFreeSwapMiB is omitted while it holds the shipped default, so a
	// rewritten file stays decodable by a release older than issue #546. It is a
	// pointer because a stated 0 turns the reserve off.
	MinFreeSwapMiB *int `json:"minFreeSwapMb,omitempty"`
	// SwapOutPagesPerSecond is omitted while it holds the shipped default, so a
	// rewritten file stays decodable by a release older than issue #451.
	SwapOutPagesPerSecond *float64 `json:"swapOutPagesPerSecond,omitempty"`
	// SwapOutHardPagesPerSecond and MemoryStallPercent are omitted while they
	// hold the shipped defaults, so a rewritten file stays decodable by a
	// release older than issue #480.
	SwapOutHardPagesPerSecond *float64 `json:"swapOutHardPagesPerSecond,omitempty"`
	MemoryStallPercent        *float64 `json:"memoryStallPercent,omitempty"`
	MaxLoadAverage            float64  `json:"maxLoadAverage,omitempty"`
	MinCPUIdlePercent         float64  `json:"minCpuIdlePercent,omitempty"`
	PressureMemoryAccounting  bool     `json:"pressureMemoryAccounting,omitempty"`
	ElasticHostEnvelope       bool     `json:"elasticHostEnvelope,omitempty"`
	GitHubTimeoutSeconds      int      `json:"githubTimeoutSeconds"`
	TartControlTimeoutSeconds int      `json:"tartControlTimeoutSeconds"`
	BootTimeoutSeconds        int      `json:"bootTimeoutSeconds"`
	AssignedTimeoutSeconds    int      `json:"assignedTimeoutSeconds,omitempty"`
	// GitHubSessionMaxIngestFailures and GitHubSessionFailureWindowSeconds are
	// omitted while they hold the shipped defaults so a rewritten file stays
	// decodable by older strict releases.
	GitHubSessionMaxIngestFailures    int `json:"githubSessionMaxIngestFailures,omitempty"`
	GitHubSessionFailureWindowSeconds int `json:"githubSessionFailureWindowSeconds,omitempty"`
	// SessionYield* express the withdrawal policy of the same broker sessions.
	// Disabled is the explicit off switch: omitting every field ships the
	// policy on, because a node hoarding jobs it cannot run is the failure this
	// defaults against.
	SessionYieldDisabled          bool `json:"sessionYieldDisabled,omitempty"`
	SessionYieldBlockedForSeconds int  `json:"sessionYieldBlockedForSeconds,omitempty"`
	SessionYieldHealthyForSeconds int  `json:"sessionYieldHealthyForSeconds,omitempty"`
	// Membership is omitted when unset so a node that declares nothing encodes
	// exactly the file it encoded before ADR 0063, which an older strict
	// release still decodes.
	Membership string `json:"membership,omitempty"`
	// UpdateDrain* express how this node reaches the quiescence its updater
	// needs. Disabled is the explicit off switch: omitting every field ships the
	// behaviour on, because a node that can never install its own fixes is the
	// failure this defaults against.
	UpdateDrainDisabled          bool `json:"updateDrainDisabled,omitempty"`
	UpdateDrainPendingForSeconds int  `json:"updateDrainPendingForSeconds,omitempty"`
	UpdateDrainMaxWaitSeconds    int  `json:"updateDrainMaxWaitSeconds,omitempty"`
	UpdateDrainCooldownSeconds   int  `json:"updateDrainCooldownSeconds,omitempty"`
	// The guest-liveness bounds are omitted while they hold the shipped defaults,
	// for the same reason: a rewritten file must stay decodable by an older strict
	// release. A stated -1 disables the mechanism outright.
	GuestLivenessRefusals            int `json:"guestLivenessRefusals,omitempty"`
	GuestLivenessWindowSeconds       int `json:"guestLivenessWindowSeconds,omitempty"`
	GuestLivenessProbeTimeoutSeconds int `json:"guestLivenessProbeTimeoutSeconds,omitempty"`
	MacOSBurst                       struct {
		Enabled                bool                 `json:"enabled"`
		AdmissionPolicy        MacOSAdmissionPolicy `json:"admissionPolicy,omitempty"`
		MixedPlatformAdmission bool                 `json:"mixedPlatformAdmission,omitempty"`
		MixedProfileCohorts    bool                 `json:"mixedProfileCohorts,omitempty"`
		BaseVM                 string               `json:"baseVm"`
		BaseImageCapabilities  []string             `json:"baseImageCapabilities,omitempty"`
		BaseImageRunnerVersion string               `json:"baseImageRunnerVersion,omitempty"`
		BaseImageTools         []string             `json:"baseImageTools,omitempty"`
		VMPrefix               string               `json:"vmPrefix"`
		Builder                Profile              `json:"builder"`
		// Compact is the 4 vCPU profile. A file spells it `compact` or, as files
		// written before ADR 0091's amendment of 2026-12-20 still do, `maestro`.
		// Encode writes `compact`; the `maestro` read goes once no node file
		// carries it.
		Compact              *Profile `json:"compact,omitempty"`
		Maestro              *Profile `json:"maestro,omitempty"`
		RootDiskOptions      string   `json:"rootDiskOptions,omitempty"`
		SharedDirectoryPath  string   `json:"sharedDirectoryPath,omitempty"`
		NestedVirtualization bool     `json:"nestedVirtualization,omitempty"`
	} `json:"macosBurst"`
	GitHub  GitHub   `json:"github"`
	Targets []Target `json:"targets"`
	// Priority is a pointer so a fleet that declares no tier encodes no key at
	// all: a release older than issue #224 decodes with DisallowUnknownFields
	// and would refuse the block outright.
	Priority *wirePriority `json:"priority,omitempty"`
}

// decodeCompact reads the one profile a file may spell two ways. Naming both
// fails closed: they could disagree, and neither may silently win.
func decodeCompact(compact, maestro *Profile) (Profile, error) {
	switch {
	case compact != nil && maestro != nil:
		return Profile{}, errors.New("macosBurst names both compact and maestro: they are one profile, keep compact")
	case compact != nil:
		return *compact, nil
	case maestro != nil:
		return *maestro, nil
	}
	return Profile{}, nil
}

func Decode(r io.Reader) (Config, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var w wireConfig
	if err := dec.Decode(&w); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if err := ensureEOF(dec); err != nil {
		return Config{}, err
	}
	compact, err := decodeCompact(w.MacOSBurst.Compact, w.MacOSBurst.Maestro)
	if err != nil {
		return Config{}, err
	}
	mode, err := membership.ParseMode(w.Membership)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Membership:     mode,
		PollInterval:   time.Duration(w.PollSeconds) * time.Second,
		ReservationAge: time.Duration(w.LinuxReservationAgeSecs) * time.Second,
		HostBudget:     hostBudget(w.HostBudget),
		Executor:       decodeExecutor(w.Executor),

		RunnerVersionFloor: w.RunnerVersionFloor,
		GuestArch:          w.GuestArch,
		Linux: Linux{BaseVM: w.BaseVM, VMPrefix: w.VMPrefix, MaxInstances: w.MaxLinuxWhenMacOSIdle,
			Capacity: Resources{CPU: w.MaxLinuxCPU, MemoryMiB: w.MaxLinuxMemoryMiB}, Profiles: normalizeProfiles(w.LinuxProfiles),
			NestedVirtualization:   w.LinuxNestedVirtualization,
			SerialLogDirectory:     w.LinuxSerialLogDirectory,
			BaseImageCapabilities:  append([]string(nil), w.BaseImageCapabilities...),
			BaseImageRunnerVersion: w.BaseImageRunnerVersion,
			BaseImageTools:         append([]string(nil), w.BaseImageTools...)},
		MacOS: MacOS{Enabled: w.MacOSBurst.Enabled, AdmissionPolicy: normalizeMacOSAdmissionPolicy(w.MacOSBurst.AdmissionPolicy),
			MixedPlatformAdmission: w.MacOSBurst.MixedPlatformAdmission, MixedProfileCohorts: w.MacOSBurst.MixedProfileCohorts,
			BaseVM: w.MacOSBurst.BaseVM, VMPrefix: w.MacOSBurst.VMPrefix,
			Builder: w.MacOSBurst.Builder.normalized(), Compact: compact.normalized(),
			RootDiskOptions: w.MacOSBurst.RootDiskOptions, SharedDirectoryPath: w.MacOSBurst.SharedDirectoryPath,
			NestedVirtualization:   w.MacOSBurst.NestedVirtualization,
			BaseImageCapabilities:  append([]string(nil), w.MacOSBurst.BaseImageCapabilities...),
			BaseImageRunnerVersion: w.MacOSBurst.BaseImageRunnerVersion,
			BaseImageTools:         append([]string(nil), w.MacOSBurst.BaseImageTools...)},
		CacheGate: decodeCacheGate(w.CacheGate),
		GitHub:    w.GitHub,
		Timeouts: Timeouts{GitHub: secondsOr(w.GitHubTimeoutSeconds, 15), Tart: secondsOr(w.TartControlTimeoutSeconds, 45),
			Boot: secondsOr(w.BootTimeoutSeconds, 180), Assigned: secondsOr(w.AssignedTimeoutSeconds, 900)},
		Guards: normalizeGuards(w), SessionRecovery: normalizeSessionRecovery(w), SessionYield: normalizeSessionYield(w), UpdateDrain: normalizeUpdateDrain(w),
		GuestLiveness: normalizeGuestLiveness(w), Targets: normalizeTargets(w.Targets),
		Priority: decodePriority(w.Priority),
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Encode writes the stable on-disk JSON representation. Runtime-only resource
// fields and durations are projected back through wireConfig so a decoded file
// can be safely updated with server-assigned scale-set IDs and persisted.
func Encode(w io.Writer, cfg Config) error {
	if w == nil {
		return errors.New("config writer is required")
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config before encoding: %w", err)
	}
	pollSeconds, err := wholeSeconds("poll interval", cfg.PollInterval)
	if err != nil {
		return err
	}
	reservationSeconds, err := wholeSeconds("reservation age", cfg.ReservationAge)
	if err != nil {
		return err
	}
	githubSeconds, err := wholeSeconds("GitHub timeout", cfg.Timeouts.GitHub)
	if err != nil {
		return err
	}
	tartSeconds, err := wholeSeconds("Tart timeout", cfg.Timeouts.Tart)
	if err != nil {
		return err
	}
	bootSeconds, err := wholeSeconds("boot timeout", cfg.Timeouts.Boot)
	if err != nil {
		return err
	}
	assignedSeconds, err := wholeSeconds("assigned timeout", cfg.Timeouts.Assigned)
	if err != nil {
		return err
	}
	sessionWindowSeconds, err := wholeSeconds("session failure window", cfg.SessionRecovery.FailureWindow)
	if err != nil {
		return err
	}
	yieldBlockedSeconds, err := wholeSeconds("session yield blocked bound", cfg.SessionYield.BlockedFor)
	if err != nil {
		return err
	}
	yieldHealthySeconds, err := wholeSeconds("session yield healthy bound", cfg.SessionYield.HealthyFor)
	if err != nil {
		return err
	}
	drainPendingSeconds, err := wholeSeconds("update drain pending bound", cfg.UpdateDrain.PendingFor)
	if err != nil {
		return err
	}
	drainMaxWaitSeconds, err := wholeSeconds("update drain max wait bound", cfg.UpdateDrain.MaxWait)
	if err != nil {
		return err
	}
	drainCooldownSeconds, err := wholeSeconds("update drain cooldown bound", cfg.UpdateDrain.Cooldown)
	if err != nil {
		return err
	}
	priority, err := encodePriority(cfg.Priority)
	if err != nil {
		return err
	}
	guestLiveness, err := encodeGuestLiveness(cfg.GuestLiveness)
	if err != nil {
		return err
	}

	wire := wireConfig{
		BaseVM: cfg.Linux.BaseVM, VMPrefix: cfg.Linux.VMPrefix,
		PollSeconds: pollSeconds, MaxLinuxWhenMacOSIdle: cfg.Linux.MaxInstances,
		MaxLinuxCPU: cfg.Linux.Capacity.CPU, MaxLinuxMemoryMiB: cfg.Linux.Capacity.MemoryMiB,
		BaseImageCapabilities:   append([]string(nil), cfg.Linux.BaseImageCapabilities...),
		BaseImageRunnerVersion:  cfg.Linux.BaseImageRunnerVersion,
		BaseImageTools:          append([]string(nil), cfg.Linux.BaseImageTools...),
		RunnerVersionFloor:      cfg.RunnerVersionFloor,
		GuestArch:               cfg.GuestArch,
		CacheGate:               encodeCacheGate(cfg.CacheGate),
		LinuxReservationAgeSecs: reservationSeconds, LinuxProfiles: encodeProfiles(cfg.Linux.Profiles),
		MinFreeDiskGiB: cfg.Guards.MinFreeDiskGiB, MinAvailableMemoryMiB: cfg.Guards.MinAvailableMemoryMiB,
		MaxSwapUsedMiB: cfg.Guards.MaxSwapUsedMiB, MaxLoadAverage: cfg.Guards.MaxLoadAverage,
		MinCPUIdlePercent: cfg.Guards.MinCPUIdlePercent, PressureMemoryAccounting: cfg.Guards.PressureMemoryAccounting,
		ElasticHostEnvelope:       cfg.Guards.ElasticHostEnvelope,
		GitHubTimeoutSeconds:      githubSeconds,
		TartControlTimeoutSeconds: tartSeconds, BootTimeoutSeconds: bootSeconds, AssignedTimeoutSeconds: assignedSeconds,
		GitHub: cfg.GitHub, Targets: normalizeTargets(cfg.Targets), Priority: priority,
		GuestLivenessRefusals:            guestLiveness.refusals,
		GuestLivenessWindowSeconds:       guestLiveness.windowSeconds,
		GuestLivenessProbeTimeoutSeconds: guestLiveness.probeSeconds,
		Membership:                       string(cfg.Membership),
	}
	// Only non-default recovery bounds are emitted; see wireConfig.
	if cfg.Guards.MinFreeInodePercent != defaultMinFreeInodePercent {
		wire.MinFreeInodePercent = cfg.Guards.MinFreeInodePercent
	}
	if cfg.Guards.MinFreeSwapMiB != defaultMinFreeSwapMiB {
		reserve := cfg.Guards.MinFreeSwapMiB
		wire.MinFreeSwapMiB = &reserve
	}
	if cfg.Guards.SwapOutPagesPerSecond != executor.DefaultSwapOutPagesPerSecond {
		threshold := cfg.Guards.SwapOutPagesPerSecond
		wire.SwapOutPagesPerSecond = &threshold
	}
	if cfg.Guards.SwapOutHardPagesPerSecond != executor.DefaultSwapOutHardPagesPerSecond {
		hard := cfg.Guards.SwapOutHardPagesPerSecond
		wire.SwapOutHardPagesPerSecond = &hard
	}
	if cfg.Guards.MemoryStallPercent != executor.DefaultMemoryStallPercent {
		stall := cfg.Guards.MemoryStallPercent
		wire.MemoryStallPercent = &stall
	}
	if cfg.SessionRecovery.MaxConsecutiveFailures != defaultSessionMaxIngestFailures {
		wire.GitHubSessionMaxIngestFailures = cfg.SessionRecovery.MaxConsecutiveFailures
	}
	if cfg.SessionRecovery.FailureWindow != defaultSessionFailureWindow {
		wire.GitHubSessionFailureWindowSeconds = sessionWindowSeconds
	}
	if !cfg.SessionYield.Enabled {
		wire.SessionYieldDisabled = true
	}
	if cfg.SessionYield.BlockedFor != defaultSessionYieldBlockedFor {
		wire.SessionYieldBlockedForSeconds = yieldBlockedSeconds
	}
	if cfg.SessionYield.HealthyFor != defaultSessionYieldHealthyFor {
		wire.SessionYieldHealthyForSeconds = yieldHealthySeconds
	}
	if !cfg.UpdateDrain.Enabled {
		wire.UpdateDrainDisabled = true
	}
	if cfg.UpdateDrain.PendingFor != defaultUpdateDrainPendingFor {
		wire.UpdateDrainPendingForSeconds = drainPendingSeconds
	}
	if cfg.UpdateDrain.MaxWait != defaultUpdateDrainMaxWait {
		wire.UpdateDrainMaxWaitSeconds = drainMaxWaitSeconds
	}
	if cfg.UpdateDrain.Cooldown != defaultUpdateDrainCooldown {
		wire.UpdateDrainCooldownSeconds = drainCooldownSeconds
	}
	if cfg.HostBudget != (Resources{}) {
		budget := cfg.HostBudget
		wire.HostBudget = &budget
	}
	if cfg.Executor.Backend != ExecutorNone {
		wire.Executor = &wireExecutor{Backend: cfg.Executor.Backend, Image: cfg.Executor.Image,
			Binary: cfg.Executor.Binary, KVMProfiles: append([]string(nil), cfg.Executor.KVMProfiles...),
			GPUProfiles:      append([]string(nil), cfg.Executor.GPUProfiles...),
			EmulatorSlotsDir: cfg.Executor.EmulatorSlotsDir, YieldMemory: cfg.Executor.YieldMemory,
			HoldCommand: append([]string(nil), cfg.Executor.HoldCommand...)}
	}
	wire.MacOSBurst.Enabled = cfg.MacOS.Enabled
	if cfg.MacOS.AdmissionPolicy == MacOSAdmissionExclusive {
		wire.MacOSBurst.AdmissionPolicy = MacOSAdmissionExclusive
	}
	wire.MacOSBurst.MixedPlatformAdmission = cfg.MacOS.MixedPlatformAdmission
	wire.MacOSBurst.MixedProfileCohorts = cfg.MacOS.MixedProfileCohorts
	wire.MacOSBurst.BaseVM = cfg.MacOS.BaseVM
	wire.MacOSBurst.BaseImageCapabilities = append([]string(nil), cfg.MacOS.BaseImageCapabilities...)
	wire.MacOSBurst.BaseImageRunnerVersion = cfg.MacOS.BaseImageRunnerVersion
	wire.MacOSBurst.BaseImageTools = append([]string(nil), cfg.MacOS.BaseImageTools...)
	wire.MacOSBurst.VMPrefix = cfg.MacOS.VMPrefix
	wire.MacOSBurst.Builder = encodeProfile(cfg.MacOS.Builder)
	compact := encodeProfile(cfg.MacOS.Compact)
	wire.MacOSBurst.Compact = &compact
	wire.MacOSBurst.RootDiskOptions = cfg.MacOS.RootDiskOptions
	wire.MacOSBurst.SharedDirectoryPath = cfg.MacOS.SharedDirectoryPath
	wire.LinuxNestedVirtualization = cfg.Linux.NestedVirtualization
	wire.LinuxSerialLogDirectory = cfg.Linux.SerialLogDirectory

	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(wire); err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return nil
}

// wireGuestLiveness is the encoded form of the bound: the three fields that go
// on the wire, each zero while it holds its shipped default so a rewritten file
// stays byte-identical for a node that never stated one.
type wireGuestLiveness struct {
	refusals      int
	windowSeconds int
	probeSeconds  int
}

func encodeGuestLiveness(liveness GuestLiveness) (wireGuestLiveness, error) {
	if !liveness.Enabled() {
		// A disabled bound must survive a round trip as a disabled bound, so the
		// sentinel is written rather than omitted.
		return wireGuestLiveness{refusals: guestLivenessDisabledRefusals}, nil
	}
	windowSeconds, err := wholeSeconds("guest liveness window", liveness.Window)
	if err != nil {
		return wireGuestLiveness{}, err
	}
	probeSeconds, err := wholeSeconds("guest liveness probe timeout", liveness.ProbeTimeout)
	if err != nil {
		return wireGuestLiveness{}, err
	}
	encoded := wireGuestLiveness{}
	if liveness.ConsecutiveRefusals != defaultGuestLivenessRefusals {
		encoded.refusals = liveness.ConsecutiveRefusals
	}
	if liveness.Window != defaultGuestLivenessWindow {
		encoded.windowSeconds = windowSeconds
	}
	if liveness.ProbeTimeout != defaultGuestLivenessProbe {
		encoded.probeSeconds = probeSeconds
	}
	return encoded, nil
}

func wholeSeconds(name string, value time.Duration) (int, error) {
	if value%time.Second != 0 {
		return 0, fmt.Errorf("%s must use whole seconds", name)
	}
	return int(value / time.Second), nil
}

func encodeProfiles(profiles []Profile) []Profile {
	out := make([]Profile, len(profiles))
	for i, profile := range profiles {
		out[i] = encodeProfile(profile)
	}
	return out
}

func encodeProfile(profile Profile) Profile {
	profile = profile.normalized()
	profile.CPU = profile.Resources.CPU
	profile.MemoryMiB = profile.Resources.MemoryMiB
	return profile
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err == io.EOF {
		return nil
	} else if err != nil {
		return fmt.Errorf("decode trailing data: %w", err)
	}
	return errors.New("decode config: multiple JSON values")
}

func secondsOr(value, fallback int) time.Duration {
	if value == 0 {
		value = fallback
	}
	return time.Duration(value) * time.Second
}

func normalizeGuards(w wireConfig) Guards {
	guards := Guards{MinFreeDiskGiB: w.MinFreeDiskGiB, MinFreeInodePercent: w.MinFreeInodePercent,
		MinAvailableMemoryMiB: w.MinAvailableMemoryMiB,
		MaxSwapUsedMiB:        w.MaxSwapUsedMiB, SwapOutPagesPerSecond: executor.DefaultSwapOutPagesPerSecond,
		MinFreeSwapMiB:            defaultMinFreeSwapMiB,
		SwapOutHardPagesPerSecond: executor.DefaultSwapOutHardPagesPerSecond,
		MemoryStallPercent:        executor.DefaultMemoryStallPercent,
		MaxLoadAverage:            w.MaxLoadAverage, MinCPUIdlePercent: w.MinCPUIdlePercent,
		PressureMemoryAccounting: w.PressureMemoryAccounting, ElasticHostEnvelope: w.ElasticHostEnvelope}
	if guards.MinFreeInodePercent == 0 {
		guards.MinFreeInodePercent = defaultMinFreeInodePercent
	}
	// Omitted means the default; a stated value, even 0, is kept for Validate.
	if w.SwapOutPagesPerSecond != nil {
		guards.SwapOutPagesPerSecond = *w.SwapOutPagesPerSecond
	}
	if w.SwapOutHardPagesPerSecond != nil {
		guards.SwapOutHardPagesPerSecond = *w.SwapOutHardPagesPerSecond
	}
	if w.MemoryStallPercent != nil {
		guards.MemoryStallPercent = *w.MemoryStallPercent
	}
	if w.MinFreeSwapMiB != nil {
		guards.MinFreeSwapMiB = *w.MinFreeSwapMiB
	}
	if guards.MinAvailableMemoryMiB == 0 {
		guards.MinAvailableMemoryMiB = defaultMinAvailableMemoryMiB
	}
	if guards.MaxSwapUsedMiB == 0 {
		guards.MaxSwapUsedMiB = defaultMaxSwapUsedMiB
	}
	if guards.MaxLoadAverage == 0 {
		guards.MaxLoadAverage = defaultMaxLoadAverage
	}
	if guards.MinCPUIdlePercent == 0 {
		guards.MinCPUIdlePercent = defaultMinCPUIdlePercent
	}
	return guards
}

// hostBudget reads the optional ceiling. An absent object is the zero vector,
// which imposes no bound anywhere; a present one is carried through untouched so
// Validate reports what the operator actually wrote rather than a normalized
// version of it.
func hostBudget(budget *Resources) Resources {
	if budget == nil {
		return Resources{}
	}
	return *budget
}

func normalizeUpdateDrain(w wireConfig) UpdateDrain {
	drain := UpdateDrain{Enabled: !w.UpdateDrainDisabled,
		PendingFor: time.Duration(w.UpdateDrainPendingForSeconds) * time.Second,
		MaxWait:    time.Duration(w.UpdateDrainMaxWaitSeconds) * time.Second,
		Cooldown:   time.Duration(w.UpdateDrainCooldownSeconds) * time.Second}
	if drain.PendingFor == 0 {
		drain.PendingFor = defaultUpdateDrainPendingFor
	}
	if drain.MaxWait == 0 {
		drain.MaxWait = defaultUpdateDrainMaxWait
	}
	if drain.Cooldown == 0 {
		drain.Cooldown = defaultUpdateDrainCooldown
	}
	return drain
}

func normalizeSessionYield(w wireConfig) SessionYield {
	yield := SessionYield{Enabled: !w.SessionYieldDisabled,
		BlockedFor: time.Duration(w.SessionYieldBlockedForSeconds) * time.Second,
		HealthyFor: time.Duration(w.SessionYieldHealthyForSeconds) * time.Second}
	if yield.BlockedFor == 0 {
		yield.BlockedFor = defaultSessionYieldBlockedFor
	}
	if yield.HealthyFor == 0 {
		yield.HealthyFor = defaultSessionYieldHealthyFor
	}
	return yield
}

func normalizeSessionRecovery(w wireConfig) SessionRecovery {
	recovery := SessionRecovery{MaxConsecutiveFailures: w.GitHubSessionMaxIngestFailures,
		FailureWindow: time.Duration(w.GitHubSessionFailureWindowSeconds) * time.Second}
	if recovery.MaxConsecutiveFailures == 0 {
		recovery.MaxConsecutiveFailures = defaultSessionMaxIngestFailures
	}
	if recovery.FailureWindow == 0 {
		recovery.FailureWindow = defaultSessionFailureWindow
	}
	return recovery
}

// normalizeGuestLiveness projects the three optional wire fields onto the
// runtime bound. An omitted field is the shipped default; the sentinel -1 is an
// operator explicitly stating that this node does not probe its guests, and it
// disables the mechanism rather than defaulting it back on. A destructive bound
// must be as easy to turn off as it was to leave alone.
func normalizeGuestLiveness(w wireConfig) GuestLiveness {
	if w.GuestLivenessRefusals == guestLivenessDisabledRefusals || w.GuestLivenessWindowSeconds == guestLivenessDisabledWindowSecs {
		return GuestLiveness{}
	}
	liveness := GuestLiveness{ConsecutiveRefusals: w.GuestLivenessRefusals,
		Window:       time.Duration(w.GuestLivenessWindowSeconds) * time.Second,
		ProbeTimeout: time.Duration(w.GuestLivenessProbeTimeoutSeconds) * time.Second}
	if liveness.ConsecutiveRefusals == 0 {
		liveness.ConsecutiveRefusals = defaultGuestLivenessRefusals
	}
	if liveness.Window == 0 {
		liveness.Window = defaultGuestLivenessWindow
	}
	if liveness.ProbeTimeout == 0 {
		liveness.ProbeTimeout = defaultGuestLivenessProbe
	}
	return liveness
}

func normalizeProfiles(in []Profile) []Profile {
	out := make([]Profile, len(in))
	for i, p := range in {
		out[i] = p.normalized()
	}
	return out
}

func normalizeTargets(in []Target) []Target {
	out := make([]Target, len(in))
	for i, target := range in {
		out[i] = target.normalized()
	}
	return out
}

func normalizeMacOSAdmissionPolicy(policy MacOSAdmissionPolicy) MacOSAdmissionPolicy {
	if policy == "" {
		return MacOSAdmissionShared
	}
	return policy
}

// decodeExecutor projects the optional wire block onto the runtime struct. An
// absent block and a block naming no backend are the same node: one that cannot
// bring an instance into existence.
func decodeExecutor(w *wireExecutor) Executor {
	if w == nil {
		return Executor{}
	}
	return Executor{Backend: w.Backend, Image: w.Image, Binary: w.Binary, EmulatorSlotsDir: w.EmulatorSlotsDir, YieldMemory: w.YieldMemory,
		KVMProfiles: append([]string(nil), w.KVMProfiles...),
		GPUProfiles: append([]string(nil), w.GPUProfiles...),
		HoldCommand: append([]string(nil), w.HoldCommand...)}
}

func Default() Config {
	return Config{
		PollInterval: 20 * time.Second, ReservationAge: 5 * time.Minute,
		Linux: Linux{BaseVM: "linux-runner-base", VMPrefix: "gha-linux", MaxInstances: 4,
			Capacity: Resources{CPU: 8, MemoryMiB: 16384}, Profiles: []Profile{
				{ID: "small", Label: "linux-small", Resources: Resources{CPU: 1, MemoryMiB: 2048}, DiskGiB: 50},
				{ID: "medium", Label: "linux-medium", Resources: Resources{CPU: 2, MemoryMiB: 4096}, DiskGiB: 50},
				{ID: "large", Label: "linux-large", Resources: Resources{CPU: 4, MemoryMiB: 8192}, DiskGiB: 50},
			}},
		MacOS: MacOS{Enabled: true, AdmissionPolicy: MacOSAdmissionShared, BaseVM: "macos-tartelet-base", VMPrefix: "gha-macos",
			Builder: Profile{ID: "builder", Label: "macos-builder", Resources: Resources{CPU: 8, MemoryMiB: 12288}, MaxActive: 1},
			Compact: Profile{ID: "maestro", Label: "macos-maestro", Resources: Resources{CPU: 4, MemoryMiB: 7168}, MaxActive: 2}},
		Timeouts: Timeouts{GitHub: 15 * time.Second, Tart: 45 * time.Second, Boot: 3 * time.Minute, Assigned: 15 * time.Minute},
		Guards: Guards{MinFreeDiskGiB: 60, MinFreeInodePercent: defaultMinFreeInodePercent,
			MinAvailableMemoryMiB: defaultMinAvailableMemoryMiB,
			MaxSwapUsedMiB:        defaultMaxSwapUsedMiB, SwapOutPagesPerSecond: executor.DefaultSwapOutPagesPerSecond,
			MinFreeSwapMiB:            defaultMinFreeSwapMiB,
			SwapOutHardPagesPerSecond: executor.DefaultSwapOutHardPagesPerSecond,
			MemoryStallPercent:        executor.DefaultMemoryStallPercent,
			MaxLoadAverage:            defaultMaxLoadAverage,
			MinCPUIdlePercent:         defaultMinCPUIdlePercent},
		SessionRecovery: SessionRecovery{MaxConsecutiveFailures: defaultSessionMaxIngestFailures,
			FailureWindow: defaultSessionFailureWindow},
		SessionYield: SessionYield{Enabled: true, BlockedFor: defaultSessionYieldBlockedFor,
			HealthyFor: defaultSessionYieldHealthyFor},
		UpdateDrain: UpdateDrain{Enabled: true, PendingFor: defaultUpdateDrainPendingFor,
			MaxWait: defaultUpdateDrainMaxWait, Cooldown: defaultUpdateDrainCooldown},
		GuestLiveness: GuestLiveness{ConsecutiveRefusals: defaultGuestLivenessRefusals,
			Window: defaultGuestLivenessWindow, ProbeTimeout: defaultGuestLivenessProbe},
		Targets: []Target{{Type: "repo", Slug: "owner/repo", MaxActive: 4, SchedulingClass: domain.SchedulingStandard}},
	}
}

func (c Config) Clone() Config {
	out := c
	out.Executor.KVMProfiles = append([]string(nil), c.Executor.KVMProfiles...)
	out.Executor.GPUProfiles = append([]string(nil), c.Executor.GPUProfiles...)
	out.Executor.HoldCommand = append([]string(nil), c.Executor.HoldCommand...)
	out.Linux.Profiles = append([]Profile(nil), c.Linux.Profiles...)
	for i := range out.Linux.Profiles {
		out.Linux.Profiles[i].Aliases = append([]string(nil), c.Linux.Profiles[i].Aliases...)
		out.Linux.Profiles[i].OccupancyBudgetSeconds = cloneBudget(c.Linux.Profiles[i].OccupancyBudgetSeconds)
	}
	out.Linux.BaseImageCapabilities = append([]string(nil), c.Linux.BaseImageCapabilities...)
	out.MacOS.BaseImageCapabilities = append([]string(nil), c.MacOS.BaseImageCapabilities...)
	out.Linux.BaseImageTools = append([]string(nil), c.Linux.BaseImageTools...)
	out.MacOS.BaseImageTools = append([]string(nil), c.MacOS.BaseImageTools...)
	out.MacOS.Builder.Aliases = append([]string(nil), c.MacOS.Builder.Aliases...)
	out.MacOS.Compact.Aliases = append([]string(nil), c.MacOS.Compact.Aliases...)
	out.MacOS.Builder.OccupancyBudgetSeconds = cloneBudget(c.MacOS.Builder.OccupancyBudgetSeconds)
	out.MacOS.Compact.OccupancyBudgetSeconds = cloneBudget(c.MacOS.Compact.OccupancyBudgetSeconds)
	out.GitHub.ParkedScaleSetAuditMinutes = cloneBudget(c.GitHub.ParkedScaleSetAuditMinutes)
	out.GitHub.ScaleSets = append([]ScaleSet(nil), c.GitHub.ScaleSets...)
	for i := range out.GitHub.ScaleSets {
		out.GitHub.ScaleSets[i] = c.GitHub.ScaleSets[i].clone()
	}
	out.GitHub.Installations = append([]GitHubInstallation(nil), c.GitHub.Installations...)
	out.GitHub.Scopes = append([]GitHubScope(nil), c.GitHub.Scopes...)
	for i := range out.GitHub.Scopes {
		out.GitHub.Scopes[i].Targets = append([]string(nil), c.GitHub.Scopes[i].Targets...)
		out.GitHub.Scopes[i].ScaleSets = append([]ScaleSet(nil), c.GitHub.Scopes[i].ScaleSets...)
		for j := range out.GitHub.Scopes[i].ScaleSets {
			out.GitHub.Scopes[i].ScaleSets[j] = c.GitHub.Scopes[i].ScaleSets[j].clone()
		}
	}
	out.Targets = append([]Target(nil), c.Targets...)
	for i := range out.Targets {
		out.Targets[i].RunnerLabels = append([]string(nil), c.Targets[i].RunnerLabels...)
	}
	out.Priority = c.Priority.clone()
	return out
}

// cloneBudget copies the stated ceiling by value so a clone and its original
// cannot alias one operator setting.
func cloneBudget(seconds *int) *int {
	if seconds == nil {
		return nil
	}
	copied := *seconds
	return &copied
}

// ExecutesLinux reports whether this node boots Linux guests at all.
//
// It is the one predicate the rest of the fleet asks, stated once here rather
// than re-derived at each call site, and it asks about PROFILES rather than
// about `baseVm`. A profile is the only thing a Linux job can be placed on: the
// scheduler admits against a profile, a scale set routes to a profile, and a
// label resolves to a profile. A node that declares none can never boot a Linux
// guest whatever else its file happens to still carry, which is precisely the
// state ADR 0055 leaves a Mac in once its Linux consumers have moved.
//
// `baseVm` cannot answer the question. The schema keeps it on every node — an
// observe-only Linux node and a podman container node both carry a Tart base VM
// name they will never clone (ADR 0034) — so a predicate on the field would
// call node-b a Tart Linux host.
func (c Config) ExecutesLinux() bool { return len(c.Linux.Profiles) > 0 }

// LargestLinuxProfileMiB is the most memory any one Linux guest may hold: the
// container limit of the largest profile, and so the bound on any single guest
// process the host OOM killer could weigh (ADR 0104). Zero when the node
// declares no Linux profile.
func (c Config) LargestLinuxProfileMiB() int {
	largest := 0
	for _, profile := range c.Linux.Profiles {
		largest = max(largest, profile.normalized().Resources.MemoryMiB)
	}
	return largest
}

func (c Config) Validate() error {
	if err := c.GitHub.validateOrphanRequeue(); err != nil {
		return err
	}
	if c.PollInterval <= 0 || c.ReservationAge <= 0 {
		return errors.New("intervals must be positive")
	}
	if err := c.Priority.validate(); err != nil {
		return err
	}
	if c.Timeouts.GitHub <= 0 || c.Timeouts.Tart <= 0 || c.Timeouts.Boot <= 0 {
		return errors.New("timeouts must be positive")
	}
	if c.Timeouts.Assigned < time.Minute || c.Timeouts.Assigned > time.Hour {
		return errors.New("assigned timeout must be between 60 and 3600 seconds")
	}
	if c.SessionRecovery.MaxConsecutiveFailures < 1 || c.SessionRecovery.MaxConsecutiveFailures > maxSessionMaxIngestFailures {
		return errors.New("github session max ingest failures must be between 1 and 100")
	}
	if c.SessionRecovery.FailureWindow < minSessionFailureWindow || c.SessionRecovery.FailureWindow > maxSessionFailureWindow {
		return errors.New("github session failure window must be between 30 and 3600 seconds")
	}
	if c.SessionYield.BlockedFor < minSessionYieldBound || c.SessionYield.BlockedFor > maxSessionYieldBound {
		return errors.New("session yield blocked bound must be between 30 and 3600 seconds")
	}
	if c.SessionYield.HealthyFor < minSessionYieldBound || c.SessionYield.HealthyFor > maxSessionYieldBound {
		return errors.New("session yield healthy bound must be between 30 and 3600 seconds")
	}
	if err := c.validateMembership(); err != nil {
		return err
	}
	for name, bound := range map[string]time.Duration{"pending": c.UpdateDrain.PendingFor,
		"max wait": c.UpdateDrain.MaxWait, "cooldown": c.UpdateDrain.Cooldown} {
		if bound < minUpdateDrainBound || bound > maxUpdateDrainBound {
			return fmt.Errorf("update drain %s bound must be between 60 and 86400 seconds", name)
		}
	}
	if err := c.GuestLiveness.validate(); err != nil {
		return err
	}
	// A negative cadence is refused rather than read as "off": the operator who
	// meant to disable the audit writes 0, and reading a typo as silence is how a
	// detector stops existing without anyone deciding it should.
	if c.GitHub.ParkedScaleSetAuditMinutes != nil &&
		(*c.GitHub.ParkedScaleSetAuditMinutes < 0 || *c.GitHub.ParkedScaleSetAuditMinutes > maxParkedScaleSetAuditMinutes) {
		return errors.New("parked scale set audit minutes must be between 0 and 1440")
	}
	if !c.ExecutesLinux() && !c.MacOS.Enabled {
		return errors.New("a node must have at least one execution technology: declare linuxProfiles or enable macosBurst")
	}
	// `baseVm` is the one Linux key a node that boots no Linux guest may omit:
	// it names an image, and an image nothing is routed to is not a setting.
	// `vmPrefix` stays required because it is a well-formedness key of the
	// schema on every node, not a statement about Linux.
	if c.Linux.VMPrefix == "" || (c.ExecutesLinux() && c.Linux.BaseVM == "") {
		return errors.New("linux base VM and prefix are required")
	}
	// The next two are NOT Linux-only, whatever their names say, and a node that
	// retires its Linux execution must keep them. Under ADR 0012 -- which is the
	// default, and what both Macs run -- `maxLinuxCpu`/`maxLinuxMemoryMb` are the
	// node's SHARED cross-platform admission envelope, and `maxLinuxWhenMacosIdle`
	// is its slot count; a macOS guest is charged against all three
	// (scheduler.staticFree). Under ADR 0018's elastic envelope they still seed
	// the bound before the physical total narrows it (scheduler.elasticFree), and
	// `physicalBound` takes a minimum, so a zero here is a zero there too.
	//
	// Accepting a zero envelope on a macOS-only node would therefore produce a
	// daemon that starts, reports healthy, polls its scale sets, and admits
	// nothing at all, forever -- an empty queue on a healthy host, which is
	// exactly what a fault looks like (#230) and exactly what this fleet's
	// incident history says nobody spots.
	if c.Linux.MaxInstances < 1 || c.Linux.MaxInstances > maxSlots {
		return fmt.Errorf("linux max instances must be between 1 and %d", maxSlots)
	}
	if c.Linux.Capacity.CPU <= 0 || c.Linux.Capacity.MemoryMiB <= 0 {
		return errors.New("linux capacity must be positive")
	}
	if fillable := c.fillableSlots(); c.Linux.MaxInstances > max(alwaysDeclarableSlots, fillable) {
		return fmt.Errorf("linux max instances: %d slots exceed the %d the envelope can fill with its smallest Linux guest; above %d, every slot must be one a guest can occupy",
			c.Linux.MaxInstances, fillable, alwaysDeclarableSlots)
	}
	if c.MacOS.NestedVirtualization {
		return errors.New("macOS guests do not support nested virtualization (Apple Virtualization framework limitation); use linuxNestedVirtualization")
	}
	if c.Guards.MinFreeDiskGiB <= 0 {
		return errors.New("disk reserve must be positive")
	}
	if c.MacOS.RootDiskOptions != "" && c.MacOS.RootDiskOptions != "sync=none" &&
		c.MacOS.RootDiskOptions != "sync=fsync" && c.MacOS.RootDiskOptions != "sync=full" {
		return errors.New("macOS root disk options must be sync=none, sync=fsync, or sync=full")
	}
	if c.MacOS.SharedDirectoryPath != "" && !filepath.IsAbs(c.MacOS.SharedDirectoryPath) {
		return errors.New("macOS shared directory path must be absolute")
	}
	policy := normalizeMacOSAdmissionPolicy(c.MacOS.AdmissionPolicy)
	if policy != MacOSAdmissionShared && policy != MacOSAdmissionExclusive {
		return fmt.Errorf("invalid macOS admission policy %q", c.MacOS.AdmissionPolicy)
	}
	if c.Guards.MinAvailableMemoryMiB < 0 || c.Guards.MaxSwapUsedMiB < 0 || c.Guards.MinFreeSwapMiB < 0 ||
		c.Guards.MaxLoadAverage < 0 ||
		math.IsNaN(c.Guards.MaxLoadAverage) || math.IsInf(c.Guards.MaxLoadAverage, 0) ||
		c.Guards.MinCPUIdlePercent < 0 || c.Guards.MinCPUIdlePercent > 100 ||
		math.IsNaN(c.Guards.MinCPUIdlePercent) || math.IsInf(c.Guards.MinCPUIdlePercent, 0) ||
		!(c.Guards.MinFreeInodePercent > 0 && c.Guards.MinFreeInodePercent <= 100) ||
		!(c.Guards.SwapOutPagesPerSecond > 0) || math.IsInf(c.Guards.SwapOutPagesPerSecond, 0) ||
		!(c.Guards.SwapOutHardPagesPerSecond >= c.Guards.SwapOutPagesPerSecond) ||
		math.IsInf(c.Guards.SwapOutHardPagesPerSecond, 0) ||
		!(c.Guards.MemoryStallPercent > 0 && c.Guards.MemoryStallPercent <= 100) {
		return errors.New("host pressure guards are invalid")
	}
	seenProfiles := map[string]struct{}{}
	for _, raw := range c.Linux.Profiles {
		p := raw.normalized()
		if p.ID == "" || p.Label == "" || p.Resources.CPU <= 0 || p.Resources.MemoryMiB <= 0 || p.DiskGiB < 0 {
			return errors.New("invalid linux profile")
		}
		if !p.occupancyBudgetInRange() {
			return fmt.Errorf("linux profile %s: %w", p.ID, errOccupancyBudgetRange)
		}
		if p.Resources.CPU > c.Linux.Capacity.CPU || p.Resources.MemoryMiB > c.Linux.Capacity.MemoryMiB {
			return fmt.Errorf("profile %s exceeds capacity", p.ID)
		}
		if _, ok := seenProfiles[folded(p.ID)]; ok {
			return fmt.Errorf("duplicate profile %s", p.ID)
		}
		seenProfiles[folded(p.ID)] = struct{}{}
	}
	seenTargets := map[string]struct{}{}
	for _, target := range c.Targets {
		if target.Type != "repo" || strings.Count(target.Slug, "/") != 1 || target.MaxActive <= 0 {
			return fmt.Errorf("invalid target %q", target.Slug)
		}
		schedulingClass := target.normalized().SchedulingClass
		if schedulingClass != domain.SchedulingStandard && schedulingClass != domain.SchedulingControlPlane {
			return fmt.Errorf("invalid scheduling class %q for target %s", target.SchedulingClass, target.Slug)
		}
		if _, ok := seenTargets[target.Slug]; ok {
			return fmt.Errorf("duplicate target %s", target.Slug)
		}
		seenTargets[target.Slug] = struct{}{}
	}
	if c.MacOS.Enabled {
		if c.MacOS.BaseVM == "" || c.MacOS.VMPrefix == "" {
			return errors.New("macOS base VM and prefix are required")
		}
		for _, p := range []Profile{c.MacOS.Builder.normalized(), c.MacOS.Compact.normalized()} {
			if p.Label == "" || p.Resources.CPU <= 0 || p.Resources.MemoryMiB <= 0 || p.MaxActive <= 0 {
				return errors.New("invalid macOS profile")
			}
			if !p.occupancyBudgetInRange() {
				return fmt.Errorf("macOS profile %s: %w", p.ID, errOccupancyBudgetRange)
			}
		}
	}
	if err := c.validateHostBudget(); err != nil {
		return err
	}
	if err := c.validateExecutor(); err != nil {
		return err
	}
	if err := c.validateRetiredLinuxExecution(); err != nil {
		return err
	}
	if err := c.validateCapabilities(); err != nil {
		return err
	}
	if err := c.validateRunnerVersions(); err != nil {
		return err
	}
	if err := c.validateTools(); err != nil {
		return err
	}
	if err := c.validateCacheGate(); err != nil {
		return err
	}
	if err := c.validateGuestArch(); err != nil {
		return err
	}
	// Label derivation runs last so a broken vector is reported as the vector
	// error it is, not as the naming failure it also causes.
	_, err := c.profileLabelSets()
	return err
}

// validateHostBudget checks the two things about a ceiling that are knowable
// from a file alone. Whether the budget fits the physical machine is not one of
// them -- `fleet config validate` decodes a configuration and never probes a
// host -- so that check lives at the runtime probe (see internal/app).
//
// The second rule is the ADR 0032 interaction. A profile is named by a runner
// label, GitHub routes jobs to it through a scale set, and a job routed to a
// shape whose vector cannot fit inside the budget can never be admitted on this
// node: not throttled, not delayed behind other work, but queued forever. That
// is a configuration error, so it is refused here rather than discovered as a
// starving queue. Only profiles this node actually exposes are checked, because
// a profile with no scale set anywhere receives no jobs -- which is what lets a
// budgeted node keep the mandatory macosBurst.builder in its file while serving
// compact alone.
func (c Config) validateHostBudget() error {
	if c.HostBudget == (Resources{}) {
		return nil
	}
	if c.HostBudget.CPU <= 0 || c.HostBudget.MemoryMiB <= 0 {
		return fmt.Errorf("host budget must set a positive cpu and memoryMb, got %d cpu and %d MiB",
			c.HostBudget.CPU, c.HostBudget.MemoryMiB)
	}
	exposed := c.exposedProfiles()
	for _, raw := range c.budgetedProfiles() {
		profile := raw.normalized()
		if _, routed := exposed[profile.ID]; !routed {
			continue
		}
		if profile.Resources.CPU > c.HostBudget.CPU || profile.Resources.MemoryMiB > c.HostBudget.MemoryMiB {
			return fmt.Errorf("profile %s needs %d cpu and %d MiB, which can never fit the host budget of %d cpu and %d MiB",
				profile.ID, profile.Resources.CPU, profile.Resources.MemoryMiB, c.HostBudget.CPU, c.HostBudget.MemoryMiB)
		}
	}
	return nil
}

// budgetedProfiles is every profile this node can boot. macOS profiles count
// only when macOS is enabled, matching what the scheduler is given.
func (c Config) budgetedProfiles() []Profile {
	profiles := append([]Profile(nil), c.Linux.Profiles...)
	if c.MacOS.Enabled {
		profiles = append(profiles, c.MacOS.Builder, c.MacOS.Compact)
	}
	return profiles
}

// exposedProfiles is every profile GitHub can route a job to on this node: the
// profile of each scale set, in the legacy flat list and in every scope.
// validateExecutor checks the container backend the way a file can be checked:
// the backend is one this build implements, an image is present and cannot be
// read as a command-line option, and every profile granted a device is a profile
// this node actually declares.
//
// The last rule is the one worth having. ADR 0034 gives /dev/kvm to the
// Android emulator profile alone, and a typo in that list would silently grant
// nothing -- a workflow that fails deep inside an emulator boot rather than at
// the configuration that caused it.
func (c Config) validateExecutor() error {
	if c.Executor.Backend == ExecutorNone {
		if c.Executor.Image != "" || c.Executor.Binary != "" ||
			len(c.Executor.KVMProfiles) > 0 || len(c.Executor.GPUProfiles) > 0 || len(c.Executor.HoldCommand) > 0 || c.Executor.EmulatorSlotsDir != "" || c.Executor.YieldMemory {
			return errors.New("executor settings require an executor backend")
		}
		return nil
	}
	if c.Executor.Backend != ExecutorPodman {
		return fmt.Errorf("unsupported executor backend %q", c.Executor.Backend)
	}
	if err := domain.ValidateImageReference(c.Executor.Image); err != nil {
		return fmt.Errorf("executor image: %w", err)
	}
	if dir := c.Executor.EmulatorSlotsDir; dir != "" {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" || strings.ContainsAny(dir, ",\r\n\x00") {
			return errors.New("executor emulatorSlotsDir must be a clean absolute dedicated directory without commas or control characters")
		}
		if len(c.Executor.KVMProfiles) == 0 {
			return errors.New("executor emulatorSlotsDir requires at least one KVM profile")
		}
	}
	declared := make(map[string]struct{}, len(c.Linux.Profiles))
	for _, profile := range c.Linux.Profiles {
		declared[profile.normalized().ID] = struct{}{}
	}
	for _, grant := range []struct {
		device   string
		profiles []string
	}{{"/dev/kvm", c.Executor.KVMProfiles}, {"the graphics device", c.Executor.GPUProfiles}} {
		for _, profile := range grant.profiles {
			if _, ok := declared[profile]; !ok {
				return fmt.Errorf("executor grants %s to undeclared profile %q", grant.device, profile)
			}
		}
	}
	for _, argument := range c.Executor.HoldCommand {
		if strings.TrimSpace(argument) == "" {
			return errors.New("executor hold command contains an empty argument")
		}
	}
	return nil
}

func (c Config) exposedProfiles() map[string]struct{} {
	exposed := make(map[string]struct{}, len(c.GitHub.ScaleSets))
	for _, scaleSet := range c.GitHub.ScaleSets {
		exposed[scaleSet.Profile] = struct{}{}
	}
	for _, scope := range c.GitHub.Scopes {
		for _, scaleSet := range scope.ScaleSets {
			exposed[scaleSet.Profile] = struct{}{}
		}
	}
	return exposed
}

// ValidateAuthority adds requirements for making GitHub or Tart mutations.
// Base validation intentionally remains usable during observe-only migration.
func (c Config) ValidateAuthority() error {
	if err := c.Validate(); err != nil {
		return err
	}
	for _, profile := range c.Linux.Profiles {
		if profile.DiskGiB <= 0 {
			return fmt.Errorf("linux profile %s requires a positive disk floor in authority mode", profile.ID)
		}
	}
	if c.GitHub.multiScopeConfigured() {
		if c.GitHub.legacyConfigured() {
			return errors.New("legacy and multi-scope GitHub authority configuration cannot be mixed")
		}
		return c.validateMultiScopeAuthority()
	}
	return c.validateLegacyAuthority()
}

func (c Config) validateLegacyAuthority() error {
	if c.GitHub.ConfigURL == "" || c.GitHub.Owner == "" || c.GitHub.ClientID == "" || c.GitHub.InstallationID <= 0 ||
		c.GitHub.KeychainService == "" || c.GitHub.KeychainAccount == "" {
		return errors.New("complete GitHub App and Keychain configuration is required")
	}
	profiles := make(map[string]struct{}, len(c.Linux.Profiles)+2)
	capacities := c.authorityProfileCapacities()
	targetCapacity := 0
	for _, target := range c.Targets {
		targetCapacity += target.MaxActive
	}
	for _, profile := range c.Linux.Profiles {
		profiles[profile.ID] = struct{}{}
	}
	if c.MacOS.Enabled {
		profiles[c.MacOS.Builder.ID] = struct{}{}
		profiles[c.MacOS.Compact.ID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(c.GitHub.ScaleSets))
	for _, scaleSet := range c.GitHub.ScaleSets {
		_, known := profiles[scaleSet.Profile]
		runtimeCapacity := min(capacities[scaleSet.Profile], targetCapacity)
		if !known || scaleSet.ID <= 0 {
			return fmt.Errorf("invalid scale set for profile %q", scaleSet.Profile)
		}
		if c.GitHub.CanonicalJobInventory && scaleSet.MaxCapacity != runtimeCapacity {
			return fmt.Errorf("scale set for profile %q requires truthful capacity: maxCapacity=%d, runtime capacity=%d",
				scaleSet.Profile, scaleSet.MaxCapacity, runtimeCapacity)
		}
		if !c.GitHub.CanonicalJobInventory && scaleSet.MaxCapacity <= runtimeCapacity {
			return fmt.Errorf("scale set for profile %q requires queue lookahead until canonicalJobInventory is enabled: maxCapacity=%d, runtime capacity=%d",
				scaleSet.Profile, scaleSet.MaxCapacity, runtimeCapacity)
		}
		if _, duplicate := seen[scaleSet.Profile]; duplicate {
			return fmt.Errorf("duplicate scale set profile %q", scaleSet.Profile)
		}
		seen[scaleSet.Profile] = struct{}{}
	}
	if len(seen) != len(profiles) {
		return errors.New("every enabled profile requires one scale set")
	}
	return nil
}

// DefaultParkedScaleSetAuditInterval is the cadence an unconfigured node audits
// at. It is minutes rather than seconds because the condition it looks for — a
// scale set GitHub is holding jobs for that nobody polls — lasted 4.5 hours in
// the incident it exists for, and detecting it two minutes sooner is worth
// nothing beside the admin-API budget a faster cadence would spend.
const DefaultParkedScaleSetAuditInterval = 15 * time.Minute

// ParkedScaleSetAuditInterval is the cadence this node audits parked scale sets
// at. Zero means the operator turned the audit off; absence means they said
// nothing, which is the default cadence and not silence.
// validateMembership refuses a mode nobody defined and a watchdog with no
// evidence: the ladder advances only on the scale-set audit's verdict, so a
// node that disabled the audit would run a watchdog that can never act -- the
// green no-op the three questions warn against.
func (c Config) validateMembership() error {
	if _, err := membership.ParseMode(string(c.Membership)); err != nil {
		return err
	}
	if !c.Membership.Enabled() {
		return nil
	}
	if c.GitHub.ParkedScaleSetAuditInterval() <= 0 {
		return errors.New("membership requires the scale-set audit: github.parkedScaleSetAuditMinutes must be positive")
	}
	if len(c.GitHub.Scopes) == 0 {
		return errors.New("membership requires scoped scale sets (github.scopes): the scale-set audit reads only scopes")
	}
	return nil
}

func (g GitHub) ParkedScaleSetAuditInterval() time.Duration {
	if g.ParkedScaleSetAuditMinutes == nil {
		return DefaultParkedScaleSetAuditInterval
	}
	if *g.ParkedScaleSetAuditMinutes <= 0 {
		return 0
	}
	return time.Duration(*g.ParkedScaleSetAuditMinutes) * time.Minute
}

func (g GitHub) multiScopeConfigured() bool {
	return g.SessionOwner != "" || g.App != (GitHubApp{}) || len(g.Installations) > 0 || len(g.Scopes) > 0
}

func (g GitHub) legacyConfigured() bool {
	return g.ConfigURL != "" || g.Owner != "" || g.ClientID != "" || g.InstallationID != 0 ||
		g.KeychainService != "" || g.KeychainAccount != "" || len(g.ScaleSets) > 0
}

func (c Config) validateMultiScopeAuthority() error {
	github := c.GitHub
	if strings.TrimSpace(github.SessionOwner) == "" || strings.TrimSpace(github.App.ClientID) == "" ||
		!github.App.hasCredentialSource() {
		return errors.New("complete multi-scope GitHub App, session owner, and private-key credential configuration is required")
	}
	if len(github.Installations) == 0 || len(github.Scopes) == 0 {
		return errors.New("multi-scope GitHub authority requires installations and scopes")
	}

	installations := make(map[string]struct{}, len(github.Installations))
	installationIDs := make(map[int64]struct{}, len(github.Installations))
	for _, installation := range github.Installations {
		key := folded(installation.Name)
		if key == "" || installation.InstallationID <= 0 {
			return fmt.Errorf("invalid GitHub installation %q", installation.Name)
		}
		if _, exists := installations[key]; exists {
			return fmt.Errorf("duplicate GitHub installation name %q", installation.Name)
		}
		if _, exists := installationIDs[installation.InstallationID]; exists {
			return fmt.Errorf("duplicate GitHub installation ID %d", installation.InstallationID)
		}
		installations[key] = struct{}{}
		installationIDs[installation.InstallationID] = struct{}{}
	}

	labelSets := c.ProfileLabelSets()
	capacities := c.authorityProfileCapacities()
	targets := make(map[string]string, len(c.Targets))
	targetCapacities := make(map[string]int, len(c.Targets))
	for _, target := range c.Targets {
		targets[folded(target.Slug)] = target.Slug
		targetCapacities[folded(target.Slug)] = target.MaxActive
	}
	assignedTargets := make(map[string]string, len(targets))
	scopeNames := make(map[string]struct{}, len(github.Scopes))
	scopeURLs := make(map[string]struct{}, len(github.Scopes))
	for _, scope := range github.Scopes {
		scopeName := folded(scope.Name)
		if scopeName == "" {
			return errors.New("GitHub scope name is required")
		}
		if _, exists := scopeNames[scopeName]; exists {
			return fmt.Errorf("duplicate GitHub scope name %q", scope.Name)
		}
		scopeNames[scopeName] = struct{}{}
		if _, exists := installations[folded(scope.Installation)]; !exists {
			return fmt.Errorf("GitHub scope %q references unknown installation %q", scope.Name, scope.Installation)
		}

		parsed, urlKey, err := parseScopeURL(scope)
		if err != nil {
			return fmt.Errorf("invalid GitHub scope %q: %w", scope.Name, err)
		}
		if _, exists := scopeURLs[urlKey]; exists {
			return fmt.Errorf("duplicate GitHub scope URL %q", scope.ConfigURL)
		}
		scopeURLs[urlKey] = struct{}{}
		if err := validateScopeTargets(scope, parsed, targets, assignedTargets); err != nil {
			return err
		}
		if err := validateScopeScaleSets(scope, labelSets, capacities, targetCapacities, github.CanonicalJobInventory); err != nil {
			return err
		}
	}
	for _, target := range c.Targets {
		if _, exists := assignedTargets[folded(target.Slug)]; !exists {
			return fmt.Errorf("target %q has no GitHub registration scope", target.Slug)
		}
	}
	return nil
}

func (a GitHubApp) hasCredentialSource() bool {
	if strings.TrimSpace(a.PrivateKeyFile) != "" {
		return true
	}
	return strings.TrimSpace(a.KeychainService) != "" && strings.TrimSpace(a.KeychainAccount) != ""
}

// fillableSlots is the most guests the node's declared envelope can hold at
// once: the Linux cap narrowed by the host budget, filled with the Linux profile
// that packs the most guests into it. It is the resource-derived half of the slot
// ceiling (ADR 0077). A slot beyond it is one no guest can ever occupy, which is
// capacity the node would advertise and could not serve (ADR 0015).
//
// macOS profiles are not counted: Apple's Virtualization framework runs at most
// two macOS guests and `maxActive` bounds each profile, so they never need more
// than the four slots every node may declare. Disk is not a term either: a
// guest's disk is a sparse floor, not a reservation (ADR 0006), and the host's
// free-disk floor is checked fresh at every admission instead.
func (c Config) fillableSlots() int {
	envelope := c.Linux.Capacity
	if c.HostBudget.CPU > 0 {
		envelope.CPU = min(envelope.CPU, c.HostBudget.CPU)
	}
	if c.HostBudget.MemoryMiB > 0 {
		envelope.MemoryMiB = min(envelope.MemoryMiB, c.HostBudget.MemoryMiB)
	}
	fillable := 0
	for _, raw := range c.Linux.Profiles {
		profile := raw.normalized()
		if profile.Resources.CPU <= 0 || profile.Resources.MemoryMiB <= 0 {
			continue
		}
		fillable = max(fillable, min(envelope.CPU/profile.Resources.CPU, envelope.MemoryMiB/profile.Resources.MemoryMiB))
	}
	return fillable
}

func (c Config) authorityProfileCapacities() map[string]int {
	capacities := make(map[string]int, len(c.Linux.Profiles)+2)
	for _, profile := range c.Linux.Profiles {
		limit := c.Linux.MaxInstances
		limit = min(limit, c.Linux.Capacity.CPU/profile.Resources.CPU)
		limit = min(limit, c.Linux.Capacity.MemoryMiB/profile.Resources.MemoryMiB)
		capacities[profile.ID] = c.budgetedCapacity(limit, profile)
	}
	if c.MacOS.Enabled {
		capacities[c.MacOS.Builder.ID] = c.budgetedCapacity(c.MacOS.Builder.MaxActive, c.MacOS.Builder)
		capacities[c.MacOS.Compact.ID] = c.budgetedCapacity(c.MacOS.Compact.MaxActive, c.MacOS.Compact)
	}
	return capacities
}

// budgetedCapacity keeps ADR 0015's truthful-capacity promise on a budgeted
// node. A scale set advertising slots the envelope can never hold is advertising
// capacity this node cannot serve, and under canonicalJobInventory that number
// is what GitHub is told. An unset budget leaves the figure exactly as it was.
func (c Config) budgetedCapacity(limit int, raw Profile) int {
	if c.HostBudget == (Resources{}) {
		return limit
	}
	profile := raw.normalized()
	return min(limit, c.HostBudget.CPU/profile.Resources.CPU, c.HostBudget.MemoryMiB/profile.Resources.MemoryMiB)
}

// ScopeURLKey is the one spelling-insensitive identity of a GitHub configUrl:
// two URLs with the same key name the same GitHub scope. It refuses anything
// that is not an absolute HTTPS URL naming one organization or one
// owner/repository, which is every configUrl a scope may carry.
func ScopeURLKey(raw string) (string, error) {
	parsed, err := parseConfigURL(raw)
	if err != nil {
		return "", err
	}
	parts := pathParts(parsed.Path)
	if len(parts) != 1 && len(parts) != 2 || slices.Contains(parts, "") {
		return "", errors.New("configUrl must identify one organization or one owner/repository")
	}
	return scopeURLKey(parsed, parts), nil
}

func parseConfigURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("configUrl must be an absolute HTTPS URL without credentials, query, or fragment")
	}
	return parsed, nil
}

func scopeURLKey(parsed *url.URL, parts []string) string {
	host := parsed.Host
	// An explicit default port names the same host: https://github.com:443/x is
	// https://github.com/x.
	if parsed.Port() == "443" {
		host = parsed.Hostname()
	}
	return strings.ToLower(parsed.Scheme + "://" + host + "/" + strings.Join(parts, "/"))
}

// ScopeURLIsRepository reports whether a key from ScopeURLKey names one
// owner/repository rather than an organization.
func ScopeURLIsRepository(key string) bool {
	parsed, err := url.Parse(key)
	return err == nil && len(pathParts(parsed.Path)) == 2
}

func parseScopeURL(scope GitHubScope) (*url.URL, string, error) {
	parsed, err := parseConfigURL(scope.ConfigURL)
	if err != nil {
		return nil, "", err
	}
	parts := pathParts(parsed.Path)
	switch scope.Kind {
	case ScopeRepository:
		if len(parts) != 2 {
			return nil, "", errors.New("repository scope configUrl must identify owner/repository")
		}
		if scope.RunnerGroup != "" && !strings.EqualFold(scope.RunnerGroup, "default") {
			return nil, "", errors.New("repository scope supports only the default runner group")
		}
	case ScopeOrganization:
		if len(parts) != 1 {
			return nil, "", errors.New("organization scope configUrl must identify one organization")
		}
	default:
		return nil, "", fmt.Errorf("unsupported scope kind %q", scope.Kind)
	}
	return parsed, scopeURLKey(parsed, parts), nil
}

func validateScopeTargets(scope GitHubScope, parsed *url.URL, targets, assigned map[string]string) error {
	if len(scope.Targets) == 0 {
		return fmt.Errorf("GitHub scope %q must own at least one target", scope.Name)
	}
	parts := pathParts(parsed.Path)
	if scope.Kind == ScopeRepository && len(scope.Targets) != 1 {
		return fmt.Errorf("repository scope %q must own exactly one target", scope.Name)
	}
	for _, target := range scope.Targets {
		key := folded(target)
		canonical, exists := targets[key]
		if !exists {
			return fmt.Errorf("GitHub scope %q owns unknown target %q", scope.Name, target)
		}
		if owner, exists := assigned[key]; exists {
			return fmt.Errorf("target %q is owned by both GitHub scopes %q and %q", canonical, owner, scope.Name)
		}
		switch scope.Kind {
		case ScopeRepository:
			if !strings.EqualFold(strings.Join(parts, "/"), canonical) {
				return fmt.Errorf("repository scope %q URL does not match target %q", scope.Name, canonical)
			}
		case ScopeOrganization:
			owner, _, _ := strings.Cut(canonical, "/")
			if !strings.EqualFold(parts[0], owner) {
				return fmt.Errorf("organization scope %q cannot own target %q", scope.Name, canonical)
			}
		}
		assigned[key] = scope.Name
	}
	return nil
}

// validateScopeScaleSets checks one scope's opt-in list. A scope exposes the
// variants it lists and no others: requiring every enabled profile in every
// scope multiplied scale sets, sessions, and GitHub traffic by the size of the
// variant matrix for no operator benefit (ADR 0032). What still binds is that
// each listed variant exists, appears once, and carries labels that resolve to
// it, and that a scope exposes at least one variant — a scope with no scale set
// can never receive work.
func validateScopeScaleSets(scope GitHubScope, labelSets map[string]LabelSet, capacities, targetCapacities map[string]int,
	canonicalJobInventory bool) error {
	seenProfiles := make(map[string]struct{}, len(scope.ScaleSets))
	seenNames := make(map[string]struct{}, len(scope.ScaleSets))
	scopeCapacity := 0
	for _, target := range scope.Targets {
		scopeCapacity += targetCapacities[folded(target)]
	}
	for _, scaleSet := range scope.ScaleSets {
		_, known := labelSets[scaleSet.Profile]
		if !known || strings.TrimSpace(scaleSet.Name) == "" || scaleSet.ID < 0 || scaleSet.MaxCapacity <= 0 {
			return fmt.Errorf("invalid scale set for profile %q in GitHub scope %q", scaleSet.Profile, scope.Name)
		}
		runtimeCapacity := min(capacities[scaleSet.Profile], scopeCapacity)
		if canonicalJobInventory && scaleSet.MaxCapacity != runtimeCapacity {
			return fmt.Errorf("scale set %q in GitHub scope %q requires truthful capacity: maxCapacity=%d, runtime capacity=%d",
				scaleSet.Name, scope.Name, scaleSet.MaxCapacity, runtimeCapacity)
		}
		if !canonicalJobInventory && scaleSet.MaxCapacity <= runtimeCapacity {
			return fmt.Errorf("scale set %q in GitHub scope %q requires queue lookahead until canonicalJobInventory is enabled: maxCapacity=%d, runtime capacity=%d",
				scaleSet.Name, scope.Name, scaleSet.MaxCapacity, runtimeCapacity)
		}
		// ADR 0034's shared-label amendment states this as a precondition, not a
		// recommendation: GitHub splits a shared queue by each set's advertised
		// capacity, so two nodes both inflating that number for lookahead would
		// have GitHub split by fiction. Truthful capacity is what makes the split
		// mean anything, and it arrives with the inventory flag.
		if scaleSet.SharedLabels && !canonicalJobInventory {
			return fmt.Errorf("scale set %q in GitHub scope %q declares sharedLabels, which requires canonicalJobInventory and truthful capacity",
				scaleSet.Name, scope.Name)
		}
		if _, duplicate := seenProfiles[scaleSet.Profile]; duplicate {
			return fmt.Errorf("duplicate scale set profile %q in GitHub scope %q", scaleSet.Profile, scope.Name)
		}
		name := folded(scaleSet.Name)
		if _, duplicate := seenNames[name]; duplicate {
			return fmt.Errorf("duplicate scale set name %q in GitHub scope %q", scaleSet.Name, scope.Name)
		}
		if err := validateScaleSetLabels(scope.Name, scaleSet, labelSets); err != nil {
			return err
		}
		seenProfiles[scaleSet.Profile] = struct{}{}
		seenNames[name] = struct{}{}
	}
	if len(seenProfiles) == 0 {
		return fmt.Errorf("GitHub scope %q must expose at least one profile scale set", scope.Name)
	}
	return nil
}

// validateScaleSetLabels proves a scale set is reachable and unambiguous. It
// must advertise self-hosted and at least one name of its own profile — the
// canonical resource label or any alias, so a file written before ADR 0032
// still passes — and it must never advertise another profile's canonical label,
// which would route that shape's work to the wrong vector.
func validateScaleSetLabels(scopeName string, scaleSet ScaleSet, labelSets map[string]LabelSet) error {
	set := labelSets[scaleSet.Profile]
	seen := make(map[string]struct{}, len(scaleSet.Labels))
	hasSelfHosted, hasRoute := false, false
	for _, label := range scaleSet.Labels {
		key := folded(label)
		if key == "" {
			return fmt.Errorf("scale set %q in GitHub scope %q has an empty label", scaleSet.Name, scopeName)
		}
		if _, duplicate := seen[key]; duplicate {
			return fmt.Errorf("scale set %q in GitHub scope %q has duplicate label %q", scaleSet.Name, scopeName, label)
		}
		if err := checkForeignCanonicalLabel(scopeName, scaleSet, labelSets, label); err != nil {
			return err
		}
		seen[key] = struct{}{}
		hasSelfHosted = hasSelfHosted || key == "self-hosted"
		hasRoute = hasRoute || set.Contains(label)
	}
	if !hasSelfHosted || !hasRoute {
		return fmt.Errorf("scale set %q in GitHub scope %q requires self-hosted and a label of profile %q (canonical %q)",
			scaleSet.Name, scopeName, scaleSet.Profile, set.Canonical)
	}
	return nil
}

func checkForeignCanonicalLabel(scopeName string, scaleSet ScaleSet, labelSets map[string]LabelSet, label string) error {
	for id, other := range labelSets {
		if id != scaleSet.Profile && strings.EqualFold(label, other.Canonical) {
			return fmt.Errorf("scale set %q in GitHub scope %q advertises %q, the canonical label of profile %s",
				scaleSet.Name, scopeName, label, id)
		}
	}
	return nil
}

func pathParts(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func folded(value string) string { return strings.ToLower(strings.TrimSpace(value)) }
