package scheduler

import (
	"reflect"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
)

// A reserved Linux job starts, and the macOS pass runs in the same tick. The oldest Linux
// job still waiting is the `xl`, so the younger builder must not take its room. The started
// job stayed in the queue as well, and the fair share gave its place there to the `small`
// of another scope, which then hid the `xl`.
func TestAJobStartedThisTickKeepsNoPlaceInTheQueue(t *testing.T) {
	started := demand("a/repo", 1, 20*time.Minute, "small")
	waiting := demand("a/repo", 2, 19*time.Minute, "small")
	waiting.Profile = "xl"
	builder := demand("mac-a", 4, 17*time.Minute, "builder")
	in := oversizedRemainderInput(oversizedRemainderConfig(),
		[]domain.Demand{started, waiting, demand("b/repo", 3, 18*time.Minute, "small"), builder}, nil)
	in.Host.Value.Available = in.Host.Value.Capacity
	in.Prior.Reservation = &domain.Reservation{Demand: started.Key, Profile: started.Profile,
		Resources: in.Config.Profiles[started.Profile].Resources, Since: testNow.Add(-time.Minute)}

	if got := spawnedKeys(PlanTick(in)); !reflect.DeepEqual(got, []domain.DemandKey{started.Key}) {
		t.Fatalf("started %v, want only %v: the builder takes the room of the older %v", got, started.Key, waiting.Key)
	}

	// Without the older `xl` the builder starts beside the waiting `small`.
	in.Demands.Value = []domain.Demand{started, in.Demands.Value[2], builder}
	if got := spawnedKeys(PlanTick(in)); !reflect.DeepEqual(got, []domain.DemandKey{started.Key, builder.Key}) {
		t.Fatalf("started %v, want %v and %v", got, started.Key, builder.Key)
	}
}
