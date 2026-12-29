package githubscaleset

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/actions/scaleset"
)

// Issue #503, 2026-11-10: the home connection was back, the name server resolved
// api.github.com, and the Mac's resolver went on answering that it does not exist.
// Both of the node's GitHub clients must get through without anyone's help.
func TestANodeReachesGitHubWhileTheSystemResolverRemembersAnOutage(t *testing.T) {
	served := githubDialer
	t.Cleanup(func() { githubDialer = served; HTTPClient.CloseIdleConnections() })
	github := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer github.Close()
	fails := func(err error) dialFunc {
		return func(context.Context, string, string) (net.Conn, error) { return nil, err }
	}
	remembered := &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "api.github.test", IsNotFound: true}}
	timedOut := &net.OpError{Op: "dial", Err: &net.DNSError{Err: "server misbehaving", Name: "api.github.test", IsTemporary: true}}
	refused := &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	connects := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, github.Listener.Addr().String())
	}
	get := func(client *http.Client) error {
		defer client.CloseIdleConnections()
		response, err := client.Get("http://api.github.test/")
		if err == nil {
			_ = response.Body.Close()
		}
		return err
	}

	githubDialer = fallbackDialer{system: fails(remembered), direct: connects}
	for name, client := range map[string]*http.Client{"REST": HTTPClient, "sessions": sessionHTTPClient().HTTPClient} {
		if err := get(client); err != nil {
			t.Errorf("%s: a name the name server resolves was not reached: %v", name, err)
		}
	}
	for name, test := range map[string]struct {
		dialer fallbackDialer
		want   error
		cause  string
	}{
		"nobody resolves the name":   {fallbackDialer{fails(remembered), fails(&net.DNSError{IsTimeout: true})}, remembered, CauseDNS},
		"resolved, then refused":     {fallbackDialer{fails(remembered), fails(refused)}, refused, CauseRefused},
		"no answer is not a memory":  {fallbackDialer{fails(timedOut), connects}, timedOut, CauseDNS},
		"refused is not tried again": {fallbackDialer{fails(refused), connects}, refused, CauseRefused},
	} {
		githubDialer = test.dialer
		if err := get(HTTPClient); !errors.Is(err, test.want) || pollCause(err) != test.cause {
			t.Errorf("%s: err = %v (cause %s), want %v", name, err, pollCause(err), test.want)
		}
	}
}

// The official client changes the retry rules of a client it is given, so that a
// 401 is retried for 7 seconds. A session must not share that client: a 401 there
// means that its token expired, and it is renewed at once.
func TestAnExpiredSessionTokenIsRenewedAtOnce(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	private := NewPrivateKeySecret(string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})))
	admin := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(time.Hour).Unix())) + "."
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"), strings.HasSuffix(r.URL.Path, "/registration-token"):
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"token":"t"}`)
		case strings.HasSuffix(r.URL.Path, "/runner-registration"):
			_, _ = fmt.Fprintf(w, `{"url":%q,"token":%q}`, server.URL, admin)
		case strings.Contains(r.URL.Path, "/sessions"):
			token := "expired"
			if r.Method == http.MethodPatch {
				token = "renewed"
			}
			_, _ = fmt.Fprintf(w, `{"messageQueueUrl":%q,"messageQueueAccessToken":%q}`, server.URL+"/queue", token)
		case r.Header.Get("Authorization") == "Bearer renewed":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	messages, runners, err := openOfficial(ctx, GitHubAppScaleSetConfig{GitHubConfigURL: server.URL + "/acme", ClientID: "app",
		InstallationID: 1, PrivateKey: private, ScaleSetID: 7, Owner: "node"})
	if err != nil {
		t.Fatal(err)
	}
	soon, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := messages.DeleteMessage(soon, 1); err != nil {
		t.Fatalf("acknowledge with an expired token: %v", err)
	}
	// A refused runner request is retried, and must still end as a refusal within
	// the request deadline, not as a timeout.
	if _, err := runners.GenerateJitRunnerConfig(ctx, &scaleset.RunnerScaleSetJitRunnerSetting{Name: "trf-a"}, 7); err == nil || !strings.Contains(err.Error(), "status code: 401") {
		t.Fatalf("a refused runner request ended with %v", err)
	}
}
