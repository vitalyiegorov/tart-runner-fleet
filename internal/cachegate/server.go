package cachegate

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// readHeaderTimeout bounds a client that opens a connection and never sends a
// request. There is deliberately no read or write timeout: a cache save or
// restore streams gigabytes and is bounded by the job, not by the gate.
const readHeaderTimeout = 10 * time.Second

// idleTimeout closes a keep-alive connection no request has used for this long.
// A guest's next cache call opens a new one, so nothing waits on it.
const idleTimeout = 2 * time.Minute

// bodyStallTimeout is how long a request body may go without delivering a byte.
// It is a progress bound, not a transfer bound: a multi-gigabyte save that keeps
// sending is never cut, and a client that sends headers and stops is.
var bodyStallTimeout = 60 * time.Second

// refusalLogBurst and refusalLogWindow bound how many refusals are logged.
// Refusals are judged before the cache server verifies a token, so anyone who
// reaches the gate can provoke one; the excess is counted, not written.
const (
	refusalLogBurst  = 60
	refusalLogWindow = time.Minute
)

// now is time.Now; a test replaces it to step the refusal log window.
var now = time.Now

// shutdownGrace is how long a stopping gate lets in-flight transfers finish.
const shutdownGrace = 20 * time.Second

// Handler proxies every request Decide allows to the cache server or to
// GitHub's results service, and answers every other one itself. Refusals are
// logged with the reason, which names the scope; the token is never logged.
func Handler(cache, results *url.URL, logOutput io.Writer) http.Handler {
	return countingHandler(cache, results, nil, logOutput, &Counters{})
}

// countingHandler is Handler counting the bytes of every request it proxies.
// A nil npm means this gate has no npm cache, and its route answers 404.
func countingHandler(cache, results *url.URL, npm *npmCache, logOutput io.Writer, counters *Counters) http.Handler {
	logger := slog.New(slog.NewTextHandler(logOutput, nil))
	proxies := map[Upstream]http.Handler{
		CacheServer: resultsProxy(cache),
		Results:     resultsProxy(results),
	}
	if npm != nil {
		proxies[NPM] = npm
		npm.logger, npm.counters = logger, counters
		counters.npmEnabled = true
	}
	limit := &refusalLog{logger: logger}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verdict, logged := route(r, npm != nil)
		if verdict.Allow {
			r.Body = &progressBody{ReadCloser: countedBody{r.Body, &counters.fromGuest[verdict.Upstream]},
				control: http.NewResponseController(w)}
			proxies[verdict.Upstream].ServeHTTP(countedWriter{w, &counters.toGuest[verdict.Upstream]}, r)
			return
		}
		if verdict.Status == http.StatusForbidden {
			limit.refused(logged, verdict.Reason)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(verdict.Status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": twirpCode(verdict.Status), "msg": verdict.Reason})
	})
}

// route judges one request and names the path a refusal may log. The npm route
// logs only its prefix, because `npm logout` carries its token in the path.
func route(r *http.Request, npmConfigured bool) (Verdict, string) {
	if !isNPMRoute(r.URL.Path) {
		return Decide(r.URL.Path, r.Header), r.URL.Path
	}
	if !npmConfigured {
		return Verdict{Status: http.StatusNotFound, Reason: npmNotFound}, NPMPrefix
	}
	return DecideNPM(r.Method, r.URL.EscapedPath(), r.Host, r.Header), NPMPrefix
}

// refusalLog writes at most refusalLogBurst refusals per refusalLogWindow and
// reports how many it suppressed when the next window opens.
type refusalLog struct {
	logger     *slog.Logger
	mu         sync.Mutex
	window     time.Time
	written    int
	suppressed int
}

func (l *refusalLog) refused(path, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if at := now(); !at.Before(l.window.Add(refusalLogWindow)) {
		if l.suppressed > 0 {
			l.logger.Warn("cache write refusals suppressed", "suppressed", l.suppressed, "window", refusalLogWindow)
		}
		l.window, l.written, l.suppressed = at, 0, 0
	}
	if l.written == refusalLogBurst {
		l.suppressed++
		return
	}
	l.written++
	l.logger.Warn("cache write refused", "path", path, "reason", reason)
}

// progressBody extends the connection's read deadline before every read of a
// request body, so a body that stops arriving is cut after bodyStallTimeout
// while one that keeps arriving is never cut.
type progressBody struct {
	io.ReadCloser
	control *http.ResponseController
}

func (b *progressBody) Read(p []byte) (int, error) {
	_ = b.control.SetReadDeadline(time.Now().Add(bodyStallTimeout))
	return b.ReadCloser.Read(p)
}

// newServer is the gate's http.Server: a header deadline, an idle bound, and
// no whole-request read or write timeout (see bodyStallTimeout).
func newServer(handler http.Handler) *http.Server {
	return &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
}

// resultsProxy forwards with the target's own Host header; the default director
// would keep the gate's host:port, which GitHub's front end does not route. The
// cache upstream gets the same, because a roaming node's gate sends its cache calls
// to GitHub (ADR 0097), and the loopback cache server signs from its own base URL.
func resultsProxy(target *url.URL) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = target.Host
	}}
}

func twirpCode(status int) string {
	if status == http.StatusForbidden {
		return "permission_denied"
	}
	return "bad_route"
}

// Execute is `fleet cache-gate`: it serves until ctx is cancelled and returns
// the process exit code (0 on a clean stop, 1 when it cannot serve, 2 on
// usage errors).
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("cache-gate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", "", "address guests reach the gate on, host:port")
	cacheRaw := flags.String("upstream", "", "absolute URL of the cache server, normally on loopback")
	resultsRaw := flags.String("results-upstream", defaultResults, "absolute URL of GitHub's results service")
	metricsListen := flags.String("metrics-listen", "", "optional loopback host:port serving /metrics byte counters")
	identityKey := flags.String("identity-key", "", "optional file holding the key the gate proves itself with, created if absent")
	npmDir := flags.String("npm-cache", "", "optional absolute directory of the npm read-through cache served under /npm/")
	npmRaw := flags.String("npm-upstream", defaultNPMUpstream, "absolute URL of the npm registry the cache reads through to")
	artifacts := artifactFlags(flags)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if artifacts.dir == "" && artifacts.upstream == "" {
		warned := false
		flags.Visit(func(f *flag.Flag) {
			if strings.HasPrefix(f.Name, "artifacts-") || f.Name == "write-budget-path" || f.Name == "write-min-free-bytes" || f.Name == "cache-write-peak-bytes" {
				warned = true
			}
		})
		if warned {
			_, _ = fmt.Fprintln(stderr, "cache-gate: warning: artifact options ignored while owner and forwarding are disabled")
		}
	}
	if !artifacts.valid() || artifactForwardLoop(*listen, artifacts.upstream) {
		artifactConfigError(stderr)
		return 2
	}
	cache, cacheOK := absoluteURL(*cacheRaw)
	results, resultsOK := absoluteURL(*resultsRaw)
	registry, npmOK := validNPMUpstream(*npmRaw)
	npmOK = npmOK && (*npmDir == "" || (filepath.IsAbs(*npmDir) && filepath.Clean(*npmDir) == *npmDir))
	if flags.NArg() != 0 || *listen == "" || !cacheOK || !resultsOK || !npmOK || (*metricsListen != "" && !loopbackAddress(*metricsListen)) {
		_, _ = fmt.Fprintln(stderr, "usage: fleet cache-gate --listen host:port --upstream http://127.0.0.1:port "+
			"[--results-upstream url] [--metrics-listen 127.0.0.1:port] [--identity-key path] [--npm-cache dir] [--npm-upstream url]")
		return 2
	}
	var npm *npmCache
	if *npmDir != "" {
		npm = newNPMCache(*npmDir, registry)
	}
	counters := &Counters{}
	artifactHTTP, budget, closeArtifacts, artifactErr := artifacts.open(npm, counters)
	if artifactErr != nil {
		cause := ""
		if refusal, ok := errors.AsType[budgetRefusal](artifactErr); ok {
			cause = ": " + refusal.Error()
		}
		_, _ = fmt.Fprintf(stderr, "cache-gate: artifact storage or write budget unavailable%s\n", cause)
		return 1
	}
	defer closeArtifacts()
	var identity ed25519.PrivateKey
	if *identityKey != "" {
		key, err := LoadOrCreateIdentity(*identityKey)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "cache-gate: identity key: %v\n", err)
			return 1
		}
		identity = key
		public, _ := key.Public().(ed25519.PublicKey)
		_, _ = fmt.Fprintf(stdout, "cache-gate: identity public key %s\n", PublicKeyString(public))
	}
	listener, err := listenTCP("tcp", *listen)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cache-gate: listen: %v\n", err)
		return 1
	}
	handler := withArtifacts(countingHandler(cache, results, npm, stdout, counters), artifactHTTP, budget, artifacts.cachePeak, counters)
	server := newServer(identityHandler(identity, handler))
	served := make(chan error, 2)
	var artifactServer *http.Server
	if artifacts.dir != "" {
		dedicated, err := listenTCP("tcp", artifacts.listen)
		if err != nil {
			_ = listener.Close()
			_, _ = fmt.Fprintln(stderr, "cache-gate: artifact-only listen unavailable")
			return 1
		}
		artifactServer = newServer(artifactOnly(handler))
		defer func() { _ = artifactServer.Close() }()
		go func() { served <- artifactServer.Serve(dedicated) }()
	}
	go func() { served <- server.Serve(listener) }()
	if *metricsListen != "" {
		metricsListener, err := listenTCP("tcp", *metricsListen)
		if err != nil {
			_ = server.Close()
			_, _ = fmt.Fprintf(stderr, "cache-gate: metrics listen: %v\n", err)
			return 1
		}
		metrics := newServer(metricsHandler(counters))
		go func() { _ = metrics.Serve(metricsListener) }()
		defer func() { _ = metrics.Close() }()
	}
	_, _ = fmt.Fprintf(stdout, "cache-gate: serving %s, cache %s, results %s\n", listener.Addr(), cache.Redacted(), results.Redacted())
	if npm != nil {
		_, _ = fmt.Fprintf(stdout, "cache-gate: npm %s under %s, cached in %s\n", registry.Redacted(), NPMPrefix, *npmDir)
	}
	select {
	case err := <-served:
		// Serve only returns early when accepting fails; exit non-zero so the
		// supervisor restarts the gate instead of leaving a dead listener.
		_, _ = fmt.Fprintf(stderr, "cache-gate: %v\n", err)
		return 1
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	if artifactServer != nil {
		_ = artifactServer.Shutdown(shutdownCtx)
	}
	return 0
}

// defaultResults is the results service github.com runners are given.
const defaultResults = "https://results-receiver.actions.githubusercontent.com"

func absoluteURL(raw string) (*url.URL, bool) {
	parsed, err := url.Parse(raw)
	return parsed, err == nil && parsed.Scheme != "" && parsed.Host != ""
}

// listenTCP is net.Listen; a test replaces it to make accepting fail.
var listenTCP = net.Listen
