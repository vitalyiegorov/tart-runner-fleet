package githubscaleset

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// nameServer answers every A query with 127.0.0.1, or says that the name does not
// exist, and returns a resolver that asks only it.
func nameServer(t *testing.T, exists bool) *net.Resolver {
	t.Helper()
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		query := make([]byte, 1500)
		for {
			n, client, err := server.ReadFrom(query)
			if err != nil {
				return
			}
			question := query[12:n]
			question = question[:bytes.IndexByte(question, 0)+5]
			answer := append(append([]byte{}, query[:2]...), 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0)
			answer = append(answer, question...)
			switch {
			case !exists:
				answer[3] |= 3
			case question[len(question)-3] == 1:
				answer[7] = 1
				answer = append(answer, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4, 127, 0, 0, 1)
			}
			_, _ = server.WriteTo(answer, client)
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", server.LocalAddr().String())
	}}
}

// Issue #503, 2026-11-10: the home connection was back, the name server resolved
// api.github.com, and the Mac's resolver went on answering that it does not exist.
// Both of the node's GitHub clients must get through without anyone's help.
func TestANodeReachesGitHubWhileTheSystemResolverRemembersAnOutage(t *testing.T) {
	served := githubDialer
	t.Cleanup(func() { githubDialer = served; HTTPClient.CloseIdleConnections() })
	github := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer github.Close()
	_, port, _ := net.SplitHostPort(github.Listener.Addr().String())
	url := "http://api.github.test:" + port
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions := sessionHTTPClient().HTTPClient

	githubDialer.system.Resolver = nameServer(t, false)
	githubDialer.direct.Resolver = nameServer(t, true)
	for name, client := range map[string]*http.Client{"REST": HTTPClient, "sessions": sessions} {
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s: a name the name server resolves was not reached: %v", name, err)
		}
		_ = response.Body.Close()
		client.CloseIdleConnections()
	}

	// A name nobody can resolve stays the system's own DNS failure, so the ingest
	// warning goes on saying cause=dns.
	githubDialer.direct.Resolver = nameServer(t, false)
	response, err := HTTPClient.Do(request)
	if err == nil {
		_ = response.Body.Close()
	}
	var lookup *net.DNSError
	if !errors.As(err, &lookup) || pollCause(err) != CauseDNS {
		t.Fatalf("err = %v, want the DNS failure", err)
	}

	// A connection GitHub refuses is not a lookup failure and is not tried twice.
	github.Close()
	githubDialer.system.Resolver = nameServer(t, true)
	if response, err = HTTPClient.Do(request); err == nil {
		_ = response.Body.Close()
	}
	if pollCause(err) != CauseRefused {
		t.Fatalf("err = %v, want the refused connection", err)
	}
}
