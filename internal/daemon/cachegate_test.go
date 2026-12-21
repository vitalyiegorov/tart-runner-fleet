package daemon

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/cachegate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/telemetry"
)

func gateTestHealth(t *testing.T) *telemetry.Health {
	t.Helper()
	health, err := telemetry.NewHealth(wallClock{}, telemetry.HealthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	return health
}

func TestANodeWithNoGateGetsNoVerifierAndAKnownPosture(t *testing.T) {
	health := gateTestHealth(t)
	if gate := newCacheGate(context.Background(), config.Config{}, health, time.Now, nil, instant, nil); gate != nil {
		t.Fatalf("gate = %v", gate)
	}
	snapshot := health.Snapshot()
	if !snapshot.CacheGatePublished || snapshot.CacheGate.URL != "" {
		t.Fatalf("%+v", snapshot.CacheGate)
	}
	bootstrapper := lifecycle.StdinBootstrapper{}
	if got := withCacheGate(bootstrapper, nil, nil, config.CacheGate{}).(lifecycle.StdinBootstrapper); got.Gate != nil || got.NPM != nil {
		t.Fatal("a node with no gate got one")
	}
}

// TestAnUnreachableGateIsPublishedAsUnverifiedBeforeAnyLaunch uses a port nothing
// listens on: the doctor row must be true before the first guest asks.
func TestAnUnreachableGateIsPublishedAsUnverifiedBeforeAnyLaunch(t *testing.T) {
	health := gateTestHealth(t)
	at := time.Unix(100, 0)
	cfg := config.Config{CacheGate: config.CacheGate{URL: "http://127.0.0.1:1/",
		PublicKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}}
	gate := newCacheGate(context.Background(), cfg, health, func() time.Time { return at }, nil, instant, nil)
	snapshot := health.Snapshot()
	if !snapshot.CacheGatePublished || snapshot.CacheGate.Verified || !snapshot.CacheGate.ProbedAt.Equal(at) ||
		snapshot.CacheGate.URL != cfg.CacheGate.URL {
		t.Fatalf("%+v", snapshot.CacheGate)
	}
	if gate.Verified(context.Background()) {
		t.Fatal("verified")
	}
	if got := withCacheGate(lifecycle.StdinBootstrapper{}, gate, nil, config.CacheGate{}).(lifecycle.StdinBootstrapper); got.Gate == nil || got.NPM != nil {
		t.Fatal("the bootstrapper did not get the gate")
	}
}

// TestAnUnparseableGateFailsClosed: only reachable past Validate by a bug, and it
// must still read as not ours.
func TestAnUnparseableGateFailsClosed(t *testing.T) {
	cfg := config.Config{CacheGate: config.CacheGate{URL: "http://bad host/", PublicKey: "bad"}}
	if newCacheGate(context.Background(), cfg, gateTestHealth(t), time.Now, nil, instant, nil).Verified(context.Background()) {
		t.Fatal("verified")
	}
}

type otherBootstrapper struct{ lifecycle.Bootstrapper }

func TestANodeWithNoNPMRegistryGetsNoRoute(t *testing.T) {
	health := gateTestHealth(t)
	cfg := config.Config{CacheGate: config.CacheGate{URL: "http://127.0.0.1:1/", PublicKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}}
	if route := newNPMRoute(context.Background(), cfg, health, time.Now, nil); route != nil {
		t.Fatalf("route = %+v", route)
	}
	if snapshot := health.Snapshot(); snapshot.CacheGate.NPMRegistry != "" {
		t.Fatalf("%+v", snapshot.CacheGate)
	}
}

// TestAnNPMRouteReachesBothKindsOfGuestAndPublishesItsAnswer: Omarchy's Podman guests
// and the Macs' Tart guests are the same path, unlike the results rewrite.
func TestAnNPMRouteReachesBothKindsOfGuestAndPublishesItsAnswer(t *testing.T) {
	at := time.Unix(100, 0)
	const registry = "http://host.containers.internal:3017/npm/"
	cfg := config.Config{CacheGate: config.CacheGate{URL: "http://127.0.0.1:1/",
		PublicKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", NPMRegistry: registry}}
	health := gateTestHealth(t)
	gate := newCacheGate(context.Background(), cfg, health, func() time.Time { return at }, nil, instant, nil)
	route := newNPMRoute(context.Background(), cfg, health, func() time.Time { return at }, nil)
	if route == nil || route.Registry != registry || route.Host != "host.containers.internal" {
		t.Fatalf("route = %+v", route)
	}
	if route.Ready.Verified(context.Background()) {
		t.Fatal("a port nothing listens on read as ready")
	}
	snapshot := health.Snapshot()
	if snapshot.CacheGate.NPMRegistry != registry || snapshot.CacheGate.NPMReady || !snapshot.CacheGate.Container {
		t.Fatalf("%+v", snapshot.CacheGate)
	}
	got := withCacheGate(lifecycle.StdinBootstrapper{ContainerGuest: true}, gate, route, config.CacheGate{}).(lifecycle.StdinBootstrapper)
	if got.Gate == nil || got.NPM != route || !got.ContainerGuest {
		t.Fatalf("%+v", got)
	}
}

func TestATartRegistryIsNotAContainerGate(t *testing.T) {
	const registry = "http://192.168.1.64:3017/npm/"
	cfg := config.Config{CacheGate: config.CacheGate{URL: "http://127.0.0.1:1/",
		PublicKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", NPMRegistry: registry}}
	health := gateTestHealth(t)
	route := newNPMRoute(context.Background(), cfg, health, time.Now, nil)
	if route == nil || route.Host != "192.168.1.64" {
		t.Fatalf("route = %+v", route)
	}
	if health.Snapshot().CacheGate.Container {
		t.Fatal("a Tart node read as a container node")
	}
}

// TestARoamingGateReachesTheBootstrapper: a node that names its own forwarding gate
// hands it, with its LAN gate, to every launch.
func TestARoamingGateReachesTheBootstrapper(t *testing.T) {
	cfg := config.Config{CacheGate: config.CacheGate{URL: "http://192.168.1.64:3017/",
		PublicKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", RoamingURL: "http://192.168.64.1:3017"}}
	health := gateTestHealth(t)
	newCacheGate(context.Background(), cfg, health, time.Now, func(context.Context, string) (int, []byte, error) {
		return 0, nil, errors.New("off the LAN")
	}, instant, nil)
	if got := health.Snapshot().CacheGate; got.Verified || got.Roaming != cfg.CacheGate.RoamingURL {
		t.Fatalf("%+v", got)
	}
	got := withCacheGate(lifecycle.StdinBootstrapper{}, publishedGate{}, nil, cfg.CacheGate).(lifecycle.StdinBootstrapper)
	if got.Roaming != cfg.CacheGate.RoamingURL || got.Home != cfg.CacheGate.URL {
		t.Fatalf("%+v", got)
	}
}

func TestAnotherBootstrapperIsLeftAlone(t *testing.T) {
	other := otherBootstrapper{}
	if got := withCacheGate(other, publishedGate{}, nil, config.CacheGate{}); got != lifecycle.Bootstrapper(other) {
		t.Fatalf("got %T", got)
	}
}

// TestAMacNodeProvesItsGateThroughAppleCurl is issue #537: macOS Local Network
// privacy answered the launchd agent's own proof with "no route to host" while the
// gate was healthy, so every Mac guest fell back to GitHub and lost its artifacts.
func TestAMacNodeProvesItsGateThroughAppleCurl(t *testing.T) {
	if newDependencies("darwin").gateFetch == nil {
		t.Fatal("a macOS node proves its gate through its own LAN connection")
	}
	if newDependencies("linux").gateFetch != nil {
		t.Fatal("a Linux node gained a curl dependency it does not need")
	}
}

// TestAFailedProofIsLoggedWithItsCause is issue #537: the doctor row said only that
// the gate did not prove itself, and nothing recorded why.
func TestAFailedProofIsLoggedWithItsCause(t *testing.T) {
	cfg := config.Config{CacheGate: config.CacheGate{URL: "http://127.0.0.1:1/",
		PublicKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}}
	var logged []any
	warn := func(_ string, args ...any) { logged = append(logged, args...) }
	refused := func(context.Context, string) (int, []byte, error) {
		return 0, nil, errors.New("connect: no route to host")
	}
	gate := newCacheGate(context.Background(), cfg, gateTestHealth(t), time.Now, refused, instant, warn)
	if gate.Verified(context.Background()) {
		t.Fatal("verified")
	}
	if !strings.Contains(fmt.Sprint(logged...), "no route to host") {
		t.Fatalf("logged %v", logged)
	}
}

// instant fires every backoff at once.
func instant(time.Duration) <-chan time.Time { return (&proofClock{}).after(0) }

// proofClock fires every backoff at once and records the waits asked for, so a
// retried proof costs no wall time.
type proofClock struct{ waits []time.Duration }

func (c *proofClock) after(wait time.Duration) <-chan time.Time {
	c.waits = append(c.waits, wait)
	fired := make(chan time.Time, 1)
	fired <- time.Time{}
	return fired
}

// signingFetch answers each identity challenge as a gate holding the returned key
// would, after failing the first failures attempts with "no route to host".
func signingFetch(t *testing.T, failures int) (cachegate.Fetch, ed25519.PublicKey, *int) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	return func(_ context.Context, target string) (int, []byte, error) {
		calls++
		if calls <= failures {
			return 0, nil, errors.New("dial tcp 192.168.1.64:3017: connect: no route to host")
		}
		parsed, err := url.Parse(target)
		if err != nil {
			return 0, nil, err
		}
		nonce, err := hex.DecodeString(parsed.Query().Get("nonce"))
		if err != nil {
			return 0, nil, err
		}
		body, err := json.Marshal(map[string][]byte{"signature": ed25519.Sign(private, append([]byte("trf-cache-gate-identity-v1:"), nonce...))})
		return http.StatusOK, body, err
	}, public, &calls
}

func provenGateConfig(public ed25519.PublicKey) config.Config {
	return config.Config{CacheGate: config.CacheGate{URL: "http://192.168.1.64:3017/", PublicKey: cachegate.PublicKeyString(public)}}
}

// TestStartupSeedsTheGateRowWithOneProbe: the daemon's start only seeds the doctor
// row, so it probes once and logs the cause (issue #538); every launch proves again.
func TestStartupSeedsTheGateRowWithOneProbe(t *testing.T) {
	fetch, public, calls := signingFetch(t, 1)
	clock := &proofClock{}
	var logged []string
	warn := func(message string, args ...any) { logged = append(logged, message+" "+fmt.Sprint(args...)) }
	health := gateTestHealth(t)
	// The startup row is one probe, so the daemon does not wait out the schedule.
	gate := newCacheGate(context.Background(), provenGateConfig(public), health, time.Now, fetch, clock.after, warn)
	if health.Snapshot().CacheGate.Verified || *calls != 1 || len(clock.waits) != 0 {
		t.Fatalf("startup: calls = %d, waits = %v, row = %+v", *calls, clock.waits, health.Snapshot().CacheGate)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "no route to host") || !strings.Contains(logged[0], "192.168.1.64:3017") {
		t.Fatalf("logged %q", logged)
	}
	// The next launch proves the gate, and the row follows it.
	if !gate.Verified(context.Background()) || !health.Snapshot().CacheGate.Verified {
		t.Fatalf("a launch did not prove the gate: calls = %d", *calls)
	}
}

// TestALaunchRetriesALostProof is issue #538: macmini's daemon failed a single identity
// probe and its guest went to GitHub's results service, so a workflow mixing that guest
// with LAN guests lost its artifacts. A launch retries a lost probe after a short wait.
func TestALaunchRetriesALostProof(t *testing.T) {
	fetch, public, calls := signingFetch(t, 1)
	clock := &proofClock{}
	cfg := provenGateConfig(public)
	gate := publishedGate{verifier: cachegate.Verifier{Gate: gateAddress(cfg.CacheGate.URL), Public: public, Fetch: fetch},
		url: cfg.CacheGate.URL, health: gateTestHealth(t), now: time.Now, after: clock.after}
	if !gate.Verified(context.Background()) || *calls != 2 || fmt.Sprint(clock.waits) != fmt.Sprint(gateProofBackoff[:1]) {
		t.Fatalf("calls = %d, waits = %v", *calls, clock.waits)
	}
}

// TestAShortLaunchDeadlineKeepsTheSingleProbe: a retry never spends the part of the
// launch's deadline the fallback and bootstrap need, so tartControlTimeoutSeconds: 5 behaves as
// before the retry existed.
func TestAShortLaunchDeadlineKeepsTheSingleProbe(t *testing.T) {
	fetch, public, calls := signingFetch(t, 1_000)
	clock := &proofClock{}
	cfg := provenGateConfig(public)
	gate := publishedGate{verifier: cachegate.Verifier{Gate: gateAddress(cfg.CacheGate.URL), Public: public, Fetch: fetch},
		url: cfg.CacheGate.URL, health: gateTestHealth(t), now: time.Now, after: clock.after}
	// With the context still live, only the reserve can stop the retry.
	short, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if gate.Verified(short) || *calls != 1 || len(clock.waits) != 0 {
		t.Fatalf("5 s deadline: calls = %d, waits = %v", *calls, clock.waits)
	}
	*calls = 0
	long, cancelLong := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancelLong()
	if gate.Verified(long) || *calls != len(gateProofBackoff)+1 {
		t.Fatalf("45 s deadline: calls = %d, waits = %v", *calls, clock.waits)
	}
}

// TestALateBackoffTimerRechecksTheReserve: a wait that fires late can leave less
// than the reserve, so the deadline is measured again before the next proof.
func TestALateBackoffTimerRechecksTheReserve(t *testing.T) {
	fetch, public, calls := signingFetch(t, 1_000)
	cfg := provenGateConfig(public)
	late := func(time.Duration) <-chan time.Time {
		time.Sleep(400 * time.Millisecond)
		fired := make(chan time.Time, 1)
		fired <- time.Time{}
		return fired
	}
	gate := publishedGate{verifier: cachegate.Verifier{Gate: gateAddress(cfg.CacheGate.URL), Public: public, Fetch: fetch},
		url: cfg.CacheGate.URL, health: gateTestHealth(t), now: time.Now, after: late}
	// Enough for the first 250 ms wait, not once the timer fires 400 ms in.
	ctx, cancel := context.WithTimeout(context.Background(),
		gateProofBackoff[0]+cachegate.VerifyTimeout+gateProofReserve+50*time.Millisecond)
	defer cancel()
	if gate.Verified(ctx) || *calls != 1 {
		t.Fatalf("calls = %d", *calls)
	}
}

// TestAGateThatNeverAnswersFailsAfterABoundedRetry: a gate really down still sends
// guests elsewhere, after every attempt, each wait drawn from the fixed schedule, and
// the whole retry fits well inside a launch's bootstrap deadline.
func TestAGateThatNeverAnswersFailsAfterABoundedRetry(t *testing.T) {
	fetch, public, calls := signingFetch(t, 1_000)
	clock := &proofClock{}
	var logged int
	health := gateTestHealth(t)
	gate := newCacheGate(context.Background(), provenGateConfig(public), health, time.Now, fetch, clock.after,
		func(string, ...any) { logged++ })
	*calls, logged = 0, 0
	if gate.Verified(context.Background()) || health.Snapshot().CacheGate.Verified {
		t.Fatal("a gate that never answered was proven")
	}
	if *calls != len(gateProofBackoff)+1 || logged != *calls || fmt.Sprint(clock.waits) != fmt.Sprint(gateProofBackoff) {
		t.Fatalf("calls = %d, logged = %d, waits = %v", *calls, logged, clock.waits)
	}
	var total time.Duration
	for _, wait := range gateProofBackoff {
		total += wait
	}
	if worst := total + time.Duration(len(gateProofBackoff)+1)*2*time.Second; worst > 10*time.Second {
		t.Fatalf("a dead gate can hold a launch for %v", worst)
	}
}

// TestALaunchCancelledDuringBackoffStopsRetrying: the launch's own deadline wins.
func TestALaunchCancelledDuringBackoffStopsRetrying(t *testing.T) {
	fetch, public, calls := signingFetch(t, 1_000)
	cfg := provenGateConfig(public)
	never := func(time.Duration) <-chan time.Time { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	gate := publishedGate{verifier: cachegate.Verifier{Gate: gateAddress(cfg.CacheGate.URL), Public: public, Fetch: fetch},
		url: cfg.CacheGate.URL, health: gateTestHealth(t), now: time.Now, after: never}
	if gate.Verified(ctx) || *calls != 1 {
		t.Fatalf("calls = %d", *calls)
	}
}
