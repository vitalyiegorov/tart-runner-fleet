package githubscaleset

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
)

// The jobs are shaped like those of 2026-12-28 on the owner's nodes. GitHub's own
// note on the first two says that the runner lost communication.
func TestLostJobsAreTheOnesGitHubStoppedWaitingFor(t *testing.T) {
	var asked string
	body := `{"jobs":[
		{"runner_name":"trf-gone","completed_at":"2026-12-28T07:17:20Z","steps":[
			{"completed_at":"2026-12-28T06:09:00Z"},{"completed_at":null}]},
		{"runner_name":"trf-came-back","completed_at":"2026-12-28T12:33:22Z","steps":[
			{"completed_at":"2026-12-28T12:24:00Z"},{"completed_at":"2026-12-28T12:53:53Z"}]},
		{"runner_name":"trf-tests-failed","completed_at":"2026-12-28T12:33:22Z","steps":[
			{"completed_at":"2026-12-28T12:33:21Z"},{"completed_at":"2026-12-28T12:33:23Z"}]},
		{"runner_name":"trf-cancelled-before-a-step","conclusion":"cancelled","completed_at":"2026-12-28T12:33:22Z","steps":[]},
		{"runner_name":"trf-died-at-once","conclusion":"failure","completed_at":"2026-12-28T12:33:22Z","steps":[]},
		{"runner_name":null,"conclusion":"cancelled","created_at":"2026-12-28T12:00:00Z","completed_at":"2026-12-28T12:33:22Z","steps":[]}%s]}`
	status, waited := http.StatusOK, ""
	observer, err := NewObserver(ObserverConfig{BaseURL: "https://api.github.test", Tokens: actionToken{}, HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		asked = r.URL.RequestURI()
		return response(status, fmt.Sprintf(body, waited), ""), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	lost, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(lost)); !slices.Equal(got, []string{"trf-came-back", "trf-died-at-once", "trf-gone"}) {
		t.Fatalf("lost jobs = %v", got)
	}
	if asked != "/repos/acme/app/actions/runs/42/jobs?filter=all&per_page=100" {
		t.Fatalf("asked %s", asked)
	}
	waited = `,{"runner_name":null,"conclusion":"cancelled","created_at":"2026-12-27T12:33:22Z","completed_at":"2026-12-28T12:33:21Z","steps":[]}`
	if lost, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42); err != nil || !lost[""] {
		t.Fatalf("a job that waited for a day: %v, %v", lost, err)
	}
	status = http.StatusNotFound
	if lost, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42); err == nil || lost != nil {
		t.Fatalf("a run that is gone answered %v, %v", lost, err)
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
