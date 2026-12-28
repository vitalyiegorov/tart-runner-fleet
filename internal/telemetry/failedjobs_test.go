package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
)

type fakeFailedJobsReader struct{ err error }

func (r fakeFailedJobsReader) FailedJobs(context.Context, time.Time) ([]adminapi.FailedJob, bool, error) {
	return []adminapi.FailedJob{{Job: "tests"}}, true, r.err
}

func TestFailedJobsEndpointNeverAnswersEmptyWhenItCannotRead(t *testing.T) {
	request := func(reader FailedJobsReader) *httptest.ResponseRecorder {
		health, _ := newTestHealth(t)
		server, err := NewServer(health, ServerConfig{FailedJobs: reader})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		server.httpServer.Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, adminapi.FailedJobsPath+"?sinceSeconds=60", nil))
		return recorder
	}
	var report adminapi.FailedJobsEnvelope
	answer := request(fakeFailedJobsReader{})
	if err := json.Unmarshal(answer.Body.Bytes(), &report); err != nil || answer.Code != http.StatusOK ||
		report.Kind != adminapi.FailedJobsKind || !report.Data.Truncated || len(report.Data.Jobs) != 1 ||
		report.GeneratedAt.Sub(report.Data.Since) != time.Minute {
		t.Fatalf("answer %d = %s (%v)", answer.Code, answer.Body, err)
	}
	if answer := request(fakeFailedJobsReader{err: errors.New("locked")}); answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("an unreadable store answered %d", answer.Code)
	}
	if answer := request(nil); answer.Code != http.StatusNotFound {
		t.Fatalf("a listener without the report answered %d", answer.Code)
	}
}
