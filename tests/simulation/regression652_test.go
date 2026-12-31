package simulation_test

import "testing"

// The nightly simulation of 2026-12-31, seed 305: in the tick in which a reserved Linux
// job started, a macOS builder took the room of an older Linux job.
func TestIssue652AStartedJobGivesItsPlaceToNobody(t *testing.T) {
	t.Parallel()
	cfg := tieredWorld()
	trace := simTrace{Seed: 305, Config: cfg.Name, Ticks: 100, Events: []simEvent{
		{Tick: 4, Kind: eventArrive, Repo: "b/repo", Profile: "large", Event: "schedule"},
		{Tick: 4, Kind: eventArrive, Repo: "b/repo", Profile: "xl", Event: "pull_request"},
		{Tick: 9, Kind: eventArrive, Repo: "a/repo", Profile: "small", Event: "pull_request"},
		{Tick: 10, Kind: eventUnstoppableGuest, Count: 1},
		{Tick: 12, Kind: eventArrive, Repo: "ops/fleet", Profile: "large", Event: "schedule"},
		{Tick: 12, Kind: eventArrive, Repo: "a/repo", Profile: "xl", Event: "push"},
		{Tick: 12, Kind: eventArrive, Repo: "ops/fleet", Profile: "medium", Event: "pull_request"},
		{Tick: 13, Kind: eventArrive, Repo: "b/repo", Profile: "small", Event: "schedule"},
		{Tick: 15, Kind: eventArrive, Repo: "ops/fleet", Profile: "builder", Event: "schedule"},
		{Tick: 21, Kind: eventRunnerRefused, Count: 6},
	}}
	if findings := runTrace(t, cfg, trace); len(findings) > 0 {
		t.Fatalf("seed 305 reduced replay: %s", findings[0])
	}
}
