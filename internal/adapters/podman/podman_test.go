package podman

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

var testOwnership = operations.Ownership{ControllerID: "node-b", ResourceID: "trf-small-1", OperationID: "op-7"}

const rootlessInfo = `{"host":{"security":{"rootless":true}}}`

// fakePodman is a container host with no containers in it: it answers the
// verbs this adapter shells, remembers every argument vector it was given, and
// can be told to fail one verb, to succeed at one without changing anything (the
// silent no-op that a real runtime produces under load), or to become unreadable
// the moment a verb fails (the lost response).
type fakePodman struct {
	mu         sync.Mutex
	containers map[string]string
	images     map[string]string
	labels     map[string]map[string]string
	argv       [][]string
	fail       map[string]error
	inert      map[string]bool
	psOutput   []byte
	psError    error
	onFailure  func(*fakePodman)
	info       string
	infoError  error
	// inspected is a container's state and the directory with its own files.
	inspected string
	// deadlines is the last deadline each verb ran under; zero is none.
	deadlines map[string]time.Time
}

func newFakePodman() *fakePodman {
	return &fakePodman{containers: map[string]string{}, images: map[string]string{},
		labels: map[string]map[string]string{}, fail: map[string]error{}, inert: map[string]bool{}, info: rootlessInfo,
		deadlines: map[string]time.Time{}}
}

// with puts one container on the host in the given podman state, labelled as
// though this test's operation had created it.
func (f *fakePodman) with(name, state string) *fakePodman {
	f.foreign(name, state)
	f.labels[name] = map[string]string{"trf.operation": testOwnership.OperationID}
	return f
}

// foreign puts a container on the host that the fleet did not create: same name,
// no ownership label. It is the collision Create must never adopt.
func (f *fakePodman) foreign(name, state string) *fakePodman {
	f.containers[name] = state
	f.images[name] = "ghcr.io/example/runner:1"
	f.labels[name] = map[string]string{}
	return f
}

func (f *fakePodman) Run(ctx context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err // no process starts once its deadline has passed
	}
	f.argv = append(f.argv, append([]string(nil), args...))
	verb := args[0]
	f.deadlines[verb], _ = ctx.Deadline()
	if verb == "info" {
		return []byte(f.info), f.infoError
	}
	if verb == "ps" {
		if f.psError != nil {
			return nil, f.psError
		}
		if f.psOutput != nil {
			return f.psOutput, nil
		}
		return f.listing(), nil
	}
	if err := f.fail[verb]; err != nil {
		if f.onFailure != nil {
			f.onFailure(f)
		}
		return []byte(err.Error()), err
	}
	if verb == "container" {
		return []byte(f.inspected + "\n"), nil
	}
	if !f.inert[verb] {
		f.apply(verb, args)
	}
	return nil, nil
}

// apply is the whole state machine of a container host: create makes one, start
// and stop move it, rm removes it.
func (f *fakePodman) apply(verb string, args []string) {
	name := args[len(args)-1]
	switch verb {
	case "create":
		name = args[2]
		f.containers[name] = "created"
		f.images[name] = args[len(args)-len(defaultHoldCommand)-1]
		f.labels[name] = map[string]string{}
		for index, arg := range args {
			if arg == "--label" {
				key, value, _ := strings.Cut(args[index+1], "=")
				f.labels[name][key] = value
			}
		}
	case "start":
		f.containers[name] = "running"
	case "stop":
		f.containers[name] = "exited"
	case "rm":
		delete(f.containers, name)
		delete(f.labels, name)
	}
}

func (f *fakePodman) listing() []byte {
	names := make([]string, 0, len(f.containers))
	for name := range f.containers {
		names = append(names, name)
	}
	sort.Strings(names)
	rows := make([]container, 0, len(names))
	for _, name := range names {
		rows = append(rows, container{Names: []string{name}, Image: f.images[name],
			State: f.containers[name], Labels: f.labels[name]})
	}
	encoded, _ := json.Marshal(rows)
	return encoded
}

func (f *fakePodman) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	lines := make([]string, 0, len(f.argv))
	for _, args := range f.argv {
		lines = append(lines, strings.Join(args, " "))
	}
	return lines
}

func (f *fakePodman) state(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.containers[name]
}

// memoryOwnership is the durable ownership registry, in memory.
type memoryOwnership struct {
	records map[string]operations.Ownership
	putErr  error
	getErr  error
}

func ownedBy(name string, ownership operations.Ownership) *memoryOwnership {
	return &memoryOwnership{records: map[string]operations.Ownership{name: ownership}}
}

// PutOwnership mirrors sqlite.Store: an existing record for another owner is a
// conflict, never an overwrite.
func (m *memoryOwnership) PutOwnership(_ context.Context, name string, ownership operations.Ownership) error {
	if m.putErr != nil {
		return m.putErr
	}
	if current, exists := m.records[name]; exists && current != ownership {
		return operations.ErrConflict
	}
	m.records[name] = ownership
	return nil
}

func (m *memoryOwnership) Ownership(_ context.Context, name string) (operations.Ownership, error) {
	if m.getErr != nil {
		return operations.Ownership{}, m.getErr
	}
	record, ok := m.records[name]
	if !ok {
		return operations.Ownership{}, operations.ErrNotFound
	}
	return record, nil
}

type fakeConfirmation struct {
	answers []operations.DeletionConfirmation
	errs    []error
	calls   int
}

func (f *fakeConfirmation) ConfirmDeletion(context.Context, string) (operations.DeletionConfirmation, error) {
	index := f.calls
	f.calls++
	if index < len(f.errs) && f.errs[index] != nil {
		return operations.DeletionConfirmation{}, f.errs[index]
	}
	if index >= len(f.answers) {
		index = len(f.answers) - 1
	}
	return f.answers[index], nil
}

func safeConfirmations() *fakeConfirmation {
	safe := operations.DeletionConfirmation{Fresh: true, RunnerInactive: true, JobsInactive: true, ObservedAt: fixedNow()}
	return &fakeConfirmation{answers: []operations.DeletionConfirmation{safe, safe}}
}

func fixedNow() time.Time { return time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC) }

// adapterFor builds a production-shaped adapter over a fake host. Every test
// starts here so a default that changes is a test that changes with it.
func adapterFor(host *fakePodman, registry *memoryOwnership) *Adapter {
	return &Adapter{Runner: host, Ownership: registry, Confirmation: safeConfirmations(),
		Image: "ghcr.io/example/runner:1", Now: fixedNow, VectorViewSource: daemonOOMScoreAdj("200\n")}
}

func spec(name string) executor.InstanceSpec {
	return executor.InstanceSpec{Name: name, Image: "ghcr.io/example/runner:1", CPU: 2, MemoryMB: 4096,
		DiskGB: 50, Ownership: testOwnership}
}

// ---------------------------------------------------------------------------
// Health
// ---------------------------------------------------------------------------

func TestHealthyRefusesAContainerRuntimeThatCannotBeTrusted(t *testing.T) {
	commandFailure := errors.New("podman: command not found")
	for _, testCase := range []struct {
		name      string
		info      string
		infoError error
		wantKind  ErrorKind
		wantOK    bool
	}{
		{name: "rootless podman is healthy", info: rootlessInfo, wantOK: true},
		{name: "absent podman is unhealthy", infoError: commandFailure, wantKind: ErrorUnhealthy},
		{name: "unreadable info is unhealthy", info: "not json", wantKind: ErrorUnhealthy},
		{name: "rootful podman is refused", info: `{"host":{"security":{"rootless":false}}}`, wantKind: ErrorUnhealthy},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := newFakePodman()
			host.info, host.infoError = testCase.info, testCase.infoError
			err := adapterFor(host, &memoryOwnership{records: map[string]operations.Ownership{}}).Healthy(context.Background())
			if testCase.wantOK {
				if err != nil {
					t.Fatalf("Healthy() = %v, want nil", err)
				}
				return
			}
			var adapterError *Error
			if !errors.As(err, &adapterError) || adapterError.Kind != testCase.wantKind {
				t.Fatalf("Healthy() = %v, want kind %s", err, testCase.wantKind)
			}
		})
	}
}

func TestStorageRootIsWherePodmanKeepsItsContainers(t *testing.T) {
	const named = `{"host":{"security":{"rootless":true}},"store":{"graphRoot":"/srv/containers/storage"}}`
	for name, test := range map[string]struct {
		info string
		fail error
		want string
	}{
		"named":       {info: named, want: "/srv/containers/storage"},
		"not named":   {info: rootlessInfo},
		"not a path":  {info: `{"store":{"graphRoot":"storage"}}`},
		"unreadable":  {info: "not json"},
		"info failed": {info: named, fail: errors.New("podman: exit status 125")},
	} {
		t.Run(name, func(t *testing.T) {
			host := newFakePodman()
			host.info, host.infoError = test.info, test.fail
			root, err := adapterFor(host, &memoryOwnership{records: map[string]operations.Ownership{}}).StorageRoot(context.Background())
			if root != test.want || (err == nil) != (test.want != "") {
				t.Fatalf("StorageRoot() = %q, %v", root, err)
			}
		})
	}
}

// TestHealthyProbesOnceAndRetriesAfterAFailure pins the caching rule: a healthy
// runtime is asked once for the life of the daemon, and an unhealthy one is
// asked again, because podman that comes back must be picked up without a
// restart.
func TestHealthyProbesOnceAndRetriesAfterAFailure(t *testing.T) {
	host := newFakePodman()
	host.infoError = errors.New("no such file")
	adapter := adapterFor(host, &memoryOwnership{records: map[string]operations.Ownership{}})
	if err := adapter.Healthy(context.Background()); err == nil {
		t.Fatal("an absent podman reported healthy")
	}
	if err := adapter.Healthy(context.Background()); err == nil {
		t.Fatal("a failed probe was cached")
	}
	host.infoError = nil
	for range 3 {
		if err := adapter.Healthy(context.Background()); err != nil {
			t.Fatalf("Healthy() = %v", err)
		}
	}
	if got := len(host.commands()); got != 3 {
		t.Fatalf("podman info ran %d times, want 3 (two failures and one cached success)", got)
	}
}

// ---------------------------------------------------------------------------
// Create
// ---------------------------------------------------------------------------

// vectorEnv is what the executor states to every container about the vector it
// was charged (issues #291, #296). It is spelled out once here so the golden
// vectors below stay readable, and so a change to it has to be made on purpose.
const vectorEnv = "--env TRF_CPUS=2 --env TRF_MEMORY_MB=4096 --env GOMAXPROCS=2 " +
	"--env JAVA_TOOL_OPTIONS=-XX:MaxRAM=4096m -XX:ActiveProcessorCount=2 "

// jobOOMEnv is the OOM-killer adjustment the runner gives a job's steps
// (issue #546), spelled out once for the golden vectors below.
const jobOOMEnv = "--env PIPELINE_JOB_OOMSCOREADJ=200 "

// TestCreateBuildsTheWholeContainerSpecificationInOneVector is the audit: every
// capability a job's container has is on this line, so a grant that appears
// without a decision record fails a test.
func TestCreateBuildsTheWholeContainerSpecificationInOneVector(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		instance string
		kvm      []string
		gpu      []string
		hold     []string
		want     string
	}{
		{
			name: "an ordinary profile gets no device", instance: "trf-small-abc",
			kvm: []string{"trf-android-"},
			want: "create --name trf-small-abc --cpus 2 --memory 4096m --memory-swap 4096m --shm-size 1024m --restart no --init " +
				jobOOMEnv + vectorEnv +
				"--label trf.controller=node-b --label trf.resource=trf-small-1 --label trf.operation=op-7 " +
				"ghcr.io/example/runner:1 sleep infinity",
		},
		{
			name: "the android profile gets /dev/kvm", instance: "trf-android-abc",
			kvm: []string{"trf-android-"},
			want: "create --name trf-android-abc --cpus 2 --memory 4096m --memory-swap 4096m --shm-size 1024m --restart no --init " +
				jobOOMEnv + vectorEnv +
				"--label trf.controller=node-b --label trf.resource=trf-small-1 --label trf.operation=op-7 " +
				"--device /dev/kvm ghcr.io/example/runner:1 sleep infinity",
		},
		{
			name: "the browser profile gets the graphics device and nothing else", instance: "trf-linux-gpu-abc",
			kvm: []string{"trf-android-"}, gpu: []string{"trf-linux-gpu-"},
			want: "create --name trf-linux-gpu-abc --cpus 2 --memory 4096m --memory-swap 4096m --shm-size 1024m --restart no --init " +
				jobOOMEnv + vectorEnv +
				"--label trf.controller=node-b --label trf.resource=trf-small-1 --label trf.operation=op-7 " +
				"--device /dev/dri/renderD128 ghcr.io/example/runner:1 sleep infinity",
		},
		{
			name: "a name without a profile gets nothing", instance: "small",
			kvm: []string{""}, gpu: []string{""},
			want: "create --name small --cpus 2 --memory 4096m --memory-swap 4096m --shm-size 1024m --restart no --init " +
				jobOOMEnv + vectorEnv +
				"--label trf.controller=node-b --label trf.resource=trf-small-1 --label trf.operation=op-7 " +
				"ghcr.io/example/runner:1 sleep infinity",
		},
		{
			// `linux-4x8` and `linux-4x8-web` are two profiles, and a grant to the
			// first is not one to the second.
			name: "a profile gets no grant of one whose name it extends", instance: "trf-android-web-abc",
			kvm: []string{"trf-android-"}, gpu: []string{"trf-android-"},
			want: "create --name trf-android-web-abc --cpus 2 --memory 4096m --memory-swap 4096m --shm-size 1024m --restart no --init " +
				jobOOMEnv + vectorEnv +
				"--label trf.controller=node-b --label trf.resource=trf-small-1 --label trf.operation=op-7 " +
				"ghcr.io/example/runner:1 sleep infinity",
		},
		{
			name: "a configured hold command replaces the default", instance: "trf-small-abc",
			hold: []string{"/usr/bin/tail", "-f", "/dev/null"},
			want: "create --name trf-small-abc --cpus 2 --memory 4096m --memory-swap 4096m --shm-size 1024m --restart no --init " +
				jobOOMEnv + vectorEnv +
				"--label trf.controller=node-b --label trf.resource=trf-small-1 --label trf.operation=op-7 " +
				"ghcr.io/example/runner:1 /usr/bin/tail -f /dev/null",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := newFakePodman()
			adapter := adapterFor(host, &memoryOwnership{records: map[string]operations.Ownership{}})
			adapter.KVMInstancePrefixes, adapter.GPUInstancePrefixes, adapter.HoldCommand = testCase.kvm, testCase.gpu, testCase.hold
			if err := adapter.Create(context.Background(), spec(testCase.instance)); err != nil {
				t.Fatalf("Create() = %v", err)
			}
			commands := host.commands()
			if got := commands[len(commands)-1]; got != testCase.want {
				t.Fatalf("create vector =\n%s\nwant\n%s", got, testCase.want)
			}
			if host.state(testCase.instance) != "created" {
				t.Fatalf("container state = %q, want created", host.state(testCase.instance))
			}
		})
	}
}

// TestCreateSizesSharedMemoryFromTheVectorItWasCharged pins the /dev/shm rule.
// Podman's default is 64 MB, which is below what a Chromium-based test suite
// needs to start a renderer: issue #284 is a Playwright chromium shard dying
// with `Protocol error (Runtime.callFunctionOn): Internal server error` on node
// B while the same job is green on a hosted runner. The size is a quarter of
// the profile's own memory, so the shape a workflow asked for by name is the
// only thing that decides it, and never below the default it replaces — a
// container whose /dev/shm is zero bytes would be worse off than one this
// adapter never sized at all.
func TestCreateSizesSharedMemoryFromTheVectorItWasCharged(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		memoryMB int
		want     string
	}{
		{name: "linux-1x2", memoryMB: 2048, want: "--shm-size 512m"},
		{name: "linux-2x4", memoryMB: 4096, want: "--shm-size 1024m"},
		{name: "linux-4x8", memoryMB: 8192, want: "--shm-size 2048m"},
		{name: "linux-8x16", memoryMB: 16384, want: "--shm-size 4096m"},
		{name: "a vector too small to have a quarter keeps podman's default", memoryMB: 1, want: "--shm-size 64m"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := newFakePodman()
			adapter := adapterFor(host, &memoryOwnership{records: map[string]operations.Ownership{}})
			instance := spec("trf-small-abc")
			instance.MemoryMB = testCase.memoryMB
			if err := adapter.Create(context.Background(), instance); err != nil {
				t.Fatalf("Create() = %v", err)
			}
			commands := host.commands()
			created := commands[len(commands)-1]
			if !strings.Contains(created, testCase.want) {
				t.Fatalf("create vector =\n%s\nwant it to contain %q", created, testCase.want)
			}
		})
	}
}

func TestCreateRefusesARequestItCannotHonour(t *testing.T) {
	for _, testCase := range []struct {
		name string
		spec executor.InstanceSpec
	}{
		{name: "invalid instance name", spec: executor.InstanceSpec{Name: "has space", Image: "img", CPU: 1, MemoryMB: 1, Ownership: testOwnership}},
		{name: "empty image", spec: executor.InstanceSpec{Name: "trf-small-1", CPU: 1, MemoryMB: 1, Ownership: testOwnership}},
		{name: "image that reads as an option", spec: executor.InstanceSpec{Name: "trf-small-1", Image: "--rm", CPU: 1, MemoryMB: 1, Ownership: testOwnership}},
		{name: "unowned request", spec: executor.InstanceSpec{Name: "trf-small-1", Image: "img", CPU: 1, MemoryMB: 1}},
		{name: "no cpu", spec: executor.InstanceSpec{Name: "trf-small-1", Image: "img", MemoryMB: 1, Ownership: testOwnership}},
		{name: "no memory", spec: executor.InstanceSpec{Name: "trf-small-1", Image: "img", CPU: 1, Ownership: testOwnership}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := newFakePodman()
			err := adapterFor(host, &memoryOwnership{records: map[string]operations.Ownership{}}).Create(context.Background(), testCase.spec)
			if !errors.Is(err, operations.ErrInvalid) {
				t.Fatalf("Create() = %v, want ErrInvalid", err)
			}
			if len(host.commands()) != 0 {
				t.Fatalf("an invalid request reached podman: %v", host.commands())
			}
		})
	}
}

func TestCreateSurvivesEveryWayOneCanFail(t *testing.T) {
	createFailed := errors.New("Error: creating container storage: name is already in use")
	unreadable := errors.New("Error: cannot connect to podman")
	for _, testCase := range []struct {
		name      string
		host      func() *fakePodman
		registry  func() *memoryOwnership
		wantErr   bool
		wantKind  ErrorKind
		wantState string
	}{
		{
			name: "an unhealthy runtime never creates anything",
			host: func() *fakePodman {
				host := newFakePodman()
				host.infoError = errors.New("no such file or directory")
				return host
			},
			wantErr: true, wantKind: ErrorUnhealthy,
		},
		{
			name: "a durable ownership write that fails stops the create",
			host: newFakePodman,
			registry: func() *memoryOwnership {
				return &memoryOwnership{records: map[string]operations.Ownership{}, putErr: errors.New("disk full")}
			},
			wantErr: true,
		},
		{
			name: "an unreadable host before the create is not a create",
			host: func() *fakePodman {
				host := newFakePodman()
				host.psError = unreadable
				return host
			},
			registry: func() *memoryOwnership { return ownedBy("trf-small-abc", testOwnership) },
			wantErr:  true,
		},
		{
			name:      "an owned container that already exists is success and is not recreated",
			host:      func() *fakePodman { return newFakePodman().with("trf-small-abc", "created") },
			registry:  func() *memoryOwnership { return ownedBy("trf-small-abc", testOwnership) },
			wantState: "created",
		},
		{
			name: "a lost response over a container that did appear is success",
			host: func() *fakePodman {
				host := newFakePodman()
				host.fail["create"] = createFailed
				host.onFailure = func(f *fakePodman) { f.with("trf-small-abc", "created") }
				return host
			},
			wantState: "created",
		},
		{
			name: "a create that failed and left nothing behind is the command failure",
			host: func() *fakePodman {
				host := newFakePodman()
				host.fail["create"] = createFailed
				return host
			},
			wantErr: true,
		},
		{
			name: "a create that failed onto an unreadable host is uncertain",
			host: func() *fakePodman {
				host := newFakePodman()
				host.fail["create"] = createFailed
				host.onFailure = func(f *fakePodman) { f.psError = unreadable }
				return host
			},
			wantErr: true, wantKind: ErrorUncertain,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			registry := &memoryOwnership{records: map[string]operations.Ownership{}}
			if testCase.registry != nil {
				registry = testCase.registry()
			}
			host := testCase.host()
			err := adapterFor(host, registry).Create(context.Background(), spec("trf-small-abc"))
			if (err != nil) != testCase.wantErr {
				t.Fatalf("Create() = %v, wantErr %v", err, testCase.wantErr)
			}
			var adapterError *Error
			if testCase.wantKind != "" && (!errors.As(err, &adapterError) || adapterError.Kind != testCase.wantKind) {
				t.Fatalf("Create() = %v, want kind %s", err, testCase.wantKind)
			}
			if got := host.state("trf-small-abc"); got != testCase.wantState {
				t.Fatalf("container state = %q, want %q", got, testCase.wantState)
			}
		})
	}
}

// TestCreateNeverAdoptsAContainerTheFleetCannotProveIsItsOwn is the rule that
// separates this backend from the Tart one: a name collision with an unowned
// container is a conflict, because a container is made per job and never reused.
func TestCreateNeverAdoptsAContainerTheFleetCannotProveIsItsOwn(t *testing.T) {
	previous := operations.Ownership{ControllerID: "node-b", ResourceID: "trf-small-1", OperationID: "op-6"}
	for _, testCase := range []struct {
		name     string
		host     func() *fakePodman
		registry func() *memoryOwnership
	}{
		{
			name: "a container the fleet never labelled holds the name",
			host: func() *fakePodman { return newFakePodman().foreign("trf-small-abc", "running") },
		},
		{
			name: "a container a previous operation left behind holds the name",
			host: func() *fakePodman {
				host := newFakePodman().foreign("trf-small-abc", "exited")
				host.labels["trf-small-abc"]["trf.operation"] = previous.OperationID
				return host
			},
		},
		{
			name:     "a durable record from a previous operation refuses the write",
			host:     func() *fakePodman { return newFakePodman() },
			registry: func() *memoryOwnership { return ownedBy("trf-small-abc", previous) },
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			registry := &memoryOwnership{records: map[string]operations.Ownership{}}
			if testCase.registry != nil {
				registry = testCase.registry()
			}
			host := testCase.host()
			err := adapterFor(host, registry).Create(context.Background(), spec("trf-small-abc"))
			if !errors.Is(err, operations.ErrConflict) {
				t.Fatalf("Create() = %v, want ErrConflict", err)
			}
			for _, command := range host.commands() {
				if strings.HasPrefix(command, "create") {
					t.Fatalf("the adapter created over a container it does not own: %s", command)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Start
// ---------------------------------------------------------------------------

func TestStart(t *testing.T) {
	startFailed := errors.New("Error: unable to start container")
	for _, testCase := range []struct {
		name     string
		host     func() *fakePodman
		registry func() *memoryOwnership
		instance string
		wantErr  bool
		wantKind ErrorKind
		wantRun  bool
		wantRuns int
	}{
		{
			name:    "a created container starts and is observed running",
			host:    func() *fakePodman { return newFakePodman().with("trf-small-abc", "created") },
			wantRun: true, wantRuns: 1,
		},
		{
			name:    "an already running container is not started twice",
			host:    func() *fakePodman { return newFakePodman().with("trf-small-abc", "running") },
			wantRun: true, wantRuns: 0,
		},
		{
			name:     "an invalid name never reaches podman",
			host:     newFakePodman,
			instance: "has space", wantErr: true,
		},
		{
			name:     "an absent container cannot be started",
			host:     newFakePodman,
			registry: func() *memoryOwnership { return ownedBy("trf-small-abc", testOwnership) },
			wantErr:  true,
		},
		{
			name: "a start that failed but did start the container is success",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "created")
				host.fail["start"] = startFailed
				host.onFailure = func(f *fakePodman) { f.containers["trf-small-abc"] = "running" }
				return host
			},
			wantRun: true, wantRuns: 1,
		},
		{
			name: "a start that failed and left the container down is the command failure",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "created")
				host.fail["start"] = startFailed
				return host
			},
			wantErr: true, wantRuns: 1,
		},
		{
			name: "a start that succeeded without effect is uncertain, never assumed",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "created")
				host.inert["start"] = true
				return host
			},
			wantErr: true, wantKind: ErrorUncertain, wantRuns: 1,
		},
		{
			name: "a start onto an unreadable host is uncertain",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "created")
				host.fail["start"] = startFailed
				host.onFailure = func(f *fakePodman) { f.psError = errors.New("cannot connect to podman") }
				return host
			},
			wantErr: true, wantKind: ErrorUncertain, wantRuns: 1,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := testCase.host()
			registry := ownedBy("trf-small-abc", testOwnership)
			if testCase.registry != nil {
				registry = testCase.registry()
			}
			instance := testCase.instance
			if instance == "" {
				instance = "trf-small-abc"
			}
			err := adapterFor(host, registry).Start(context.Background(), instance, testOwnership)
			assertFailure(t, "Start", err, testCase.wantErr, testCase.wantKind)
			if got := host.state("trf-small-abc") == "running"; got != testCase.wantRun {
				t.Errorf("running = %v, want %v", got, testCase.wantRun)
			}
			if got := countVerb(host, "start"); got != testCase.wantRuns {
				t.Errorf("podman start ran %d times, want %d", got, testCase.wantRuns)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Stop
// ---------------------------------------------------------------------------

func TestStop(t *testing.T) {
	stopFailed := errors.New("Error: given PID did not die within timeout")
	for _, testCase := range []struct {
		name     string
		host     func() *fakePodman
		registry func() *memoryOwnership
		instance string
		wantErr  bool
		wantKind ErrorKind
		wantStop int
	}{
		{
			name:     "a running container is stopped",
			host:     func() *fakePodman { return newFakePodman().with("trf-small-abc", "running") },
			wantStop: 1,
		},
		{
			name:     "a paused container still holds resources and is stopped",
			host:     func() *fakePodman { return newFakePodman().with("trf-small-abc", "paused") },
			wantStop: 1,
		},
		{
			name: "an already stopped container is left alone",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
		},
		{
			name: "an absent container is success, because cleanup retries",
			host: newFakePodman,
		},
		{
			name:     "an invalid name never reaches podman",
			host:     newFakePodman,
			instance: "has/slash", wantErr: true,
		},
		{
			name: "an unreadable ownership record is a failure, not an absence",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "running") },
			registry: func() *memoryOwnership {
				return &memoryOwnership{records: map[string]operations.Ownership{}, getErr: errors.New("database is locked")}
			},
			wantErr: true,
		},
		{
			name: "a stop that failed onto a vanished container is success",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "running")
				host.fail["stop"] = stopFailed
				host.onFailure = func(f *fakePodman) { delete(f.containers, "trf-small-abc") }
				return host
			},
			wantStop: 1,
		},
		{
			name: "a stop that failed after the container went down is success",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "running")
				host.fail["stop"] = stopFailed
				host.onFailure = func(f *fakePodman) { f.containers["trf-small-abc"] = "exited" }
				return host
			},
			wantStop: 1,
		},
		{
			name: "a stop that failed with the container still up is the command failure",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "running")
				host.fail["stop"] = stopFailed
				return host
			},
			wantErr: true, wantStop: 1,
		},
		{
			name: "a stop onto an unreadable host is uncertain",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "running")
				host.fail["stop"] = stopFailed
				host.onFailure = func(f *fakePodman) { f.psError = errors.New("cannot connect to podman") }
				return host
			},
			wantErr: true, wantKind: ErrorUncertain, wantStop: 1,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := testCase.host()
			registry := ownedBy("trf-small-abc", testOwnership)
			if testCase.registry != nil {
				registry = testCase.registry()
			}
			instance := testCase.instance
			if instance == "" {
				instance = "trf-small-abc"
			}
			err := adapterFor(host, registry).Stop(context.Background(), instance, testOwnership)
			assertFailure(t, "Stop", err, testCase.wantErr, testCase.wantKind)
			if got := countVerb(host, "stop"); got != testCase.wantStop {
				t.Errorf("podman stop ran %d times, want %d", got, testCase.wantStop)
			}
		})
	}
}

// TestStopUsesTheConfiguredGracePeriod pins the one argument a stop carries.
func TestStopUsesTheConfiguredGracePeriod(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		timeout time.Duration
		want    string
	}{
		{name: "unset is ten seconds", want: "stop --time 10 trf-small-abc"},
		{name: "configured whole seconds", timeout: 45 * time.Second, want: "stop --time 45 trf-small-abc"},
		{name: "a sub-second grace is one second, never zero", timeout: 200 * time.Millisecond, want: "stop --time 1 trf-small-abc"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := newFakePodman().with("trf-small-abc", "running")
			adapter := adapterFor(host, ownedBy("trf-small-abc", testOwnership))
			adapter.StopTimeout = testCase.timeout
			if err := adapter.Stop(context.Background(), "trf-small-abc", testOwnership); err != nil {
				t.Fatalf("Stop() = %v", err)
			}
			commands := host.commands()
			if got := commands[len(commands)-1]; got != testCase.want {
				t.Fatalf("stop vector = %q, want %q", got, testCase.want)
			}
		})
	}
}

// TestTerminateAndDestroyAreTheLadderRungs pins the two verbs a drain climbs to
// when its guest will not wind itself down (ADR 0039). Terminate is a stop with
// no grace at all; Destroy is that stop followed by the same forced removal
// Delete performs, under the same deletion confirmation Delete requires.
func TestTerminateAndDestroyAreTheLadderRungs(t *testing.T) {
	host := newFakePodman().with("trf-small-abc", "running")
	adapter := adapterFor(host, ownedBy("trf-small-abc", testOwnership))
	adapter.StopTimeout = 45 * time.Second
	if err := adapter.Terminate(context.Background(), "trf-small-abc", testOwnership); err != nil {
		t.Fatalf("Terminate() = %v", err)
	}
	commands := host.commands()
	if got := commands[len(commands)-1]; got != "stop --time 0 trf-small-abc" {
		t.Fatalf("terminate vector = %q, want no grace at all", got)
	}

	host = newFakePodman().with("trf-small-abc", "running")
	adapter = adapterFor(host, ownedBy("trf-small-abc", testOwnership))
	if err := adapter.Destroy(context.Background(), "trf-small-abc", testOwnership); err != nil {
		t.Fatalf("Destroy() = %v", err)
	}
	if countVerb(host, "rm") != 1 {
		t.Fatalf("destroy did not remove the container: %v", host.commands())
	}
	if err := adapter.Destroy(context.Background(), "../escape", testOwnership); !errors.Is(err, operations.ErrInvalid) {
		t.Fatalf("Destroy(bad name) = %v", err)
	}

	// Destroy keeps every guard Delete keeps: an unconfirmed removal is refused.
	host = newFakePodman().with("trf-small-abc", "running")
	adapter = adapterFor(host, ownedBy("trf-small-abc", testOwnership))
	adapter.Confirmation = &fakeConfirmation{answers: []operations.DeletionConfirmation{{}}}
	if err := adapter.Destroy(context.Background(), "trf-small-abc", testOwnership); err == nil {
		t.Fatal("Destroy removed a container without fresh deletion confirmation")
	}
}

// ---------------------------------------------------------------------------
// Delete
// ---------------------------------------------------------------------------

func TestDelete(t *testing.T) {
	stale := operations.DeletionConfirmation{Fresh: false, RunnerInactive: true, JobsInactive: true, ObservedAt: fixedNow()}
	safe := operations.DeletionConfirmation{Fresh: true, RunnerInactive: true, JobsInactive: true, ObservedAt: fixedNow()}
	removeFailed := errors.New("Error: removing container: container is in use")
	for _, testCase := range []struct {
		name         string
		host         func() *fakePodman
		registry     func() *memoryOwnership
		confirmation *fakeConfirmation
		instance     string
		wantErr      bool
		wantKind     ErrorKind
		wantGone     bool
		wantVector   string
	}{
		{
			name:       "a stopped confirmed container is removed by force",
			host:       func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
			wantGone:   true,
			wantVector: "rm --force trf-small-abc",
		},
		{
			name:       "a running container is stopped, re-confirmed, then removed",
			host:       func() *fakePodman { return newFakePodman().with("trf-small-abc", "running") },
			wantGone:   true,
			wantVector: "rm --force trf-small-abc",
		},
		{
			name:     "an absent container is success",
			host:     newFakePodman,
			wantGone: true,
		},
		{
			name:     "an invalid name never reaches podman",
			host:     newFakePodman,
			instance: "-leading", wantErr: true, wantGone: true,
		},
		{
			name: "an unowned container is a conflict",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
			registry: func() *memoryOwnership {
				return ownedBy("trf-small-abc", operations.Ownership{ControllerID: "x", ResourceID: "y", OperationID: "z"})
			},
			wantErr: true,
		},
		{
			name:         "no confirmation provider is uncertain, never a delete",
			host:         func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
			confirmation: nil, wantErr: true, wantKind: ErrorUncertain,
		},
		{
			name:         "a confirmation that cannot be taken stops the delete",
			host:         func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
			confirmation: &fakeConfirmation{errs: []error{errors.New("github unreachable")}, answers: []operations.DeletionConfirmation{safe}},
			wantErr:      true,
		},
		{
			name:         "a stale confirmation stops the delete",
			host:         func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
			confirmation: &fakeConfirmation{answers: []operations.DeletionConfirmation{stale}},
			wantErr:      true, wantKind: ErrorUncertain,
		},
		{
			name:         "a job that started during the stop stops the delete",
			host:         func() *fakePodman { return newFakePodman().with("trf-small-abc", "running") },
			confirmation: &fakeConfirmation{answers: []operations.DeletionConfirmation{safe, stale}},
			wantErr:      true, wantKind: ErrorUncertain,
		},
		{
			name:         "a re-confirmation that cannot be taken stops the delete",
			host:         func() *fakePodman { return newFakePodman().with("trf-small-abc", "running") },
			confirmation: &fakeConfirmation{answers: []operations.DeletionConfirmation{safe}, errs: []error{nil, errors.New("github unreachable")}},
			wantErr:      true, wantKind: ErrorUncertain,
		},
		{
			name: "a stop that cannot be completed stops the delete",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "running")
				host.fail["stop"] = errors.New("Error: given PID did not die within timeout")
				return host
			},
			wantErr: true,
		},
		{
			name: "a removal that failed onto a vanished container is success",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "exited")
				host.fail["rm"] = removeFailed
				host.onFailure = func(f *fakePodman) { delete(f.containers, "trf-small-abc") }
				return host
			},
			wantGone: true,
		},
		{
			name: "a removal that failed with the container still there is the command failure",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "exited")
				host.fail["rm"] = removeFailed
				return host
			},
			wantErr: true,
		},
		{
			name: "a removal onto an unreadable host is uncertain",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "exited")
				host.fail["rm"] = removeFailed
				host.onFailure = func(f *fakePodman) { f.psError = errors.New("cannot connect to podman") }
				return host
			},
			wantErr: true, wantKind: ErrorUncertain,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := testCase.host()
			registry := ownedBy("trf-small-abc", testOwnership)
			if testCase.registry != nil {
				registry = testCase.registry()
			}
			adapter := adapterFor(host, registry)
			if testCase.confirmation != nil {
				adapter.Confirmation = testCase.confirmation
			} else if strings.Contains(testCase.name, "no confirmation provider") {
				adapter.Confirmation = nil
			}
			instance := testCase.instance
			if instance == "" {
				instance = "trf-small-abc"
			}
			err := adapter.Delete(context.Background(), instance, testOwnership)
			assertFailure(t, "Delete", err, testCase.wantErr, testCase.wantKind)
			if gone := host.state("trf-small-abc") == ""; gone != testCase.wantGone {
				t.Errorf("container gone = %v, want %v", gone, testCase.wantGone)
			}
			if testCase.wantVector != "" {
				commands := host.commands()
				if got := commands[len(commands)-1]; got != testCase.wantVector {
					t.Errorf("removal vector = %q, want %q", got, testCase.wantVector)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Reap
// ---------------------------------------------------------------------------

func TestReap(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		host       func() *fakePodman
		registry   func() *memoryOwnership
		instance   string
		wantErr    bool
		wantKind   ErrorKind
		wantGone   bool
		wantVector string
	}{
		{
			name:     "a stopped owned container is removed without GitHub evidence",
			host:     func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
			wantGone: true, wantVector: "rm trf-small-abc",
		},
		{
			name:    "a running container is refused, because it may hold live work",
			host:    func() *fakePodman { return newFakePodman().with("trf-small-abc", "running") },
			wantErr: true, wantKind: ErrorUncertain,
		},
		{
			name:     "an already absent container is success",
			host:     newFakePodman,
			wantGone: true,
		},
		{
			name:     "an invalid name never reaches podman",
			host:     newFakePodman,
			instance: "..", wantErr: true, wantGone: true,
		},
		{
			name: "an unowned container is a conflict",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
			registry: func() *memoryOwnership {
				return &memoryOwnership{records: map[string]operations.Ownership{}, getErr: errors.New("database is locked")}
			},
			wantErr: true,
		},
		{
			name: "a removal that failed with the container still there is the command failure",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "exited")
				host.fail["rm"] = errors.New("Error: removing container")
				return host
			},
			wantErr: true,
		},
		{
			name: "a removal onto an unreadable host is uncertain",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "exited")
				host.fail["rm"] = errors.New("Error: removing container")
				host.onFailure = func(f *fakePodman) { f.psError = errors.New("cannot connect to podman") }
				return host
			},
			wantErr: true, wantKind: ErrorUncertain,
		},
		{
			name: "a removal that failed onto a vanished container is success",
			host: func() *fakePodman {
				host := newFakePodman().with("trf-small-abc", "exited")
				host.fail["rm"] = errors.New("Error: removing container")
				host.onFailure = func(f *fakePodman) { delete(f.containers, "trf-small-abc") }
				return host
			},
			wantGone: true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := testCase.host()
			registry := ownedBy("trf-small-abc", testOwnership)
			if testCase.registry != nil {
				registry = testCase.registry()
			}
			instance := testCase.instance
			if instance == "" {
				instance = "trf-small-abc"
			}
			err := adapterFor(host, registry).Reap(context.Background(), instance, testOwnership)
			assertFailure(t, "Reap", err, testCase.wantErr, testCase.wantKind)
			if gone := host.state("trf-small-abc") == ""; gone != testCase.wantGone {
				t.Errorf("container gone = %v, want %v", gone, testCase.wantGone)
			}
			if testCase.wantVector != "" {
				commands := host.commands()
				if got := commands[len(commands)-1]; got != testCase.wantVector {
					t.Errorf("removal vector = %q, want %q", got, testCase.wantVector)
				}
			}
		})
	}
}

// TestARemovalKeepsItsCallersDeadline replays issue #568: a `podman rm` killed at
// CommandTimeout left its layer half deleted, and the next podman process
// finished the job while holding the storage lock every other one waits for.
func TestARemovalKeepsItsCallersDeadline(t *testing.T) {
	for verb, remove := range map[string]func(*Adapter, context.Context) error{
		"Delete": func(a *Adapter, ctx context.Context) error { return a.Delete(ctx, "trf-small-abc", testOwnership) },
		"Reap":   func(a *Adapter, ctx context.Context) error { return a.Reap(ctx, "trf-small-abc", testOwnership) },
	} {
		t.Run(verb, func(t *testing.T) {
			host := newFakePodman().with("trf-small-abc", "exited")
			adapter := adapterFor(host, ownedBy("trf-small-abc", testOwnership))
			adapter.CommandTimeout = time.Minute
			callers := time.Now().Add(time.Hour)
			ctx, cancel := context.WithDeadline(context.Background(), callers)
			defer cancel()
			if err := remove(adapter, ctx); err != nil {
				t.Fatal(err)
			}
			if got := host.deadlines["rm"]; !got.Equal(callers) {
				t.Errorf("rm deadline = %v, want the caller's %v", got, callers)
			}
			if got := host.deadlines["ps"]; got.IsZero() || !got.Before(callers) {
				t.Errorf("ps deadline = %v, want CommandTimeout to bound it", got)
			}
		})
	}
}

// testLayer is a container's own directory in podman's overlay store.
var testLayer = "/home/ci/.local/share/containers/storage/overlay/" + strings.Repeat("0a", 32) + "/diff"

// TestARemovalDeletesTheFilesBeforePodmanLocksTheContainer replays issue #568:
// `podman rm` holds the container's lock while it deletes the files, and the
// controller's `podman ps` waits for that lock, so a big layer stopped the tick.
func TestARemovalDeletesTheFilesBeforePodmanLocksTheContainer(t *testing.T) {
	const instance = "trf-small-abc"
	inspect := "container inspect --format " + inspectLayer + " " + instance
	empty := "unshare setpriv --pdeathsig KILL find " + testLayer + " -xdev -mindepth 1 -delete"
	verbs := map[string]struct {
		remove func(*Adapter, context.Context) error
		rm     string
	}{
		"Delete": {func(a *Adapter, ctx context.Context) error { return a.Delete(ctx, instance, testOwnership) }, "rm --force " + instance},
		"Reap":   {func(a *Adapter, ctx context.Context) error { return a.Reap(ctx, instance, testOwnership) }, "rm " + instance},
	}
	for name, testCase := range map[string]struct {
		inspected string
		fail      string
		// cutShort ends the caller's deadline while the files are being deleted.
		cutShort bool
		want     []string
	}{
		"the files go first": {inspected: "exited " + testLayer, want: []string{inspect, empty, "rm"}},
		// podman rm deletes what is left, as it always did.
		"files that cannot be deleted":     {inspected: "exited " + testLayer, fail: "unshare", want: []string{inspect, empty, "rm"}},
		"a container that cannot be read":  {inspected: "exited " + testLayer, fail: "container", want: []string{inspect, "rm"}},
		"a container that runs after all":  {inspected: "running " + testLayer, want: []string{inspect, "rm"}},
		"a container still being mounted":  {inspected: "initialized " + testLayer, want: []string{inspect, "rm"}},
		"a mount left by a broken cleanup": {inspected: "exited mounted " + testLayer, want: []string{inspect, "rm"}},
		"a mount not yet cleaned up":       {inspected: "stopped " + testLayer, want: []string{inspect, "rm"}},
		"a storage driver without layers":  {inspected: "exited <no value>", want: []string{inspect, "rm"}},
		"an empty answer":                  {want: []string{inspect, "rm"}},
		"the root directory":               {inspected: "exited /", want: []string{inspect, "rm"}},
		"a directory above the layers":     {inspected: "exited /home/ci/.local/share/containers/storage/overlay", want: []string{inspect, "rm"}},
		"a path that climbs out":           {inspected: "exited " + testLayer + "/../../..", want: []string{inspect, "rm"}},
		"an answer with a second line":     {inspected: "warning\nexited " + testLayer, want: []string{inspect, "rm"}},
		"a relative path":                  {inspected: "exited " + testLayer[1:], want: []string{inspect, "rm"}},
		"a deletion cut by its deadline":   {inspected: "exited " + testLayer, fail: "unshare", cutShort: true, want: []string{inspect, empty}},
	} {
		for verb, tested := range verbs {
			t.Run(verb+"/"+name, func(t *testing.T) {
				host := newFakePodman().with(instance, "exited")
				host.inspected = testCase.inspected
				ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Hour))
				defer cancel()
				if testCase.fail != "" {
					host.fail[testCase.fail] = errors.New("Error: it did not work")
				}
				if testCase.cutShort {
					host.onFailure = func(*fakePodman) { cancel() }
				}
				adapter := adapterFor(host, ownedBy(instance, testOwnership))
				adapter.CommandTimeout = time.Minute
				err := tested.remove(adapter, ctx)
				assertFailure(t, verb, err, testCase.cutShort, map[bool]ErrorKind{true: ErrorUncertain}[testCase.cutShort])
				if gone := host.state(instance) == ""; gone == testCase.cutShort {
					t.Errorf("container gone = %v", gone)
				}
				var got []string
				for _, command := range host.commands() {
					if !strings.HasPrefix(command, "ps ") {
						got = append(got, command)
					}
				}
				want := append([]string(nil), testCase.want...)
				if last := len(want) - 1; want[last] == "rm" {
					want[last] = tested.rm
				}
				if !slices.Equal(got, want) {
					t.Errorf("commands = %q, want %q", got, want)
				}
				callers, _ := ctx.Deadline()
				for _, verb := range []string{"container", "unshare"} {
					if deadline, ran := host.deadlines[verb]; ran && !deadline.Equal(callers) {
						t.Errorf("%s deadline = %v, want the caller's %v", verb, deadline, callers)
					}
				}
			})
		}
	}
}

// ---------------------------------------------------------------------------
// List and Running
// ---------------------------------------------------------------------------

func TestListReportsEveryContainerTheHostCanSee(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		output  string
		listErr error
		want    []executor.Instance
		wantErr ErrorKind
	}{
		{
			name:   "running, stopped, and untracked containers alike",
			output: `[{"Names":["trf-small-abc"],"Image":"runner:1","State":"running"},{"Names":["someone-elses"],"Image":"other:2","State":"exited"}]`,
			want: []executor.Instance{{Name: "trf-small-abc", Power: domain.InstancePowerRunning, Source: "runner:1"},
				{Name: "someone-elses", Power: domain.InstancePowerStopped, Source: "other:2"}},
		},
		{
			name:   "an empty host is an empty measurement, never nil",
			output: `[]`, want: []executor.Instance{},
		},
		{
			name:   "podman's null for an empty host is the same measurement",
			output: `null`, want: []executor.Instance{},
		},
		{
			name:   "every alias of a multiply named container is reported",
			output: `[{"Names":["first","second"],"Image":"runner:1","State":"created"}]`,
			want: []executor.Instance{{Name: "first", Power: domain.InstancePowerStopped, Source: "runner:1"},
				{Name: "second", Power: domain.InstancePowerStopped, Source: "runner:1"}},
		},
		{
			name:   "unreadable JSON is uncertain, never an empty host",
			output: `{"not":"a list"}`, wantErr: ErrorUncertain,
		},
		{name: "a failed listing is the command failure", listErr: errors.New("cannot connect to podman")},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			host := newFakePodman()
			host.psOutput, host.psError = []byte(testCase.output), testCase.listErr
			instances, err := adapterFor(host, &memoryOwnership{}).List(context.Background())
			if testCase.want == nil {
				if err == nil {
					t.Fatalf("List() = %v, want an error", instances)
				}
				var adapterError *Error
				if testCase.wantErr != "" && (!errors.As(err, &adapterError) || adapterError.Kind != testCase.wantErr) {
					t.Fatalf("List() error = %v, want kind %s", err, testCase.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("List() = %v", err)
			}
			if !reflect.DeepEqual(instances, testCase.want) {
				t.Fatalf("List() = %#v, want %#v", instances, testCase.want)
			}
		})
	}
}

func TestPower(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		host    func() *fakePodman
		want    domain.InstancePower
		wantErr bool
	}{
		{name: "a running container", host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "running") },
			want: domain.InstancePowerRunning},
		{name: "a stopped container", host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "exited") },
			want: domain.InstancePowerStopped},
		{name: "an absent container is proven absent", host: newFakePodman, want: domain.InstancePowerAbsent},
		{name: "a state this adapter cannot classify establishes nothing",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "quiesced") },
			want: domain.InstancePowerUnknown},
		// The two transient states podman passes through at the boundaries the
		// fleet reads it: `initialized` (runtime set up, process not started)
		// and `configured` on the way up, `stopping` on the way down. node-b
		// logged 45 "power state unreadable" readings for exactly these, one
		// per instance, every one at cloning or deregistering.
		{name: "an initialized container is not yet running",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "initialized") },
			want: domain.InstancePowerStopped},
		{name: "a configured container is not yet running",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "configured") },
			want: domain.InstancePowerStopped},
		{name: "a stopping container still holds its resources",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "stopping") },
			want: domain.InstancePowerRunning},
		{name: "podman's own unknown establishes nothing",
			host: func() *fakePodman { return newFakePodman().with("trf-small-abc", "unknown") },
			want: domain.InstancePowerUnknown},
		{
			name: "an unreadable host fails rather than reporting stopped",
			host: func() *fakePodman {
				host := newFakePodman()
				host.psError = errors.New("cannot connect to podman")
				return host
			},
			want: domain.InstancePowerUnknown, wantErr: true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			power, err := adapterFor(testCase.host(), &memoryOwnership{}).Power(context.Background(), "trf-small-abc")
			if (err != nil) != testCase.wantErr {
				t.Fatalf("Power() error = %v, wantErr %v", err, testCase.wantErr)
			}
			if power != testCase.want {
				t.Fatalf("Power() = %v, want %v", power, testCase.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Error classification and the production command runner
// ---------------------------------------------------------------------------

func TestClassifyNamesTheFailureModeAnOperatorMustActuponon(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		output     string
		err        error
		contextErr error
		want       ErrorKind
	}{
		{name: "a deadline outranks every stderr fragment", output: "no such container", contextErr: context.DeadlineExceeded, want: ErrorTimeout},
		{name: "a cancellation is a timeout", contextErr: context.Canceled, want: ErrorTimeout},
		{name: "an absent binary is an unhealthy runtime", err: exec.ErrNotFound, want: ErrorUnhealthy},
		{name: "no such container", output: "Error: no such container trf-small-1", want: ErrorNotFound},
		{name: "no container with that name", output: "Error: no container with name or ID trf-small-1 found", want: ErrorNotFound},
		{name: "no such object", output: "Error: no such object: trf-small-1", want: ErrorNotFound},
		{name: "a name collision", output: `Error: creating container: the container name "x" is already in use`, want: ErrorAlreadyExist},
		{name: "an existing container", output: "Error: container already exists", want: ErrorAlreadyExist},
		{name: "a denied permission", output: "Error: permission denied", want: ErrorPermission},
		{name: "an operation that is not permitted", output: "Error: operation not permitted", want: ErrorPermission},
		{name: "a broken user namespace is unhealthy", output: "Error: cannot find newuidmap", want: ErrorUnhealthy},
		{name: "an unreachable service is unhealthy", output: "Error: cannot connect to podman", want: ErrorUnhealthy},
		{name: "a missing executable is unhealthy", output: `exec: "podman": executable file not found in $PATH`, want: ErrorUnhealthy},
		{name: "anything else is a command failure", output: "Error: something novel", want: ErrorCommand},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := testCase.err
			if err == nil {
				err = errors.New(testCase.output)
			}
			classified := classify([]string{"ps", "--all"}, []byte(testCase.output), err, testCase.contextErr)
			var adapterError *Error
			if !errors.As(classified, &adapterError) {
				t.Fatalf("classify() = %T", classified)
			}
			if adapterError.Kind != testCase.want {
				t.Fatalf("kind = %s, want %s", adapterError.Kind, testCase.want)
			}
			if adapterError.Op != "ps --all" || adapterError.ExitCode != -1 || !errors.Is(classified, err) {
				t.Fatalf("classified = %#v", adapterError)
			}
			if !strings.Contains(adapterError.Error(), "podman ps --all") {
				t.Fatalf("Error() = %q", adapterError.Error())
			}
		})
	}
}

// TestExecRunnerShellsThePodmanBinaryDirectly covers the one place a real
// process is started. It uses `/bin/echo` and `/usr/bin/false` rather than
// podman, which is not installed on every machine that runs this suite.
func TestExecRunnerShellsThePodmanBinaryDirectly(t *testing.T) {
	output, err := ExecRunner{Binary: "/bin/echo"}.Run(context.Background(), "ps", "--all")
	if err != nil || strings.TrimSpace(string(output)) != "ps --all" {
		t.Fatalf("Run() = %q, %v", output, err)
	}

	_, err = ExecRunner{Binary: "/usr/bin/false"}.Run(context.Background(), "ps")
	var adapterError *Error
	if !errors.As(err, &adapterError) || adapterError.Kind != ErrorCommand || adapterError.ExitCode != 1 {
		t.Fatalf("a failing command classified as %#v", err)
	}

	_, err = ExecRunner{Binary: "definitely-not-a-real-podman"}.Run(context.Background(), "info")
	if !errors.As(err, &adapterError) || adapterError.Kind != ErrorUnhealthy {
		t.Fatalf("an absent binary classified as %#v", err)
	}

	// An unset binary resolves the bare name through PATH, which is the
	// production configuration; podman is absent here, so the observable is the
	// unhealthy classification rather than a successful command.
	if _, err := (ExecRunner{}).Run(context.Background(), "info"); err == nil {
		t.Skip("this machine has podman on PATH; the default-binary path is covered by the live smoke test")
	}
}

// ---------------------------------------------------------------------------
// Defaults and pure helpers
// ---------------------------------------------------------------------------

func TestUnconfiguredAdapterDefaults(t *testing.T) {
	adapter := &Adapter{}
	if adapter.timeout() != 30*time.Second || adapter.confirmationMaxAge() != 30*time.Second {
		t.Errorf("timeouts = %v, %v", adapter.timeout(), adapter.confirmationMaxAge())
	}
	if !reflect.DeepEqual(adapter.holdCommand(), defaultHoldCommand) {
		t.Errorf("hold command = %v", adapter.holdCommand())
	}
	if _, ok := adapter.runner().(ExecRunner); !ok {
		t.Errorf("runner = %T", adapter.runner())
	}
	if adapter.now().Location() != time.UTC || adapter.now().IsZero() {
		t.Errorf("now = %v", adapter.now())
	}
	configured := &Adapter{CommandTimeout: time.Minute, ConfirmationMaxAge: time.Minute, Now: fixedNow}
	if configured.timeout() != time.Minute || configured.confirmationMaxAge() != time.Minute ||
		!configured.now().Equal(fixedNow()) {
		t.Error("configured values were not honoured")
	}
}

// TestContainerStateReadsAsRunningOnlyWhenResourcesAreHeld also pins the third
// answer: a state this adapter does not recognise, including the empty one, is
// Unknown rather than "not running" (issue #252). The tart backend's version of
// exactly this defaulting cost two nightlies.
func TestContainerStateReadsAsRunningOnlyWhenResourcesAreHeld(t *testing.T) {
	for state, want := range map[string]domain.InstancePower{
		"running": domain.InstancePowerRunning, "paused": domain.InstancePowerRunning,
		"Running": domain.InstancePowerRunning, " running ": domain.InstancePowerRunning,
		"created": domain.InstancePowerStopped, "exited": domain.InstancePowerStopped,
		"stopped": domain.InstancePowerStopped, "removing": domain.InstancePowerStopped,
		"dead": domain.InstancePowerStopped,
		"":     domain.InstancePowerUnknown, "quiesced": domain.InstancePowerUnknown} {
		got, unreadable := (container{State: state}).power()
		if got != want {
			t.Errorf("state %q power = %v, want %v", state, got, want)
		}
		if unreadable.Unreadable() != (want == domain.InstancePowerUnknown) {
			t.Errorf("state %q unreadable = %v beside power %v", state, unreadable, got)
		}
	}
}

func TestDefaultBinaryIsResolvedThroughPath(t *testing.T) {
	if DefaultBinary != "podman" {
		t.Fatalf("DefaultBinary = %q", DefaultBinary)
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func assertFailure(t *testing.T, verb string, err error, wantErr bool, wantKind ErrorKind) {
	t.Helper()
	if (err != nil) != wantErr {
		t.Fatalf("%s() = %v, wantErr %v", verb, err, wantErr)
	}
	var adapterError *Error
	if wantKind != "" && (!errors.As(err, &adapterError) || adapterError.Kind != wantKind) {
		t.Fatalf("%s() = %v, want kind %s", verb, err, wantKind)
	}
}

func countVerb(host *fakePodman, verb string) int {
	count := 0
	for _, command := range host.commands() {
		if strings.HasPrefix(command, verb+" ") || command == verb {
			count++
		}
	}
	return count
}

// A cgroup quota bounds what a container may use; it does not change what the
// container can see. These are the two production failures that came from the
// gap — Playwright starting 12 workers against a 2-CPU quota (#291) and a JVM
// sizing a 6.76 GiB heap inside an 8 GiB container (#296) — expressed as the
// arithmetic the executor now states outright.
func TestTheContainerIsToldTheVectorItWasCharged(t *testing.T) {
	for _, test := range []struct {
		name             string
		cpu, memoryMB    int
		wantCPUs, wantMB string
	}{
		{"the 2x4 profile", 2, 4096, "2", "4096"},
		{"the 4x8 profile", 4, 8192, "4", "8192"},
		{"a single-core profile", 1, 2048, "1", "2048"},
	} {
		t.Run(test.name, func(t *testing.T) {
			instance := spec("trf-small-abc")
			instance.CPU, instance.MemoryMB = test.cpu, test.memoryMB
			args := (&Adapter{}).createArgs(instance)
			env := map[string]string{}
			for index, arg := range args {
				if arg == "--env" && index+1 < len(args) {
					parts := strings.SplitN(args[index+1], "=", 2)
					env[parts[0]] = parts[1]
				}
			}
			if env["TRF_CPUS"] != test.wantCPUs || env["TRF_MEMORY_MB"] != test.wantMB {
				t.Fatalf("the plain facts are %q/%q, want %q/%q — Playwright's worker count has nothing else to read",
					env["TRF_CPUS"], env["TRF_MEMORY_MB"], test.wantCPUs, test.wantMB)
			}
			if env["GOMAXPROCS"] != test.wantCPUs {
				t.Fatalf("GOMAXPROCS = %q, want %q", env["GOMAXPROCS"], test.wantCPUs)
			}
			// The JVM disables its own container support on a pure cgroup-v2 host
			// (`controller memory is not enabled`), so the ceiling has to be stated
			// rather than detected.
			java := env["JAVA_TOOL_OPTIONS"]
			if !strings.Contains(java, "-XX:MaxRAM="+test.wantMB+"m") {
				t.Fatalf("JAVA_TOOL_OPTIONS = %q, want it to cap MaxRAM at the charged memory", java)
			}
			if !strings.Contains(java, "-XX:ActiveProcessorCount="+test.wantCPUs) {
				t.Fatalf("JAVA_TOOL_OPTIONS = %q, want it to cap the processor count", java)
			}
		})
	}
}

// daemonOOMScoreAdj is a host whose daemon runs at the given oom_score_adj,
// so the golden vectors do not depend on the test process's own value.
func daemonOOMScoreAdj(value string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		if path == SelfOOMScoreAdjPath {
			return []byte(value), nil
		}
		return nil, errors.New("unexpected path")
	}
}

// TestJobStepsAreNotTheHostOOMKillersFirstChoice is issue #546. The GitHub
// runner writes oom_score_adj 500 into every job step it starts unless
// PIPELINE_JOB_OOMSCOREADJ says otherwise, so on a host OOM the kernel chose
// a 230 MB node process in a CI container over user services at 200. The
// fleet states the daemon's own value, which the container already inherits:
// that removes the runner's +300 penalty and raises nothing, so a node whose
// unit runs at 100 gets 100, not 200. A vector the fleet could not size still
// gets it. An unreadable value falls back to 200, never to the runner's 500.
func TestJobStepsAreNotTheHostOOMKillersFirstChoice(t *testing.T) {
	for _, test := range []struct {
		name   string
		source func(string) ([]byte, error)
		want   string
	}{
		{"a user unit at 200", daemonOOMScoreAdj("200\n"), "200"},
		{"a unit at 100", daemonOOMScoreAdj("100\n"), "100"},
		{"a system service at 0", daemonOOMScoreAdj("0\n"), "0"},
		{"unreadable", func(string) ([]byte, error) { return nil, errors.New("denied") }, "200"},
		{"garbled", daemonOOMScoreAdj("many\n"), "200"},
		{"out of range", daemonOOMScoreAdj("1001\n"), "200"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, instance := range []executor.InstanceSpec{
				{Name: "trf-small-abc", CPU: 2, MemoryMB: 4096, Image: "ghcr.io/example/runner:1"},
				{Name: "trf-small-abc", Image: "ghcr.io/example/runner:1"},
			} {
				adapter := adapterFor(newFakePodman(), &memoryOwnership{records: map[string]operations.Ownership{}})
				adapter.VectorViewSource = test.source
				args := strings.Join(adapter.createArgs(instance), " ")
				if !strings.Contains(args, "--env PIPELINE_JOB_OOMSCOREADJ="+test.want+" ") {
					t.Fatalf("vector %d/%d: create does not set the job OOM adjustment to %s: %s",
						instance.CPU, instance.MemoryMB, test.want, args)
				}
			}
		})
	}
}

// An unset vector states nothing rather than inventing a zero-sized machine: a
// container told it has 0 CPUs and 0 MiB is worse off than one told nothing.
func TestAnUnsetVectorStatesNothing(t *testing.T) {
	for _, instance := range []executor.InstanceSpec{
		{Name: "trf-small-abc", CPU: 0, MemoryMB: 4096},
		{Name: "trf-small-abc", CPU: 2, MemoryMB: 0},
		{Name: "trf-small-abc"},
	} {
		if env := vectorEnvironment(instance); env != nil {
			t.Fatalf("vector %d/%d stated %v", instance.CPU, instance.MemoryMB, env)
		}
	}
}

func TestEmulatorSlotsMountOnlyIntoKVMContainers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dir      string
		instance string
		want     bool
	}{
		{"KVM profile shares slots", "/srv/mobile ci/slots", "trf-android-abc", true},
		{"ordinary profile gets no mount", "/srv/mobile ci/slots", "trf-small-abc", false},
		{"unset directory changes nothing", "", "trf-android-abc", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Adapter{EmulatorSlotsDir: tc.dir, KVMInstancePrefixes: []string{"trf-android-"}}
			args := a.createArgs(spec(tc.instance))
			mounts := []string{}
			for i, arg := range args {
				if arg == "--mount" && i+1 < len(args) {
					mounts = append(mounts, args[i+1])
				}
			}
			if tc.want {
				want := "type=bind,src=" + tc.dir + ",dst=/var/lib/mobile-ci/emulator-slots"
				if len(mounts) != 1 || mounts[0] != want {
					t.Fatalf("mount argument vector = %q, want one %q", mounts, want)
				}
			} else if len(mounts) != 0 {
				t.Fatalf("unexpected slot mounts: %q", mounts)
			}
		})
	}
}
