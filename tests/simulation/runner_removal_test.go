package simulation_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/actions/scaleset"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/sqlite"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// No guest is stopped while GitHub has a job on its runner (ADR 0115), and no
// container gets a second runner configuration (ADR 0010).
//
// The world runs the real provision and drain executors, control router, store
// and scale-set adapter against a GitHub that answers as measured on 2026-12-29:
// a registration is a runner ID, a removal by that ID is refused while a job
// holds it, and a lookup by name can wrongly find nothing (ADR 0042). Calls fail
// before or after their effect, the controller crashes around any of them, and
// the fleet's own evidence always says "idle", so only GitHub's answer protects
// the job.
//
// Every second guest helps another node: its runner is in that node's set, its job
// has no row here, and lifecycle.HelpingGuests ends it.

const helpedSet = 12

var errWorldCrash = errors.New("controller crashed")

type removalWorld struct {
	random *rand.Rand
	faults bool
	set    int // where the guest's runner belongs
	// GitHub: the runners by name, the connected listener and the runner a job holds.
	names  map[string]int64
	nextID int64
	busy   int64
	// configured are the runners whose configuration a guest received.
	configured map[int64]bool
	// The one guest: its listener's runner, zero for none, and its power.
	listener  int64
	power     domain.InstancePower
	container bool // it outlives its runner
	replaced  bool // by a retry of its provision
	violation string
}

func (w *removalWorld) chance(oneIn int) bool { return w.faults && w.random.IntN(oneIn) == 0 }

// around runs one external effect that may be cut off before or after it lands.
func (w *removalWorld) around(effect func() error) error {
	if w.chance(20) {
		panic(errWorldCrash)
	}
	if w.chance(12) {
		return errors.New("connection refused")
	}
	if err := effect(); err != nil {
		return err
	}
	if w.chance(20) {
		panic(errWorldCrash)
	}
	if w.chance(12) {
		return errors.New("connection reset")
	}
	return nil
}

func (w *removalWorld) registered(id int64) bool {
	for _, known := range w.names {
		if known == id {
			return true
		}
	}
	return false
}

func (w *removalWorld) forget(id int64) {
	for name, known := range w.names {
		if known == id {
			delete(w.names, name)
		}
	}
}

func (w *removalWorld) GetMessage(context.Context, int, int) (*scaleset.RunnerScaleSetMessage, error) {
	panic("no session in this world")
}
func (w *removalWorld) DeleteMessage(context.Context, int) error { panic("no session in this world") }
func (w *removalWorld) AcquireJobs(context.Context, []int64) ([]int64, error) {
	panic("no session in this world")
}

func (w *removalWorld) GenerateJitRunnerConfig(_ context.Context, setting *scaleset.RunnerScaleSetJitRunnerSetting, set int) (*scaleset.RunnerScaleSetJitRunnerConfig, error) {
	var config *scaleset.RunnerScaleSetJitRunnerConfig
	err := w.around(func() error {
		if w.names[setting.Name] != 0 {
			return scaleset.RunnerExistsError
		}
		if set != w.set {
			w.violation = fmt.Sprintf("a runner registered in set %d", set)
		}
		w.nextID++
		w.names[setting.Name] = w.nextID
		config = &scaleset.RunnerScaleSetJitRunnerConfig{EncodedJITConfig: "jit-" + strconv.FormatInt(w.nextID, 10),
			Runner: &scaleset.RunnerReference{ID: int(w.nextID), Name: setting.Name}}
		return nil
	})
	return config, err
}

func (w *removalWorld) GetRunnerByName(_ context.Context, name string) (*scaleset.RunnerReference, error) {
	var runner *scaleset.RunnerReference
	err := w.around(func() error {
		if id := w.names[name]; id != 0 && !w.chance(4) {
			runner = &scaleset.RunnerReference{ID: int(id), Name: name}
		}
		return nil
	})
	return runner, err
}

func (w *removalWorld) RemoveRunner(_ context.Context, id int64) error {
	return w.around(func() error {
		if w.busy == id {
			return scaleset.JobStillRunningError
		}
		if !w.registered(id) {
			return scaleset.RunnerNotFoundError
		}
		w.forget(id)
		return nil
	})
}

func (w *removalWorld) end(verb string) error {
	return w.around(func() error {
		if w.busy != 0 && w.busy == w.listener {
			w.violation = verb + " ended a job"
		}
		w.power, w.listener = domain.InstancePowerStopped, 0
		return nil
	})
}

func (w *removalWorld) Create(context.Context, executor.InstanceSpec) error {
	return w.around(func() error { return nil })
}
func (w *removalWorld) Start(context.Context, string, operations.Ownership) error {
	return w.around(func() error { w.power = domain.InstancePowerRunning; return nil })
}
func (w *removalWorld) Stop(context.Context, string, operations.Ownership) error {
	return w.end("stop")
}
func (w *removalWorld) Terminate(context.Context, string, operations.Ownership) error {
	return w.end("terminate")
}
func (w *removalWorld) Destroy(context.Context, string, operations.Ownership) error {
	return w.end("destroy")
}
func (w *removalWorld) Delete(context.Context, string, operations.Ownership) error {
	return w.end("delete")
}
func (w *removalWorld) Power(context.Context, string) (domain.InstancePower, error) {
	return w.power, nil
}
func (w *removalWorld) Wait(context.Context, operations.Instance) error {
	return w.around(func() error { return nil })
}

func (w *removalWorld) Bootstrap(_ context.Context, _ string, secret *githubscaleset.JITSecret, _ []string) error {
	return w.around(func() error {
		id, err := strconv.ParseInt(strings.TrimPrefix(secret.Reveal(), "jit-"), 10, 64)
		if err != nil {
			return err
		}
		if w.busy != 0 && w.busy == w.listener {
			w.violation = "bootstrap replaced a working runner"
		}
		if w.container && len(w.configured) > 0 {
			w.violation = "a container that may have run a job got another runner"
		}
		w.listener, w.configured[id] = id, true
		return nil
	})
}

// removalEvidence is the fleet's own record at its worst: the guest's demand
// completed on another runner, and the start of this runner's job was lost.
type removalEvidence struct{ helps bool }

func (e removalEvidence) DemandRecord(context.Context, int64, int64) (operations.DemandRecord, error) {
	if e.helps {
		return operations.DemandRecord{}, operations.ErrNotFound
	}
	return operations.DemandRecord{Status: operations.DemandJobCompleted}, nil
}
func (removalEvidence) RunnerActiveJob(context.Context, int64, string) (bool, error) {
	return false, nil
}

type removalRun struct {
	t         *testing.T
	world     *removalWorld
	store     *sqlite.Store
	id        string
	provision lifecycle.ProvisionExecutor
	drain     lifecycle.DrainExecutor
	helpers   lifecycle.HelpingGuests
}

func (r removalRun) helps() bool { return r.world.set == helpedSet }

// endHelper is what the controller's tick does about a helping guest.
func (r removalRun) endHelper(context.Context, operations.Operation) error {
	return r.helpers.End(context.Background(), time.Now().Add(time.Hour))
}

// attempt runs one operation attempt; a crash ends it exactly where it struck.
func (r removalRun) attempt(execute func(context.Context, operations.Operation) error, kind string) {
	defer func() {
		if cause := recover(); cause != nil && cause != any(errWorldCrash) {
			panic(cause)
		}
	}()
	_ = execute(context.Background(), operations.Operation{ID: kind + r.id, Kind: kind, ResourceID: r.id})
}

func (r removalRun) instance() operations.Instance {
	r.t.Helper()
	instance, err := r.store.Instance(context.Background(), r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	return instance
}

func (r removalRun) planDrain(phase int) {
	r.t.Helper()
	instance := r.instance()
	if !instance.State.CanTransitionTo(operations.StateDraining) {
		return
	}
	if instance.State.Provisioning() {
		phase = operations.DrainPhaseProvisionStalled
	}
	id := "drain-" + r.id
	if _, _, err := r.store.Transition(context.Background(), operations.Transition{InstanceID: r.id, ExpectedState: instance.State,
		ExpectedVersion: instance.Version, NextState: operations.StateDraining, DrainPhase: phase,
		Operation: operations.Operation{ID: id, IdempotencyKey: id, EffectKey: id, Kind: lifecycle.OperationDrain, ResourceID: r.id,
			Payload: []byte(`{}`), AvailableAt: time.Now().UTC()}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r removalRun) finishJob() {
	if r.world.busy != 0 {
		r.world.forget(r.world.busy) // a one-time runner leaves with its job
		r.world.busy, r.world.listener = 0, 0
	}
}

func (r removalRun) step() {
	w := r.world
	switch w.random.IntN(6) {
	case 0, 1:
		if !r.instance().State.TearingDown() {
			r.attempt(r.provision.Execute, lifecycle.OperationProvision)
			w.replaced = w.replaced || r.instance().State.TearingDown()
		}
	case 2:
		if w.busy == 0 && w.listener != 0 && w.registered(w.listener) {
			w.busy = w.listener
		}
	case 3:
		if w.random.IntN(3) == 0 {
			r.finishJob()
		}
	case 4:
		if r.helps() && !r.instance().State.Provisioning() {
			r.attempt(r.endHelper, "end")
		} else if w.random.IntN(3) == 0 {
			r.planDrain([]int{operations.DrainPhaseEvent, operations.DrainPhaseStalledAssignment,
				operations.DrainPhaseLingeringRunner}[w.random.IntN(3)])
		}
	case 5:
		if r.instance().State.TearingDown() {
			r.attempt(r.drain.Execute, lifecycle.OperationDrain)
		}
	}
}

func newRemovalRun(t *testing.T, store *sqlite.Store, seed uint64) removalRun {
	t.Helper()
	w := &removalWorld{random: rand.New(rand.NewPCG(seed, 115)), faults: true, names: map[string]int64{}, configured: map[int64]bool{}, nextID: 100, set: 7,
		power: domain.InstancePowerStopped, container: seed%4 < 2}
	helps, job := int64(0), operations.PreassignedRequestIDFloor|int64(seed+1)
	if seed%2 == 1 {
		w.set, helps, job = helpedSet, helpedSet, int64(seed+1)
	}
	set, err := githubscaleset.NewScaleSet(githubscaleset.ScaleSetConfig{Messages: w, JIT: w, Runners: w, ScaleSetID: 7})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("trf-small-%d", seed)
	if err := store.CreateInstance(context.Background(), operations.Instance{ID: id, Repo: "owner/repo", Platform: domain.PlatformLinux,
		Profile: "small", Route: "linux-small", Resources: domain.Resources{CPU: 1, MemoryMB: 2048, Slots: 1},
		Demand: domain.DemandKey{Repo: "owner/repo", RunID: 1, Attempt: 1, JobID: job}, HelpsSet: helps, State: operations.StatePlanned, Version: 1,
		Ownership: operations.Ownership{ControllerID: "controller", ResourceID: id, OperationID: "spawn"}}); err != nil {
		t.Fatal(err)
	}
	router := lifecycle.ControlRouter{State: store, Demand: removalEvidence{helps: helps != 0}, Sources: map[lifecycle.SourceKey]lifecycle.SourceBinding{
		{Repo: "owner/repo", Profile: "small"}: {StoreKey: 1, Source: set}}}
	immediately := func(time.Duration) <-chan time.Time {
		ready := make(chan time.Time, 1)
		ready <- time.Time{}
		return ready
	}
	return removalRun{t: t, world: w, store: store, id: id,
		provision: lifecycle.ProvisionExecutor{State: store, VM: w, Ready: w, Registration: router, Bootstrap: w, ContainerGuest: w.container,
			Bases: map[domain.Platform]string{domain.PlatformLinux: "linux-base"}},
		drain:   lifecycle.DrainExecutor{State: store, VM: w, Control: router, After: immediately},
		helpers: lifecycle.HelpingGuests{Store: store, Control: router, Report: func(string, string) {}}}
}

func TestNoGuestIsStoppedWhileAJobRunsOnIt(t *testing.T) {
	t.Parallel()
	const parts, seeds = 8, 50
	for part := range uint64(parts) {
		t.Run(strconv.FormatUint(part, 10), func(t *testing.T) {
			t.Parallel()
			store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "private", "fleet.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			// The provision that a replaced guest's drain waits for; one stands for all.
			if _, err := store.ApplyPlan(context.Background(), operations.Plan{ID: "plan", CreatedAt: time.Now(), Scheduler: operations.SchedulerState{Version: 1},
				Operations: []operations.Operation{{ID: "spawn", IdempotencyKey: "spawn", EffectKey: "spawn", Kind: lifecycle.OperationProvision,
					ResourceID: "guest", Payload: []byte(`{}`), AvailableAt: time.Now()}}}); err != nil {
				t.Fatal(err)
			}
			worked, protected, replaced := 0, 0, 0
			for seed := part * seeds; seed < (part+1)*seeds; seed++ {
				run := newRemovalRun(t, store, seed)
				hadJob, drained := run.run(seed)
				worked += hadJob
				protected += drained
				if run.world.replaced {
					replaced++
				}
			}
			// The faults must reach the state the property is about, or it proves nothing.
			if worked < seeds/4 || protected == 0 || replaced == 0 {
				t.Fatalf("too few runs reached a job (%d), a drain beside one (%d) or a replaced container (%d)", worked, protected, replaced)
			}
		})
	}
}

// run reports, as zero or one, whether a job ran and whether a drain met one.
func (r removalRun) run(seed uint64) (hadJob, drained int) {
	r.t.Helper()
	for step := range 60 {
		r.step()
		if r.world.violation != "" {
			r.t.Fatalf("seed %d, step %d: %s", seed, step, r.world.violation)
		}
		if r.world.busy != 0 {
			hadJob = 1
			if guest := r.instance(); guest.State.TearingDown() {
				if r.helps() && guest.DrainPhase != operations.DrainPhaseProvisionStalled {
					r.t.Fatalf("seed %d, step %d: a helping guest drains under its job", seed, step)
				}
				drained = 1
			}
		}
	}
	// Once GitHub answers and the job is over, the guest and its runner go. A
	// registration whose answer was lost may stay: no guest ever had its
	// configuration, so it takes nothing, and GitHub expires it.
	r.world.faults = false
	r.finishJob()
	for range 3 {
		r.attempt(r.provision.Execute, lifecycle.OperationProvision)
		if r.helps() {
			r.attempt(r.endHelper, "end")
		} else {
			r.planDrain(operations.DrainPhaseLingeringRunner)
		}
		r.attempt(r.drain.Execute, lifecycle.OperationDrain)
	}
	if state := r.instance().State; state != operations.StateDeleted {
		r.t.Fatalf("seed %d: guest ended %s", seed, state)
	}
	for _, id := range r.world.names {
		if r.world.configured[id] {
			r.t.Fatalf("seed %d: runner %d outlived its guest on GitHub", seed, id)
		}
	}
	return hadJob, drained
}
