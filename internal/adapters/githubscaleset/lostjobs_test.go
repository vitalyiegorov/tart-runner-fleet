package githubscaleset

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"
	"time"
)

// The jobs are shaped like those of 2026-12-28 on the owner's nodes. GitHub's own
// note on the first three says that the runner lost communication.
func TestLostJobsAreTheOnesGitHubStoppedWaitingFor(t *testing.T) {
	var asked string
	body := `{"jobs":[
		{"runner_name":"trf-gone","conclusion":"failure","completed_at":"2026-12-28T07:17:20Z","steps":[
			{"completed_at":"2026-12-28T06:09:00Z"},{"completed_at":null}]},
		{"runner_name":"trf-came-back","conclusion":"failure","completed_at":"2026-12-28T12:33:22Z","steps":[
			{"completed_at":"2026-12-28T12:24:00Z"},{"completed_at":"2026-12-28T12:53:53Z"}]},
		{"runner_name":"trf-gone-after-its-last-step","conclusion":"failure","completed_at":"2026-12-28T07:50:05Z","steps":[
			{"completed_at":"2026-12-28T07:41:50Z"},{"completed_at":"2026-12-28T07:41:40Z"}]},
		{"runner_name":"trf-back-in-time","conclusion":"failure","completed_at":"2026-12-26T22:11:53Z","steps":[
			{"completed_at":"2026-12-26T22:06:56Z"}]},
		{"runner_name":"trf-tests-failed","conclusion":"failure","completed_at":"2026-12-28T12:33:22Z","steps":[
			{"completed_at":"2026-12-28T12:33:21Z"},{"completed_at":"2026-12-28T12:33:23Z"}]},
		{"runner_name":"trf-cancelled-before-a-step","conclusion":"cancelled","completed_at":"2026-12-28T12:33:22Z","steps":[]},
		{"runner_name":"trf-died-at-once","conclusion":"failure","completed_at":"2026-12-28T12:33:22Z","steps":[]},
		{"runner_name":null,"conclusion":"cancelled","created_at":"2026-12-28T12:00:00Z","completed_at":"2026-12-28T12:33:22Z","steps":[]},
		{"runner_name":null,"conclusion":"skipped","created_at":null,"completed_at":"2026-12-28T12:00:00Z","steps":[]},
		{"runner_name":"trf-still-running","completed_at":null,"steps":[{"completed_at":null}]}%s]}`
	status, waited, limits := http.StatusOK, "", http.Header{}
	observer, err := NewObserver(ObserverConfig{BaseURL: "https://api.github.test", Tokens: actionToken{}, HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		asked = r.URL.RequestURI()
		answer := response(status, fmt.Sprintf(body, waited), "")
		answer.Header = limits
		return answer, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	lost, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42)
	if err != nil {
		t.Fatal(err)
	}
	noon := time.Date(2026, 12, 28, 12, 33, 22, 0, time.UTC)
	if want := map[string]RunnerJob{"": {Conclusion: "cancelled"}, "trf-still-running": {},
		"trf-gone": {"failure", time.Date(2026, 12, 28, 7, 17, 20, 0, time.UTC)}, "trf-came-back": {"failure", noon}, "trf-died-at-once": {"failure", noon},
		"trf-gone-after-its-last-step": {"failure", time.Date(2026, 12, 28, 7, 50, 5, 0, time.UTC)}, "trf-back-in-time": {Conclusion: "failure"},
		"trf-tests-failed": {Conclusion: "failure"}, "trf-cancelled-before-a-step": {Conclusion: "cancelled"}}; !maps.Equal(lost, want) {
		t.Fatalf("lost jobs = %v, want %v", lost, want)
	}
	if asked != "/repos/acme/app/actions/runs/42/jobs?filter=all" {
		t.Fatalf("asked %s", asked)
	}
	waited = `,{"runner_name":null,"conclusion":null,"completed_at":null,"steps":[]}`
	if lost, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42); err != nil || lost[""] != (RunnerJob{}) {
		t.Fatalf("a job that still waits beside a cancelled one: %v, %v", lost, err)
	}
	waited += `,{"runner_name":null,"conclusion":"cancelled","created_at":"2026-12-27T12:33:22Z","completed_at":"2026-12-28T12:33:21Z","steps":[]}`
	if lost, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42); err != nil || lost[""].GaveUp.IsZero() {
		t.Fatalf("a job that waited for a day: %v, %v", lost, err)
	}
	status = http.StatusNotFound
	if lost, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42); err == nil || lost != nil {
		t.Fatalf("a run that is gone answered %v, %v", lost, err)
	}
	status, limits = http.StatusOK, http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {"500"}, "X-Ratelimit-Reset": {"1"}}
	if _, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42); err != nil {
		t.Fatal(err)
	}
	if lost, err := observer.LostJobs(context.Background(), Repository{Owner: "acme", Name: "app"}, 42); err == nil {
		t.Fatalf("the report spent the reserve that queue reading needs: %v", lost)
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
