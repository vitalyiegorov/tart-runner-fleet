package daemon

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestExecute(t *testing.T) {
	original := run
	t.Cleanup(func() { run = original })
	var received options
	run = func(_ context.Context, opts options) error {
		received = opts
		if opts.ConfigPath == "bad" {
			return errors.New("no secret")
		}
		return nil
	}
	tests := []struct {
		name     string
		args     []string
		code     int
		out, err string
	}{
		{name: "run defaults", args: []string{"run"}, code: 0},
		{name: "run flags", args: []string{"run", "--config", "x", "--database", "d", "--mode", "shadow", "--admin-socket", "/tmp/fleet.sock"}, code: 0},
		{name: "canary requires selector", args: []string{"run", "--mode", "canary"}, code: 2, err: "canary requires"},
		{name: "canary selector", args: []string{"run", "--mode", "canary", "--canary-scope", "personal-repo", "--canary-profile", "small"}, code: 0},
		{name: "runtime error", args: []string{"run", "--config", "bad"}, code: 1, err: "fleet daemon failed"},
		{name: "usage", code: 2, err: "usage:"},
		{name: "wrong command", args: []string{"bad"}, code: 2, err: "usage:"},
		{name: "bad flag", args: []string{"run", "--bad"}, code: 2, err: "flag provided"},
		{name: "position", args: []string{"run", "extra"}, code: 2, err: "unexpected positional"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Execute(context.Background(), tt.args, &stdout, &stderr, "dev"); code != tt.code || !strings.Contains(stdout.String(), tt.out) || !strings.Contains(stderr.String(), tt.err) {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
			if tt.name == "canary selector" && (received.CanaryScope != "personal-repo" || received.CanaryProfile != "small") {
				t.Fatalf("canary selector not forwarded: %#v", received)
			}
		})
	}
}

// TestExecuteThreadsInjectedVersion pins that the build identity handed to the
// daemon reaches the runtime options, and therefore GitHub and telemetry,
// rather than a package-local default. This is what lets one executable
// guarantee that the daemon and the operator interface are the same build.
func TestExecuteThreadsInjectedVersion(t *testing.T) {
	original := run
	t.Cleanup(func() { run = original })
	var received options
	run = func(_ context.Context, opts options) error {
		received = opts
		return nil
	}
	var stdout, stderr bytes.Buffer
	if code := Execute(context.Background(), []string{"run"}, &stdout, &stderr, "v1.2.3+test"); code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
	if received.Version != "v1.2.3+test" {
		t.Fatalf("version=%q", received.Version)
	}
}

// TestExecuteLogsSignalStop pins that a signal-driven stop leaves one line in
// the daemon's own log naming the cause. Without it a stray SIGTERM exits 0
// silently and Restart=on-failure keeps the node down with nothing to explain
// why (#553).
func TestExecuteLogsSignalStop(t *testing.T) {
	original := run
	t.Cleanup(func() { run = original })
	ctx, cancel := context.WithCancelCause(context.Background())
	run = func(ctx context.Context, _ options) error {
		cancel(errors.New("terminated signal received"))
		<-ctx.Done()
		return nil
	}
	var stdout, stderr bytes.Buffer
	if code := Execute(ctx, []string{"run"}, &stdout, &stderr, "dev"); code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
	if got := stderr.String(); !strings.Contains(got, "fleet daemon stopped") || !strings.Contains(got, "terminated signal received") {
		t.Fatalf("stderr=%q", got)
	}
}

// TestExecuteQuietOnUncancelledReturn keeps a normal return free of the stop
// line, so the line only ever means "a signal ended this run".
func TestExecuteQuietOnUncancelledReturn(t *testing.T) {
	original := run
	t.Cleanup(func() { run = original })
	run = func(context.Context, options) error { return nil }
	var stdout, stderr bytes.Buffer
	if code := Execute(context.Background(), []string{"run"}, &stdout, &stderr, "dev"); code != 0 || stderr.Len() != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
}

// TestExecuteLogsSignalStopBeforeShutdownFailure keeps the cause when the
// signalled run then fails to shut down cleanly.
func TestExecuteLogsSignalStopBeforeShutdownFailure(t *testing.T) {
	original := run
	t.Cleanup(func() { run = original })
	ctx, cancel := context.WithCancelCause(context.Background())
	run = func(context.Context, options) error {
		cancel(errors.New("terminated signal received"))
		return errors.New("cleanup timed out")
	}
	var stdout, stderr bytes.Buffer
	code := Execute(ctx, []string{"run"}, &stdout, &stderr, "dev")
	got := stderr.String()
	if code != 1 || !strings.Contains(got, "terminated signal received") || !strings.Contains(got, "fleet daemon failed: cleanup timed out") {
		t.Fatalf("code=%d stderr=%q", code, got)
	}
}
