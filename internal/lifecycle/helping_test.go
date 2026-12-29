package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/actions/scaleset"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// helpingStore holds one guest and notes what happens to it.
type helpingStore struct {
	memoryState
	drained           []string
	listErr, drainErr error
}

func (s *helpingStore) LiveInstances(context.Context) ([]operations.Instance, error) {
	return []operations.Instance{s.instance}, s.listErr
}

func (s *helpingStore) DrainIdleRunner(_ context.Context, instance operations.Instance) error {
	s.drained = append(s.drained, instance.ID)
	return s.drainErr
}

// Nobody tells this node when a job of another node's set ends, so GitHub's answer
// to the removal decides, and only that.
func TestGitHubDecidesWhenAHelpingGuestEnds(t *testing.T) {
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	busy, down := scaleset.JobStillRunningError, errors.New("connection refused")
	for name, test := range map[string]struct {
		state    operations.State
		own      bool
		unowned  bool
		age      time.Duration
		answer   error
		asked    int
		drained  bool
		after    operations.State
		reported []string
	}{
		"idle after a minute":    {state: operations.StateAssigned, age: time.Minute, asked: 1, drained: true, after: operations.StateAssigned},
		"its job is over":        {state: operations.StateRunning, age: time.Hour, asked: 1, drained: true, after: operations.StateRunning},
		"took a job":             {state: operations.StateAssigned, age: time.Minute, answer: busy, asked: 1, after: operations.StateRunning},
		"still works":            {state: operations.StateRunning, age: time.Hour, answer: busy, asked: 1, after: operations.StateRunning},
		"GitHub does not answer": {state: operations.StateAssigned, age: time.Hour, answer: down, asked: 1, after: operations.StateAssigned, reported: []string{"helping-guest", githubscaleset.ReasonDeregisterFailed}},
		"not surely ours":        {state: operations.StateRunning, unowned: true, age: time.Hour, after: operations.StateRunning, reported: []string{"helping-guest", githubscaleset.ReasonDeregisterFailed}},
		"too young":              {state: operations.StateAssigned, age: time.Minute - 1, after: operations.StateAssigned},
		"still boots":            {state: operations.StateReachable, age: time.Hour, after: operations.StateReachable},
		"drains already":         {state: operations.StateDraining, age: time.Hour, after: operations.StateDraining},
		"this node's own job":    {state: operations.StateRunning, own: true, age: time.Hour, after: operations.StateRunning},
	} {
		t.Run(name, func(t *testing.T) {
			store := &helpingStore{memoryState: memoryState{instance: lifecycleInstance(test.state)}}
			store.instance.UpdatedAt, store.instance.HelpsSet, store.instance.RunnerID = now.Add(-test.age), 12, 41
			if test.own {
				store.instance.HelpsSet = 0
			}
			if test.unowned {
				store.instance.Ownership.OperationID = ""
			}
			source, reported := &fakeScaleControl{err: test.answer}, []string(nil)
			router := ControlRouter{State: store, Sources: map[SourceKey]SourceBinding{
				{Repo: store.instance.Repo, Profile: store.instance.Profile}: {StoreKey: 9, Source: source}}}
			err := HelpingGuests{Store: store, Control: router,
				Report: func(component, reason string) { reported = append(reported, component, reason) }}.End(context.Background(), now)
			if err != nil || source.deregister != test.asked || (len(store.drained) == 1) != test.drained ||
				store.instance.State != test.after || !reflect.DeepEqual(reported, test.reported) {
				t.Fatalf("asked %d times, drained %v, guest %s, reported %v, %v", source.deregister, store.drained, store.instance.State, reported, err)
			}
			if test.asked == 1 && source.removedID != 41 {
				t.Fatalf("asked for runner %d", source.removedID)
			}
		})
	}
}

func TestAHelpingGuestThatMovedIsAskedAgainAndOnlyAFailedWriteIsAnError(t *testing.T) {
	broken := errors.New("disk")
	for name, test := range map[string]struct{ list, drain, want error }{
		"moved meanwhile": {drain: operations.ErrConflict},
		"cannot list":     {list: broken, drain: broken},
		"cannot drain":    {drain: broken, want: broken},
	} {
		t.Run(name, func(t *testing.T) {
			store := &helpingStore{memoryState: memoryState{instance: lifecycleInstance(operations.StateAssigned)}, listErr: test.list, drainErr: test.drain}
			store.instance.HelpsSet = 12
			router := ControlRouter{State: store, Sources: map[SourceKey]SourceBinding{
				{Repo: store.instance.Repo, Profile: store.instance.Profile}: {StoreKey: 9, Source: &fakeScaleControl{}}}}
			if err := (HelpingGuests{Store: store, Control: router}).End(context.Background(), time.Now()); !errors.Is(err, test.want) {
				t.Fatalf("End() = %v, want %v", err, test.want)
			}
		})
	}
}

func TestADaemonThatStopsReportsNoHelpingGuest(t *testing.T) {
	store := &helpingStore{memoryState: memoryState{instance: lifecycleInstance(operations.StateRunning)}}
	store.instance.HelpsSet = 12
	ctx, stop := context.WithCancel(context.Background())
	stop()
	router := ControlRouter{State: store, Sources: map[SourceKey]SourceBinding{
		{Repo: store.instance.Repo, Profile: store.instance.Profile}: {StoreKey: 9, Source: &fakeScaleControl{err: ctx.Err()}}}}
	err := HelpingGuests{Store: store, Control: router, Report: func(component, reason string) { t.Fatal(component, reason) }}.End(ctx, time.Now())
	if !errors.Is(err, context.Canceled) || len(store.drained) != 0 {
		t.Fatalf("End() = %v, drained %v", err, store.drained)
	}
}

func TestAHelpingGuestRegistersInTheOtherNodesSet(t *testing.T) {
	state := &memoryState{instance: lifecycleInstance(operations.StateReachable)}
	state.instance.HelpsSet = 12
	source := &fakeScaleControl{}
	router := ControlRouter{State: state, Sources: map[SourceKey]SourceBinding{
		{Repo: state.instance.Repo, Profile: state.instance.Profile}: {StoreKey: 9, Source: source}}}
	secret, err := router.AcquireAndGenerateJIT(context.Background(), state.instance.Demand.JobID, state.instance.ID, "_work")
	if err != nil || source.jitSet != 12 || source.acquired != 0 {
		t.Fatalf("registered in set %d, acquired job %d here, %v", source.jitSet, source.acquired, err)
	}
	secret.Destroy()
	// Its job has no row here, which must not keep its drain from asking GitHub.
	if unnamed, err := router.StartUnattributed(context.Background(), state.instance); unnamed || err != nil {
		t.Fatalf("StartUnattributed() = %v, %v", unnamed, err)
	}
}
