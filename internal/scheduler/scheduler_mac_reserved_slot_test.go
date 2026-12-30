package scheduler

import (
	"slices"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
)

// A Linux job of c/repo is reserved, and c/repo may run one more job. Whichever pass
// starts macOS work, a younger macOS job of c/repo leaves that slot alone, and an older
// one takes it, because it goes first (issue #627).
func TestIssue627TheReservedSlotIsKeptFromYoungerMacJobsOnly(t *testing.T) {
	base := oversizedRemainderConfig()
	job := func(repo string, id int64, age time.Duration, profile domain.ProfileID) domain.Demand {
		return profileDemand(base, repo, id, age, profile)
	}
	live := func(repo string, profile domain.ProfileID, state domain.InstanceState) []domain.Instance {
		guest := liveInstance(base, "live", repo, profile)
		guest.State = state
		return []domain.Instance{guest}
	}
	base.Profiles["signer"] = domain.Profile{ID: "signer", Platform: domain.PlatformMacOS, Route: "macos-signer",
		Resources: domain.Resources{CPU: 2, MemoryMB: 4_096, Slots: 1}, MaxActive: 1}
	base.Profiles["wide"] = domain.Profile{ID: "wide", Platform: domain.PlatformLinux, Route: "tiered",
		Resources: domain.Resources{CPU: 8, MemoryMB: 8_192, Slots: 1}}
	for name, test := range map[string]struct {
		head     domain.Demand
		reserved domain.ProfileID
		live     []domain.Instance
		free     domain.Resources
		// limit leaves c/repo one slot beside its guest, or beside the head if that is its own.
		limit int
	}{
		"behind a macOS head that does not fit": {job("a/repo", 1, 20*time.Minute, "builder"), "large",
			live("c/repo", "builder", domain.InstanceRunning), domain.Resources{CPU: 4, MemoryMB: 7_500, Slots: 4}, 2},
		"beside a handoff to macOS": {job("a/repo", 1, 20*time.Minute, "builder"), "large",
			live("c/repo", "xl", domain.InstanceRunning), domain.Resources{CPU: 4, MemoryMB: 7_500, Slots: 4}, 2},
		"with a macOS head that starts": {job("a/repo", 1, 20*time.Minute, "maestro"), "xl",
			live("c/repo", "small", domain.InstanceRunning), domain.Resources{CPU: 9, MemoryMB: 15_500, Slots: 4}, 2},
		"after a drain of idle Linux guests": {job("a/repo", 1, 20*time.Minute, "maestro"), "xl",
			live("a/repo", "wide", domain.InstanceOnlineIdle), domain.Resources{CPU: 10, MemoryMB: 15_500, Slots: 4}, 1},
		"beside a Linux head that starts": {job("c/repo", 1, 20*time.Minute, "xl"), "xl",
			nil, domain.Resources{CPU: 10, MemoryMB: 24_576, Slots: 4}, 2},
	} {
		for age, admitted := range map[time.Duration]bool{12 * time.Minute: false, 18 * time.Minute: true} {
			cfg := base
			cfg.RepoCaps = map[string]int{"a/repo": 4, "c/repo": test.limit}
			reserved := job("c/repo", 2, 15*time.Minute, test.reserved)
			macJob := job("c/repo", 3, age, "maestro")
			other := job("a/repo", 4, 10*time.Minute, "signer")
			in := oversizedRemainderInput(cfg, []domain.Demand{test.head, reserved, macJob, other}, test.live)
			in.Host.Value.Available = test.free
			in.Prior.Reservation = &domain.Reservation{Demand: reserved.Key, Profile: reserved.Profile, Resources: cfg.Profiles[reserved.Profile].Resources}
			plan := PlanTick(in)
			if test.head.Profile == "builder" && !admitted && !slices.Contains(spawnedKeys(plan), other.Key) {
				t.Errorf("%s: the refused job ended the pass for a job that fits: %v", name, spawnedKeys(plan))
			}
			if containsDrain(plan.Operations) != (test.live != nil && test.live[0].State == domain.InstanceOnlineIdle) {
				t.Errorf("%s: drains %v", name, plan.Operations)
			}
			if got := slices.Contains(spawnedKeys(plan), macJob.Key); got != admitted {
				t.Errorf("%s: a macOS job of %s beside a reserved one of 15m was admitted = %t, want %t: %v, reservation %v",
					name, age, got, admitted, spawnedKeys(plan), plan.Next.Reservation)
			}
		}
	}
}

// The slot is kept from one repository only, only while the reserved job waits, and a job
// that is refused for it does not end the pass for a job of another profile.
func TestIssue627AKeptSlotStopsNobodyElse(t *testing.T) {
	cfg := oversizedRemainderConfig()
	cfg.RepoCaps = map[string]int{"a/repo": 1, "c/repo": 2}
	cfg.Profiles["signer"] = domain.Profile{ID: "signer", Platform: domain.PlatformMacOS, Route: "macos-signer",
		Resources: domain.Resources{CPU: 2, MemoryMB: 4_096, Slots: 1}, MaxActive: 1}
	older, reserved := profileDemand(cfg, "c/repo", 1, 20*time.Minute, "xl"), profileDemand(cfg, "c/repo", 2, 15*time.Minute, "xl")
	younger := profileDemand(cfg, "c/repo", 3, 12*time.Minute, "maestro")
	admitted := func(demands ...domain.Demand) []domain.DemandKey {
		in := oversizedRemainderInput(cfg, demands, nil)
		in.Host.Value.Available = domain.Resources{CPU: 10, MemoryMB: 24_576, Slots: 4}
		in.Prior.Reservation = &domain.Reservation{Demand: reserved.Key, Profile: "xl", Resources: cfg.Profiles["xl"].Resources}
		return spawnedKeys(PlanTick(in))
	}
	for _, profile := range []domain.ProfileID{"maestro", "signer"} {
		other := profileDemand(cfg, "a/repo", 4, 10*time.Minute, profile)
		if got := admitted(older, reserved, younger, other); !slices.Equal(got, []domain.DemandKey{older.Key, other.Key}) {
			t.Errorf("a %s of another repository: admitted %v", profile, got)
		}
	}
	cfg.RepoCaps["c/repo"] = 1
	first := profileDemand(cfg, "a/repo", 5, 20*time.Minute, "maestro")
	if got := admitted(first, younger); !slices.Equal(got, []domain.DemandKey{first.Key, younger.Key}) {
		t.Errorf("the reserved job is gone, and admitted was %v", got)
	}
}

// No macOS runner is drained for a job that leaves the slot: a drain cannot free it.
func TestIssue627NoRunnerIsDrainedForAJobThatLeavesTheSlot(t *testing.T) {
	cfg := oversizedRemainderConfig()
	cfg.RepoCaps["c/repo"] = 1
	idle := busyBuilder()
	idle.State = domain.InstanceOnlineIdle
	reserved := profileDemand(cfg, "c/repo", 2, 15*time.Minute, "large")
	in := oversizedRemainderInput(cfg, []domain.Demand{profileDemand(cfg, "a/repo", 1, 20*time.Minute, "builder"), reserved,
		profileDemand(cfg, "c/repo", 3, 12*time.Minute, "maestro")}, []domain.Instance{idle})
	in.Host.Value.Available = domain.Resources{CPU: 4, MemoryMB: 7_500, Slots: 4}
	if plan := PlanTick(in); len(plan.Operations) != 0 || plan.Next.Reservation == nil || plan.Next.Reservation.Demand != reserved.Key {
		t.Fatalf("operations %v, reservation %v, want none and the Linux job's", plan.Operations, plan.Next.Reservation)
	}
}

// The large job reserved after this tick's spawn still needs its room, so the builder has to
// wait for it. It must not end the pass for the smaller maestro.
func TestIssue627AJobThatWaitsForTheReservedRoomStopsNobodyElse(t *testing.T) {
	cfg := oversizedRemainderConfig()
	cfg.RepoCaps = map[string]int{"a/repo": 1, "b/repo": 4, "c/repo": 4}
	first, maestro := profileDemand(cfg, "a/repo", 1, 25*time.Minute, "large"), profileDemand(cfg, "c/repo", 4, 12*time.Minute, "maestro")
	in := oversizedRemainderInput(cfg, []domain.Demand{first, profileDemand(cfg, "a/repo", 2, 20*time.Minute, "large"),
		profileDemand(cfg, "b/repo", 3, 15*time.Minute, "builder"), maestro}, nil)
	in.Host.Value.Available = domain.Resources{CPU: 10, MemoryMB: 24_576, Slots: 4}
	if got, want := spawnedKeys(PlanTick(in)), []domain.DemandKey{first.Key, maestro.Key}; !slices.Equal(got, want) {
		t.Fatalf("spawned %v, want %v", got, want)
	}
}

// Under macOS-exclusive admission a reserved Linux job waits until no macOS job is left. A
// slot kept for it would stop both.
func TestIssue627ExclusiveMacWorkIsNotStoppedByAReservedLinuxJob(t *testing.T) {
	cfg := oversizedRemainderConfig()
	cfg.MacOSExclusive, cfg.RepoCaps["c/repo"] = true, 1
	reserved, macJob := profileDemand(cfg, "c/repo", 2, 15*time.Minute, "large"), profileDemand(cfg, "c/repo", 3, 12*time.Minute, "maestro")
	in := oversizedRemainderInput(cfg, []domain.Demand{reserved, macJob}, nil)
	in.Prior.Reservation = &domain.Reservation{Demand: reserved.Key, Profile: reserved.Profile, Resources: cfg.Profiles["large"].Resources}
	if plan := PlanTick(in); !slices.Contains(spawnedKeys(plan), macJob.Key) {
		t.Fatalf("admitted %v, want the macOS job", spawnedKeys(plan))
	}
}
