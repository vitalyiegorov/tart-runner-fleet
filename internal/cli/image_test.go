package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
)

func runImageWith(t *testing.T, result error, args ...string) (int, []imagebuild.Request, string, string) {
	t.Helper()
	return runImageOn(t, "darwin", result, args...)
}

func runImageOn(t *testing.T, system string, result error, args ...string) (int, []imagebuild.Request, string, string) {
	t.Helper()
	var requests []imagebuild.Request
	deps := defaultDependencies()
	deps.image = imageFor(system)
	deps.image.build = func(_ context.Context, request imagebuild.Request, _ io.Writer) error {
		requests = append(requests, request)
		return result
	}
	var stdout, stderr bytes.Buffer
	code := executeWith(context.Background(), append([]string{"image"}, args...), &stdout, &stderr, deps)
	return code, requests, stdout.String(), stderr.String()
}

func TestImageBuildPrintsTheConfigurationItNeeds(t *testing.T) {
	code, requests, stdout, stderr := runImageWith(t, nil, "build")
	want := imagebuild.Request{Name: "macos-runner-base", RunnerVersion: imagebuild.DefaultRunnerVersion,
		RunnerSHA256: imagebuild.DefaultRunnerSHA256}
	if code != exitSuccess || len(requests) != 1 || requests[0] != want {
		t.Fatalf("exit %d, requests %+v, stderr %q", code, requests, stderr)
	}
	for _, line := range []string{`"baseVm": "macos-runner-base"`,
		`"baseImageRunnerVersion": "` + imagebuild.DefaultRunnerVersion + `"`, `"baseImageCapabilities": ["cocoapods", "`} {
		if !strings.Contains(stdout, line) {
			t.Errorf("output does not name %s:\n%s", line, stdout)
		}
	}
}

func TestImageBuildOnLinuxPrintsTheConfigurationItNeeds(t *testing.T) {
	code, requests, stdout, stderr := runImageOn(t, "linux", nil, "build")
	want := imagebuild.Request{Name: "linux-runner-base", RunnerVersion: imagebuild.DefaultRunnerVersion,
		RunnerSHA256: imagebuild.DefaultLinuxRunnerSHA256}
	if code != exitSuccess || len(requests) != 1 || requests[0] != want {
		t.Fatalf("exit %d, requests %+v, stderr %q", code, requests, stderr)
	}
	for _, line := range []string{`"image": "localhost/linux-runner-base"`, `"baseImageRunnerVersion": "` + imagebuild.DefaultRunnerVersion + `"`} {
		if !strings.Contains(stdout, line) {
			t.Errorf("output does not name %s:\n%s", line, stdout)
		}
	}
}

func TestImageBuildTakesARunnerOnlyWithItsChecksum(t *testing.T) {
	sum := strings.Repeat("a", 64)
	code, requests, _, _ := runImageWith(t, nil, "build", "--name", "other", "--runner-version", "3.0.0", "--runner-sha256", sum)
	if code != exitSuccess || len(requests) != 1 || requests[0] != (imagebuild.Request{Name: "other", RunnerVersion: "3.0.0", RunnerSHA256: sum}) {
		t.Fatalf("exit %d, requests %+v", code, requests)
	}
	for _, args := range [][]string{nil, {"delete"}, {"build", "extra"}, {"build", "--unknown"},
		{"build", "--runner-version", "3.0.0"}, {"build", "--runner-sha256", sum}} {
		if code, requests, _, stderr := runImageWith(t, nil, args...); code != exitUsage || len(requests) != 0 || stderr == "" {
			t.Errorf("%q: exit %d, requests %+v, stderr %q", args, code, requests, stderr)
		}
	}
}

func TestImageBuildReportsAFailure(t *testing.T) {
	code, _, stdout, stderr := runImageWith(t, errors.New("disk is full"), "build")
	if code != exitFailure || !strings.Contains(stderr, "disk is full") || strings.Contains(stdout, "baseVm") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, _, _, _ := runImageWith(t, imagebuild.ErrInvalid, "build"); code != exitUsage {
		t.Fatalf("exit %d", code)
	}
}

// TestBuildImageRefusesThisHost runs the real wiring as far as it goes on a machine
// that can never finish a build: no Tart is on its PATH.
func TestBuildImageRefusesThisHost(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("TART_HOME", filepath.Join(home, "absent", "tart"))
	t.Setenv("PATH", home)
	err := buildImage(context.Background(), imagebuild.Request{Name: "base", RunnerVersion: imagebuild.DefaultRunnerVersion,
		RunnerSHA256: imagebuild.DefaultRunnerSHA256}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("got %v", err)
	}
	// Nor is this test binary part of an installed release.
	err = buildLinuxImage(context.Background(), imagebuild.Request{Name: "base", RunnerVersion: imagebuild.DefaultRunnerVersion,
		RunnerSHA256: imagebuild.DefaultLinuxRunnerSHA256}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "installed release") {
		t.Fatalf("got %v", err)
	}
}
