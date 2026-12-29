package adminapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClientFailedJobsRefusesAnythingButTheReport(t *testing.T) {
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != FailedJobsPath+"?sinceSeconds=1209600" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const fortnight = 14 * 24 * time.Hour
	body = `{"apiVersion":"` + APIVersion + `","kind":"FailedJobs","data":{"jobs":[{"job":"tests","instance":"trf-a"}]}}`
	report, err := client.FailedJobs(context.Background(), fortnight)
	if err != nil || len(report.Data.Jobs) != 1 || report.Data.Jobs[0].Instance != "trf-a" {
		t.Fatalf("FailedJobs() = %+v, %v", report, err)
	}
	for _, foreign := range []string{`{"apiVersion":"` + APIVersion + `","kind":"Traffic"}`, `not json`} {
		body = foreign
		if _, err := client.FailedJobs(context.Background(), fortnight); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("%s: err = %v, want a refusal", foreign, err)
		}
	}
	// A daemon that predates the report answers 404. That is not an empty list.
	if _, err := client.FailedJobs(context.Background(), time.Hour); err == nil {
		t.Fatal("a missing route must be an error")
	}
}
