package scalesetaudit

import (
	"testing"
	"time"
)

// An audit takes time, and nobody knows when in it GitHub counted. Two audits are
// as far apart as the first one's end and the second one's start, and a reading
// speaks only for a job that came before the audit began.
func TestASlowAuditDoesNotAgeAZero(t *testing.T) {
	start := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	idle := Result{ScaleSets: []ScaleSet{{Scope: "owner", ID: 2}}}
	key := Key{Scope: "owner", ID: 2}
	audit := func(from, to time.Duration) Span { return Span{Started: start.Add(from), Ended: start.Add(to)} }
	readings := TrackUnassigned(nil, idle, audit(0, 20*time.Second))
	readings = TrackUnassigned(readings, idle, audit(TakeBack+20*time.Second, TakeBack+30*time.Second))
	if since := StoodSince(readings[key]); !since.IsZero() {
		t.Fatalf("five minutes apart at most, but the zero stands since %s", since)
	}
	readings = TrackUnassigned(readings, idle, audit(TakeBack+21*time.Second, TakeBack+31*time.Second))
	if since := StoodSince(readings[key]); !since.Equal(start) {
		t.Fatalf("zero since %s, want the first audit's start", since)
	}
	readings = TrackUnassigned(readings, idle, audit(2*TakeBack+31*time.Second, 2*TakeBack+40*time.Second))
	if since := StoodSince(readings[key]); !since.Equal(start.Add(TakeBack+20*time.Second)) || len(readings[key]) != 3 {
		t.Fatalf("zero since %s with %d readings, want the second audit's start and the first one gone", since, len(readings[key]))
	}
	for _, assigned := range []int{1, -1} { // a count below zero is no count
		other := Result{ScaleSets: []ScaleSet{{Scope: "owner", ID: 2, Assigned: assigned}}}
		if kept := TrackUnassigned(readings, other, audit(time.Hour, time.Hour)); len(kept) != 0 {
			t.Fatalf("a set with %d assigned jobs keeps its run of zeros: %v", assigned, kept)
		}
	}
}
