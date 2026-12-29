package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/hostpaths"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/setup"
)

func TestSetupAndUninstallReportWhatTheNodeSays(t *testing.T) {
	broken := errors.New("this host cannot be read")
	for _, tc := range []struct {
		args []string
		err  error
		code int
		want string
	}{
		{args: []string{"setup"}, code: exitFailure, want: "not measured"},
		{args: []string{"uninstall"}, code: exitFailure, want: "did not install"},
		{args: []string{"setup"}, err: broken, code: exitFailure, want: broken.Error()},
		{args: []string{"setup", "--yes"}, code: exitUsage, want: "usage: fleet setup"},
	} {
		deps := defaultDependencies()
		deps.setup = func(_ context.Context, out io.Writer, _ autoupdate.Command, _ string) (setup.Setup, error) {
			return setup.Setup{Layout: hostpaths.Layout{Root: filepath.Join(t.TempDir(), "fleet"), StateDir: filepath.Join(t.TempDir(), "state")}, Out: out,
				Machine: func(context.Context) (setup.Machine, error) { return setup.Machine{}, errors.New("not measured") }}, tc.err
		}
		var stdout, stderr bytes.Buffer
		if code := executeWith(context.Background(), tc.args, &stdout, &stderr, deps); code != tc.code || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%v: exit %d, stderr %q", tc.args, code, stderr.String())
		}
	}
	t.Setenv("TART_HOME", "")
	if _, err := defaultDependencies().setup(context.Background(), io.Discard, &fakeUpdateCommand{}, "v1"); (err != nil) != (os.Geteuid() == 0) {
		t.Error(err)
	}
}

func TestSetupEndsWithTheVerdictOfDoctor(t *testing.T) {
	var stdout, stderr bytes.Buffer
	deps := defaultDependencies()
	code := exitSuccess
	deps.newClient = func(string, time.Duration) (apiClient, error) { return nil, errors.New("no socket") }
	setupDoctor(deps, &stdout, &stderr, &code)(context.Background())
	if code == exitSuccess || !strings.Contains(stderr.String(), "no socket") {
		t.Errorf("exit %d, stderr %q", code, stderr.String())
	}
	deps.newClient = func(string, time.Duration) (apiClient, error) { return &fakeClient{}, nil }
	setupDoctor(deps, &stdout, &stderr, &code)(context.Background())
	if code != exitDegraded || !strings.Contains(stdout.String(), "daemon live") {
		t.Errorf("exit %d, stdout %q", code, stdout.String())
	}
}
