package githubscaleset

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/actions/scaleset"
)

// A denied runner call must name the permission, not look like a GitHub outage
// (issue #622). The error comes from the official client against a fake GitHub, so
// an update that changes its text fails here.
func TestTheOfficialClientsDeniedRunnerCallIsForbidden(t *testing.T) {
	const token, lookup, removal = "/registration-token", "GET /tenant", "DELETE /tenant"
	for _, test := range []struct {
		name, call, message string
		status              int
		runnerID            int64
		want                string
	}{
		{"lookup unauthenticated", lookup, "", 401, 0, ReasonRunnerForbidden},
		{"lookup denied", lookup, "", 403, 0, ReasonRunnerForbidden},
		{"removal unauthenticated", removal, "", 401, 41, ReasonRunnerForbidden},
		{"removal denied", removal, "no access", 403, 41, ReasonRunnerForbidden},
		{"App lacks the permission", token, "Resource not accessible by integration", 403, 41, ReasonRunnerForbidden},
		{"throttled", token, "You have exceeded a secondary rate limit", 403, 41, ReasonRunnerRemovalFailed},
		{"throttled for the hour", token, "API rate limit exceeded for installation", 403, 0, ReasonRunnerLookupFailed},
		{"lookup broken", lookup, "", 400, 0, ReasonRunnerLookupFailed},
		{"removal broken", removal, "", 400, 41, ReasonRunnerRemovalFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := deregisterAgainst(t, test.call, test.status, test.message, test.runnerID)
			if got := RunnerFailureDetail(err); got != test.want {
				t.Fatalf("reported as %s, want %s: %v", got, test.want, err)
			}
		})
	}
}

// deregisterAgainst removes a runner at a fake GitHub that refuses one kind of call.
func deregisterAgainst(t *testing.T, call string, status int, message string, runnerID int64) error {
	t.Helper()
	claims := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(time.Hour).Unix()))
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch request := r.Method + " " + r.URL.Path; {
		case strings.Contains(request, call):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"message":%q}`, message)
		case strings.HasSuffix(request, "/registration-token"):
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"token":"synthetic","expires_at":"2099-01-01T00:00:00Z"}`)
		default:
			_, _ = fmt.Fprintf(w, `{"url":%q,"token":%q}`, server.URL+"/tenant", "eyJhbGciOiJIUzI1NiJ9."+claims+".c2ln")
		}
	}))
	defer server.Close()
	client, err := scaleset.NewClientWithPersonalAccessToken(scaleset.NewClientWithPersonalAccessTokenConfig{
		GitHubConfigURL: server.URL + "/owner/repo", PersonalAccessToken: "test"}, scaleset.WithRetryMax(0))
	if err != nil {
		t.Fatal(err)
	}
	set := &ScaleSet{runners: client, requestTimeout: 10 * time.Second}
	return set.Deregister(context.Background(), "trf-small-1", runnerID)
}
