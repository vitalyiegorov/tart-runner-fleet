package githubscaleset

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"testing"
)

// The jobs are shaped like those of 2026-12-28 on the owner's nodes. GitHub's own
// note on the first two says that the runner lost communication.
func TestSilentRunnersAreTheOnesGitHubStoppedWaitingFor(t *testing.T) {
	var asked string
	body := `{"jobs":[
		{"runner_name":"trf-gone","completed_at":"2026-12-28T07:17:20Z","steps":[
			{"completed_at":"2026-12-28T06:09:00Z"},{"completed_at":null}]},
		{"runner_name":"trf-came-back","completed_at":"2026-12-28T12:33:22Z","steps":[
			{"completed_at":"2026-12-28T12:24:00Z"},{"completed_at":"2026-12-28T12:53:53Z"}]},
		{"runner_name":"trf-tests-failed","completed_at":"2026-12-28T12:33:22Z","steps":[
			{"completed_at":"2026-12-28T12:33:21Z"},{"completed_at":"2026-12-28T12:33:23Z"}]},
		{"runner_name":"trf-cancelled-before-a-step","completed_at":"2026-12-28T12:33:22Z","steps":[]}]}`
	status := http.StatusOK
	observer, err := NewObserver(ObserverConfig{BaseURL: "https://api.github.test", Tokens: actionToken{}, HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		asked = r.URL.RequestURI()
		return response(status, body, ""), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	silent, err := observer.SilentRunners(context.Background(), Repository{Owner: "acme", Name: "app"}, 42)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(silent)); !slices.Equal(got, []string{"trf-came-back", "trf-gone"}) {
		t.Fatalf("silent runners = %v", got)
	}
	if asked != "/repos/acme/app/actions/runs/42/jobs?filter=all&per_page=100" {
		t.Fatalf("asked %s", asked)
	}
	status = http.StatusNotFound
	if silent, err := observer.SilentRunners(context.Background(), Repository{Owner: "acme", Name: "app"}, 42); err == nil || silent != nil {
		t.Fatalf("a run that is gone answered %v, %v", silent, err)
	}
}

func TestARunReaderNeedsAScopeAndAKey(t *testing.T) {
	valid := GitHubAppAdminConfig{GitHubConfigURL: "https://github.com/acme", ClientID: "app", InstallationID: 1, PrivateKey: NewPrivateKeySecret("pem")}
	if reader, err := NewRunReader(valid); err != nil || reader == nil {
		t.Fatalf("NewRunReader() = %v, %v", reader, err)
	}
	noScope, noKey := valid, valid
	noScope.GitHubConfigURL, noKey.PrivateKey = "", nil
	for _, broken := range []GitHubAppAdminConfig{noScope, noKey} {
		if _, err := NewRunReader(broken); err == nil {
			t.Fatalf("%+v was accepted", broken)
		}
	}
}
