package cachegate

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
)

// Replay of ubuntu-vitalii, 2026-12-16 to 2026-12-17, issue #559. The owner ran with
// --write-min-free-bytes 64424509440 and the root filesystem had 59.9 GB free, so
// every upload was refused with a bare "artifact service: Service Unavailable" that
// read like a GitHub outage. The floor is right; the answer must say it is the floor.
const (
	issue559Floor = 64424509440
	issue559Free  = 59_900_000_000
	issue559Cause = "artifact store: disk below write floor (59.9 GB free < 64.4 GB)"
)

func twirpMessage(t *testing.T, w *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	var answer struct{ Code, Msg string }
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return answer.Code, answer.Msg
}

func TestArtifactIssue559FloorRefusalNamesItsCause(t *testing.T) {
	f := newArtifactFixture(t)
	f.budget.floor = issue559Floor
	auth := f.token("123", "r", "j")
	upload := f.create(auth, "r", "j", "e2e-build")
	f.budget.probe = func() (int64, error) { return issue559Free, nil }

	// CreateArtifact, the call upload-artifact makes first.
	w := f.rpc(auth, "CreateArtifact", artifactBody("r", "j", "e2e-report"))
	if code, msg := twirpMessage(t, w); w.Code != http.StatusServiceUnavailable || code != "unavailable" || msg != issue559Cause {
		t.Fatalf("create: %d %s %q", w.Code, code, msg)
	}
	// A block of an artifact created before the disk crossed the floor.
	block := upload + "&comp=block&blockid=" + url.QueryEscape(base64.StdEncoding.EncodeToString([]byte("block-1")))
	w = f.blob(block, http.MethodPut, []byte("zip"))
	if _, msg := twirpMessage(t, w); w.Code != http.StatusServiceUnavailable || msg != issue559Cause {
		t.Fatalf("block: %d %q", w.Code, msg)
	}
	// The forwarding gates relay the owner's answer unchanged.
	owner := httptest.NewServer(f.handler)
	defer owner.Close()
	target, _ := url.Parse(owner.URL)
	forwarded := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPut, block, strings.NewReader("zip"))
	artifactForwarder(target).ServeHTTP(forwarded, request)
	if _, msg := twirpMessage(t, forwarded); forwarded.Code != http.StatusServiceUnavailable || msg != issue559Cause {
		t.Fatalf("forwarded: %d %q", forwarded.Code, msg)
	}
}

// TestArtifactFloorRefusalOfACacheWriteNamesItsCause: the same budget guards the
// Actions cache's signed upload routes, which answered the same bare 503.
func TestArtifactFloorRefusalOfACacheWriteNamesItsCause(t *testing.T) {
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a refused write reached the cache") })
	budget := &writeBudget{floor: issue559Floor, probe: func() (int64, error) { return issue559Free, nil }}
	w := httptest.NewRecorder()
	withArtifacts(next, next, budget, 1, &Counters{}).ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/upload/id?comp=block", strings.NewReader("x")))
	if _, msg := twirpMessage(t, w); w.Code != http.StatusServiceUnavailable || msg != issue559Cause {
		t.Fatalf("%d %q", w.Code, msg)
	}
}

// TestArtifactWriteBudgetSaysWhyItRefused: each refusal names its own cause, and every
// one is still errArtifactSpace, the retryable 503 the toolkit backs off on.
func TestArtifactWriteBudgetSaysWhyItRefused(t *testing.T) {
	for name, c := range map[string]struct {
		free     int64
		err      error
		reserved int64
		size     int64
		want     string
	}{
		"below the floor": {free: issue559Free, size: 1, want: issue559Cause},
		"crossing the floor": {free: 70_000_000_000, reserved: 5_000_000_000, size: 1_000_000_000,
			want: "artifact store: write would cross the disk's write floor (70.0 GB free, 6.0 GB pending, 64.4 GB floor)"},
		"free and floor round alike": {free: 64_400_000_000, size: 1,
			want: "artifact store: disk below write floor (64400000000 bytes free < 64424509440 bytes)"},
		"unreadable":  {err: errArtifactSpace, size: 1, want: "artifact store: free disk space unreadable"},
		"inode floor": {err: errArtifactInodes, size: 1, want: "artifact store: disk below its 5% free-inode floor"},
	} {
		t.Run(name, func(t *testing.T) {
			b := &writeBudget{floor: issue559Floor, reserved: c.reserved, probe: func() (int64, error) { return c.free, c.err }}
			_, err := b.reserve(c.size)
			if err == nil || err.Error() != c.want || !errors.Is(err, errArtifactSpace) || b.refused.Load() != 1 {
				t.Fatalf("err = %v, refused = %d", err, b.refused.Load())
			}
		})
	}
}

// TestArtifactMetricsShowTheFloorBeforeWritesFail is issue #559's second item: an
// operator sees the owner's free space against its floor, not only the refusals
// that start once every upload fails. An unreadable disk exports no free figure
// rather than a zero.
func TestArtifactMetricsShowTheFloorBeforeWritesFail(t *testing.T) {
	budget := &writeBudget{floor: issue559Floor, probe: func() (int64, error) { return 70_000_000_000, nil }}
	counters := &Counters{writeBudget: budget}
	output := counters.render()
	for _, want := range []string{"fleet_cache_gate_write_free_bytes 70000000000\n", "fleet_cache_gate_write_floor_bytes 64424509440\n",
		"fleet_cache_gate_write_refusals_total 0\n"} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q in\n%s", want, output)
		}
	}
	budget.probe = func() (int64, error) { return 0, errArtifactSpace }
	if output = counters.render(); strings.Contains(output, "fleet_cache_gate_write_free_bytes") ||
		!strings.Contains(output, "fleet_cache_gate_write_floor_bytes 64424509440\n") {
		t.Fatalf("an unreadable disk exported a free figure:\n%s", output)
	}
}

// TestArtifactForwarderNamesAnUnreachableOwner: a forwarding gate whose SSH forward
// to the owner is down answered the same bare 503 as a GitHub outage (issue #559).
func TestArtifactForwarderNamesAnUnreachableOwner(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	target, _ := url.Parse(closed.URL)
	closed.Close()
	w := httptest.NewRecorder()
	artifactForwarder(target).ServeHTTP(w, httptest.NewRequest(http.MethodPost, artifactService+"CreateArtifact", strings.NewReader("{}")))
	if _, msg := twirpMessage(t, w); w.Code != http.StatusServiceUnavailable || msg != errArtifactOwnerUnreachable {
		t.Fatalf("%d %q", w.Code, msg)
	}
}

// TestArtifactForwarderKeepsAGuestFailureGeneric: only a failed dial names the owner;
// a guest whose own upload stalls must not send the operator to the SSH forward.
func TestArtifactForwarderKeepsAGuestFailureGeneric(t *testing.T) {
	owner := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.ReadAll(r.Body) }))
	defer owner.Close()
	target, _ := url.Parse(owner.URL)
	w := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, artifactService+"CreateArtifact", iotest.ErrReader(errors.New("guest stalled")))
	artifactForwarder(target).ServeHTTP(w, request)
	if _, msg := twirpMessage(t, w); w.Code != http.StatusServiceUnavailable || msg == errArtifactOwnerUnreachable {
		t.Fatalf("%d %q", w.Code, msg)
	}
}
