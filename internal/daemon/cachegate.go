package daemon

import (
	"context"
	"net/url"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/cachegate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/lifecycle"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/telemetry"
)

// publishedGate asks the gate and tells the doctor row what it answered.
type publishedGate struct {
	verifier cachegate.Verifier
	url      string
	health   *telemetry.Health
	now      func() time.Time
	// container says this node's guests are containers, for which a failed proof
	// rewrites nothing and changes only the npm setting.
	container bool
	// roaming is the node's own gate a guest tries when this one fails its proof.
	roaming string
	// warn records why a proof failed; nil records nothing (issue #537).
	warn func(string, ...any)
	// after is the clock a failed proof waits on before it is asked again (issue #538);
	// nil does not retry.
	after func(time.Duration) <-chan time.Time
}

// gateProofBackoff is the wait before each retry of a failed proof (issue #538). One
// probe lost to a slow or refused connection sent a guest to GitHub's results service,
// and its artifacts out of reach of the run's other guests. Three attempts at the 2 s
// proof timeout and these waits cost a gate that is really down about 7 s.
var gateProofBackoff = []time.Duration{250 * time.Millisecond, 750 * time.Millisecond}

// gateProofReserve is the part of a launch's deadline (tartControlTimeoutSeconds, 45 s by default)
// a retry never spends: the fallback and the runner bootstrap still need it. A retry
// that would leave less is not taken, so a short configured deadline keeps the single
// probe it had before the retry existed.
const gateProofReserve = 20 * time.Second

// Verified asks up to once per gateProofBackoff wait more, and publishes only the
// outcome, so one lost probe neither moves a guest nor flips the doctor row. Every
// failed attempt is logged with its cause. The launch's own deadline ends the retry.
func (g publishedGate) Verified(ctx context.Context) bool {
	return g.publish(ctx, len(gateProofBackoff)+1)
}

// publish proves the gate in at most attempts tries and records the outcome.
func (g publishedGate) publish(ctx context.Context, attempts int) bool {
	err := g.prove(ctx, attempts)
	g.health.SetCacheGate(telemetry.CacheGateMetric{URL: g.url, Verified: err == nil, ProbedAt: g.now(), Container: g.container,
		Roaming: g.roaming})
	return err == nil
}

func (g publishedGate) prove(ctx context.Context, attempts int) error {
	for attempt := 0; ; attempt++ {
		err := g.verifier.Prove(ctx)
		if err == nil {
			return nil
		}
		if g.warn != nil {
			g.warn("cache gate did not prove its identity", "gate", g.url, "attempt", attempt+1, "error", err)
		}
		if attempt+1 >= attempts || g.after == nil || !affords(ctx, gateProofBackoff[attempt]) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-g.after(gateProofBackoff[attempt]):
		}
		// A timer that fired late can leave less than the reserve.
		if !affords(ctx, 0) {
			return err
		}
	}
}

// affords reports whether one more wait and proof still leave gateProofReserve of the
// launch's deadline. A context deadline is wall time, so it is measured on the wall
// clock and never against the injected now.
func affords(ctx context.Context, wait time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= wait+cachegate.VerifyTimeout+gateProofReserve
}

// publishedNPM asks the gate's npm route and tells the doctor row what it answered.
type publishedNPM struct {
	verifier cachegate.Verifier
	registry string
	health   *telemetry.Health
	now      func() time.Time
}

func (n publishedNPM) Verified(ctx context.Context) bool {
	ready := n.verifier.NPMReady(ctx)
	n.health.SetCacheGateNPM(n.registry, ready, n.now())
	return ready
}

// gateAddress reads a value Validate accepted. One that somehow fails verifies nothing.
func gateAddress(raw string) *url.URL {
	gate, _ := url.Parse(raw)
	if gate == nil {
		return &url.URL{}
	}
	return gate
}

// newCacheGate is nil when the node configures no gate. Otherwise it asks once at
// once, so the doctor row is true before the first guest launches. A value Validate
// accepted cannot fail to parse, and one that somehow did verifies nothing.
//
// fetch is how this node reaches its gate, and nil means Go's own client.
func newCacheGate(ctx context.Context, cfg config.Config, health *telemetry.Health, now func() time.Time,
	fetch cachegate.Fetch, after func(time.Duration) <-chan time.Time, warn func(string, ...any)) lifecycle.GateVerifier {
	if cfg.CacheGate == (config.CacheGate{}) {
		health.SetCacheGate(telemetry.CacheGateMetric{})
		return nil
	}
	public, _ := cachegate.ParsePublicKey(cfg.CacheGate.PublicKey)
	published := publishedGate{verifier: cachegate.Verifier{Gate: gateAddress(cfg.CacheGate.URL), Public: public, Fetch: fetch},
		url: cfg.CacheGate.URL, health: health, now: now, container: cfg.CacheGate.NPMHost() == cachegate.NPMContainerHost,
		roaming: cfg.CacheGate.RoamingURL, warn: warn, after: after}
	// The startup row is seeded by one probe: every launch proves the gate again with
	// the retry, so a down gate does not hold the daemon's start for the whole schedule.
	published.publish(ctx, 1)
	return published
}

// newNPMRoute is nil when the node gives its guests no registry, which is the
// default. Otherwise it asks once at once, for the same reason newCacheGate does.
func newNPMRoute(ctx context.Context, cfg config.Config, health *telemetry.Health, now func() time.Time, fetch cachegate.Fetch) *lifecycle.NPMRoute {
	if cfg.CacheGate.NPMRegistry == "" {
		return nil
	}
	ready := publishedNPM{verifier: cachegate.Verifier{Gate: gateAddress(cfg.CacheGate.URL), Fetch: fetch}, registry: cfg.CacheGate.NPMRegistry,
		health: health, now: now}
	ready.Verified(ctx)
	return &lifecycle.NPMRoute{Registry: cfg.CacheGate.NPMRegistry, Host: cfg.CacheGate.NPMHost(), Ready: ready}
}

// withCacheGate gives a node's bootstrapper the gate to ask, the npm route to use and
// the roaming gate to fall back to, with the LAN gate a proven launch returns a guest
// to. Tart and podman guests take the same path, since both start through `exec`.
func withCacheGate(bootstrapper lifecycle.Bootstrapper, gate lifecycle.GateVerifier, npm *lifecycle.NPMRoute,
	cacheGate config.CacheGate) lifecycle.Bootstrapper {
	stdin, ok := bootstrapper.(lifecycle.StdinBootstrapper)
	if !ok || gate == nil {
		return bootstrapper
	}
	stdin.Gate, stdin.NPM, stdin.Roaming, stdin.Home = gate, npm, cacheGate.RoamingURL, cacheGate.URL
	return stdin
}

// appleCurl is the exempt client a macOS node proves its gate through (issue #537).
const appleCurl = "/usr/bin/curl"

// gateFetchFor is how a node on goos reaches its gate. Only macOS needs a client
// other than Go's own: Local Network privacy refuses an ad-hoc signed launchd
// agent's LAN connections, and an Apple platform binary is exempt.
func gateFetchFor(goos string) cachegate.Fetch {
	if goos != "darwin" {
		return nil
	}
	return cachegate.CurlFetch(appleCurl)
}
