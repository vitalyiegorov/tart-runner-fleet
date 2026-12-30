package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
)

type scriptedInventory struct {
	instances domain.Observation[[]domain.Instance]
}

func (i *scriptedInventory) Observe(context.Context) (domain.Observation[[]domain.Instance], domain.Observation[domain.Host]) {
	return i.instances, domain.Fresh(domain.Host{Pressure: domain.HostPressure{AdmissionReason: "swap pressure"}}, time.Time{})
}

// TestAnUnreadInventoryNeverWithdrawsTheSessionsOfARunningGuest replays Omarchy on
// 2026-12-30 (issue #641). Its gate was closed for swap and one guest ran a job. Removing
// another container stalled podman, so for fifteen minutes no tick saw the guest, and the
// tick that then failed to list the containers counted zero of them: an idle node, refused
// for longer than the bound. It withdrew, the guest's completion had no session left to
// arrive on, and the finished guest kept its slot.
func TestAnUnreadInventoryNeverWithdrawsTheSessionsOfARunningGuest(t *testing.T) {
	engine, health := tickerFixture(t)
	start := time.Date(2026, 12, 30, 11, 46, 40, 0, time.UTC)
	now := start
	inventory := &scriptedInventory{}
	engine.Inventory, engine.Now = inventory, func() time.Time { return now }
	source := &fakeYieldSource{}
	ticker := engineTicker{engine: engine, health: health,
		operationCounts: func(context.Context) (int, int, error) { return 0, 0, nil },
		yield:           &sessionYieldController{state: newSessionYieldState(yieldPolicy()), sources: []yieldableSource{source}}}

	fresh := func(guests ...domain.Instance) domain.Observation[[]domain.Instance] {
		return domain.Fresh(guests, start)
	}
	running := domain.Instance{ID: "trf-small-1", Profile: "small", Platform: domain.PlatformLinux, State: domain.InstanceRunning}
	unread := domain.Unavailable[[]domain.Instance]("Tart inventory unavailable")
	for _, step := range []struct {
		minute    int
		instances domain.Observation[[]domain.Instance]
		withdrawn bool
		why       string
	}{
		{0, fresh(running), false, "a running guest"},
		{15, unread, false, "a list nobody could read is no idle node"},
		{20, fresh(), false, "the first tick that proves the node idle starts the clock"},
		{25, unread, false, "an unread tick inside the bound"},
		{29, fresh(), false, "nine minutes of proven idleness"},
		{30, unread, false, "an unread tick at the bound still decides nothing"},
		{31, fresh(), true, "idle for longer than the bound: no unread tick restarted it"},
	} {
		now = start.Add(time.Duration(step.minute) * time.Minute)
		inventory.instances = step.instances
		if err := ticker.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if source.Suspended() != step.withdrawn {
			t.Fatalf("minute %d: withdrawn = %v, want %v: %s", step.minute, source.Suspended(), step.withdrawn, step.why)
		}
	}
}
