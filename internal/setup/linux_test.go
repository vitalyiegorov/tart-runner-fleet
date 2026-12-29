package setup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
)

func newLinuxWorld(t *testing.T, answers ...string) *world {
	t.Helper()
	w := newWorldOn(t, linux, answers...)
	w.setup.Remote, w.setup.CleanBuild = "ada@192.0.2.7", nil
	return w
}

func TestSetupInstallsALinuxMachineAndUninstallRemovesIt(t *testing.T) {
	w := newLinuxWorld(t, "acme", startWord)
	w.setup.platform.browser = []string{"open"}
	w.install()

	cfg := w.config()
	image := w.own(linuxImage)
	if cfg.Executor.Backend != config.ExecutorPodman || cfg.Executor.Image != "localhost/"+image || cfg.MacOS.Enabled || cfg.Guards.PressureMemoryAccounting {
		t.Errorf("executor %+v, macOS %+v", cfg.Executor, cfg.MacOS)
	}
	if w.built != 1 || len(w.sets) != 3 || w.doctored != 1 {
		t.Errorf("built %d, sets %v, doctored %d", w.built, w.sets, w.doctored)
	}
	if len(w.units) != 2 || !w.units["tart-runner-fleet-authority.service"] || !w.units["tart-runner-fleet-updater.timer"] {
		t.Errorf("enabled units %v", w.units)
	}
	for _, text := range []string{"Which GitHub organization or repository should this machine", "This machine (10 cores, 24 GB)", "new container with Ubuntu 24.04",
		"linux-4x8      4 cores, 8 GB, up to 2 at once", "linux-2x4      2 cores, 4 GB, up to 4 at once", "whenever this machine is on",
		"runs-on: [self-hosted, linux-2x4]", ".github/workflows/linux.yml of acme/app", "starts with this machine",
		"ssh -N -L ", " ada@192.0.2.7\n"} {
		if !strings.Contains(w.out.String(), text) {
			t.Errorf("output does not say %q:\n%s", text, w.out)
		}
	}
	if text := regexp.MustCompile(`\b(Mac|macOS|VMs?)\b`).FindString(w.out.String()); text != "" {
		t.Errorf("a Linux operator reads about a %s:\n%s", text, w.out)
	}

	calls := len(w.calls)
	w.install()
	if len(w.calls) != calls || !strings.Contains(w.out.String(), "This machine already runs jobs for acme") {
		t.Errorf("a second setup did something: %v", w.calls[calls:])
	}

	guest, other := w.guest(largeLabel), "trf-linux-4x8-0123456789abcdef"
	w.guests = append(w.guests, executor.Instance{Name: guest, Power: domain.InstancePowerRunning},
		executor.Instance{Name: other, Power: domain.InstancePowerRunning})
	mustFail(t, w.setup.Remove(context.Background()), "the container "+guest+" may still be running a job")
	w.guests[1].Power = domain.InstancePowerStopped
	w.answers(removeWord)
	if err := w.setup.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left := w.tree(); len(left) != 0 || len(w.units) != 0 || len(w.sets) != 1 || !w.uninstalled {
		t.Errorf("left %v, units %v, sets %v", left, w.units, w.sets)
	}
	if len(w.guests) != 1 || w.guests[0].Name != other {
		t.Errorf("guests %v", w.guests)
	}
	for _, want := range []string{"podman rm " + guest, "podman image rm --no-prune localhost/" + image} {
		if !slices.Contains(w.calls, want) {
			t.Errorf("no %q in %q", want, w.calls)
		}
	}
}

// The machine this repository is developed on runs a fleet of its own.
func TestSetupLeavesAnotherLinuxFleetAlone(t *testing.T) {
	for _, service := range linux.services {
		w := newLinuxWorld(t, "acme", startWord)
		file := filepath.Join(w.setup.Layout.UnitsDir, service)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte("theirs"), 0o600)); err != nil {
			t.Fatal(err)
		}
		before := fmt.Sprint(w.tree())
		w.install()
		w.answers(removeWord)
		mustFail(t, w.setup.Remove(context.Background()), "did not install")
		if len(w.calls) != 0 || w.apps != 0 || fmt.Sprint(w.tree()) != before || !strings.Contains(w.out.String(), file) {
			t.Errorf("%s: calls %v, output %s", file, w.calls, w.out)
		}
	}
}

func TestALinuxMachineThatIsNotReadyIsRefused(t *testing.T) {
	w := newLinuxWorld(t)
	w.guests = []executor.Instance{{Name: "trf-linux-2x4-0123456789abcdef", Power: domain.InstancePowerRunning}}
	w.setup.Machine = func(context.Context) (Machine, error) {
		return Machine{CPU: 4, MemoryGB: 7, DiskGB: 200, FreeGB: 20, StoreGB: 29}, nil
	}
	mustFail(t, w.setup.Run(context.Background()), "this machine is not ready", "delete it with `podman rm trf-linux-2x4-0123456789abcdef`",
		"30 GB of free disk space is required; this machine has 29 GB")
	if len(w.calls) != 0 {
		t.Errorf("calls %v", w.calls)
	}
	// The image is not on the system disk, and the daemon guards that one.
	w.setup.Machine = func(context.Context) (Machine, error) {
		return Machine{CPU: 4, MemoryGB: 7, DiskGB: 200, FreeGB: 19, StoreGB: 900}, nil
	}
	mustFail(t, w.setup.Run(context.Background()), "20 GB of free space is required on the system disk; it has 19 GB")
	// A machine without a screen is not asked to open a page.
	w = newLinuxWorld(t, "acme")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	screen, terminal := io.Pipe()
	w.setup.Out = terminal
	go func() {
		for lines := bufio.NewScanner(screen); lines.Scan(); {
			if strings.Contains(lines.Text(), "ssh -N -L ") {
				cancel()
			}
		}
	}()
	mustFail(t, w.setup.Run(ctx), "was not created")
	if len(w.calls) != 0 {
		t.Errorf("calls %v", w.calls)
	}
}

func TestEveryLinuxMachineGetsAConfigurationThatFits(t *testing.T) {
	for _, tc := range []struct {
		machine      Machine
		large, small int
	}{
		{Machine{2, 7, 60, 0, 0}, 0, 1},
		{Machine{4, 7, 80, 0, 0}, 0, 1},
		{Machine{4, 15, 250, 0, 0}, 0, 1},
		{Machine{6, 15, 250, 0, 0}, 1, 2},
		{Machine{8, 31, 500, 0, 0}, 1, 3},
		{Machine{16, 62, 1000, 0, 0}, 3, 7},
		{Machine{24, 59, 1000, 0, 0}, 5, 10},
		{Machine{128, 503, 4000, 0, 0}, 16, 16},
	} {
		t.Run(fmt.Sprintf("%dx%d", tc.machine.CPU, tc.machine.MemoryGB), func(t *testing.T) {
			s, err := fitLinux(tc.machine)
			if err != nil {
				t.Fatal(err)
			}
			want := []shape{{largeLabel, 4, 8, tc.large}, {smallLabel, 2, 4, tc.small}}
			if tc.large == 0 {
				want = want[1:]
			}
			if !slices.Equal(s.shapes, want) || s.guests != tc.small {
				t.Errorf("size %+v", s)
			}
			for _, r := range []record{{Scope: "acme", Node: "unyoke-acme-1", ClientID: "c", ImageRunner: "2.339.1"}, {Scope: "acme/app", Node: "unyoke-acme-1", ClientID: "c"}} {
				cfg, err := nodeConfig(linux, s, r, 1, []repository{{FullName: "acme/app"}}, "/key")
				if err != nil {
					t.Fatalf("not a valid authority configuration: %v", err)
				}
				if cfg.HostBudget.MemoryMiB > (tc.machine.MemoryGB-2)*1024 || cfg.Linux.BaseImageRunnerVersion != r.ImageRunner || cfg.GuestArch != "amd64" {
					t.Errorf("configuration %+v", cfg)
				}
				free := executor.HostSnapshot{Freshness: executor.Fresh, FreeDiskGB: 30, AvailableMemoryMB: int64(tc.machine.MemoryGB)*1024 - 1000}
				guards := executor.Guardrails{MinFreeDiskGB: int64(cfg.Guards.MinFreeDiskGiB), MinAvailableMemoryMB: int64(cfg.Guards.MinAvailableMemoryMiB)}
				if got := guards.Evaluate(free, executor.AdmissionRequest{MemoryMB: int64(cfg.Linux.Profiles[0].MemoryMiB)}); !got.Allowed {
					t.Errorf("no job starts on an idle %+v: %+v", tc.machine, got)
				}
			}
		})
	}
	for _, small := range []Machine{{1, 16, 100, 0, 0}, {4, 5, 100, 0, 0}} {
		if _, err := fitLinux(small); err == nil {
			t.Errorf("%+v was accepted", small)
		}
	}
}

const readyPodman = `{"host":{"cgroupVersion":"v2","cgroupControllers":["cpu","io","memory","pids"],"security":{"rootless":true},` +
	`"idMappings":{"uidmap":[{"container_id":0,"size":1},{"size":65536}],"gidmap":[{"size":1},{"size":65536}]}},"version":{"APIVersion":"4.9.3","Version":"4.9.3"}}` + "\n"

// linuxHost is an account and what its commands answer.
type linuxHost map[string]string

func (h linuxHost) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	for needle, answer := range h {
		if strings.HasPrefix(call, needle) {
			if text, failed := strings.CutPrefix(answer, "!"); failed {
				return []byte(text), errors.New("exit status 125")
			}
			return []byte(answer), nil
		}
	}
	return nil, nil
}

func TestALinuxAccountIsToldEverythingItLacks(t *testing.T) {
	bin := t.TempDir()
	program := filepath.Join(bin, "podman")
	if err := os.WriteFile(program, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // a program.
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	found := servicePodman
	servicePodman = append(slices.Clone(found), program)
	t.Cleanup(func() { servicePodman = found })
	ready := linuxHost{"loginctl": "Linger=yes\n", "podman info": "time=now level=warning\n" + readyPodman}
	ask := func(change linuxHost) string {
		host := linuxHost{}
		for _, part := range []linuxHost{ready, change} {
			for call, answer := range part {
				host[call] = answer
			}
		}
		return strings.Join(linuxAccount(context.Background(), host, "linux/amd64", "ada"), "\n")
	}
	if missing := ask(nil); missing != "" {
		t.Errorf("a ready account lacks %q", missing)
	}
	for _, tc := range []struct {
		host linuxHost
		want string
	}{
		{linuxHost{"loginctl": "Linger=no\n"}, "sudo loginctl enable-linger ada"},
		{linuxHost{"loginctl": "!"}, "sudo loginctl enable-linger ada"},
		{linuxHost{"podman info": "!Error: cannot set up namespace"}, "does not work for this account: Error: cannot set up namespace"},
		{linuxHost{"podman info": "!"}, "does not work for this account: exit status 125"},
		{linuxHost{"podman info": "nothing"}, "does not work for this account: nothing"},
		{linuxHost{"podman info": strings.Replace(readyPodman, `true`, `false`, 1)}, "must run without root"},
		{linuxHost{"podman info": strings.Replace(readyPodman, `"Version":"4.9.3"`, `"Version":"4.8.3"`, 1)}, "Podman 4.9 or later is required; this one is 4.8.3"},
		{linuxHost{"podman info": strings.Replace(readyPodman, `"Version":"4.9.3"`, `"Version":"3.4.4"`, 1)}, "this one is 3.4.4"},
		{linuxHost{"podman info": "{}"}, "does not work for this account: {}"},
		{linuxHost{"podman info": strings.Replace(readyPodman, `"gidmap":[{"size":1},{"size":65536}]`, `"gidmap":[{"size":1},{"size":100}]`, 1)}, "--add-subgids"},
		{linuxHost{"podman info": strings.Replace(readyPodman, `{"container_id":0,"size":1},{"size":65536}`, `{"size":1}`, 1)}, "--add-subuids 100000-165535 --add-subgids 100000-165535 ada"},
		{linuxHost{"podman info": strings.Replace(readyPodman, `"cpu","io",`, ``, 1)}, "may not limit the CPU and memory of its containers (cgroup v2, memory pids)"},
		{linuxHost{"podman info": strings.Replace(readyPodman, `"v2","cgroupControllers":["cpu","io","memory","pids"]`, `"v1","cgroupControllers":[]`, 1)}, "(cgroup v1, )"},
	} {
		if missing := ask(tc.host); !strings.Contains(missing, tc.want) || strings.Contains(missing, "\n") {
			t.Errorf("%v: %q", tc.host, missing)
		}
	}
	servicePodman = found
	if missing := ask(nil); !strings.Contains(missing, "this one is "+program) {
		t.Errorf("a Podman the service cannot see: %q", missing)
	}
	t.Setenv("PATH", t.TempDir())
	if missing := ask(nil); !strings.Contains(missing, "sudo apt install podman") {
		t.Errorf("no Podman: %q", missing)
	}
	if missing := linuxAccount(context.Background(), ready, "linux/arm64", "ada"); len(missing) != 1 || !strings.Contains(missing[0], "linux/arm64") {
		t.Errorf("another architecture: %q", missing)
	}
}

// A session and the services that see different places would lose the units or the image,
// also when uninstall looks for them.
func TestASessionMustSeeWhatTheServiceSees(t *testing.T) {
	t.Setenv("HOME", "/home/ada")
	for _, tc := range []struct{ name, here, there, want string }{
		{"XDG_CONFIG_HOME", "", "", ""},
		{"XDG_CONFIG_HOME", "/home/ada/.config/", "", ""},
		{"XDG_DATA_HOME", "relative", "", ""},
		{"XDG_DATA_HOME", "/srv/data", "/srv/data", ""},
		{"XDG_DATA_HOME", "/mnt/My Data", "$'/mnt/My Data'", ""},
		{"XDG_DATA_HOME", "/srv/data", "", "this session uses /srv/data/tart-runner-fleet and"},
		{"XDG_CONFIG_HOME", "", "/srv/config", "the services of this account /home/ada/.local/share/tart-runner-fleet and /srv/config/systemd/user"},
		{"HOME", "/tmp/other", "", "this session uses /tmp/other/"},
		{"CONTAINER_HOST", "ssh://192.0.2.9", "", "CONTAINER_HOST gives this account"},
		{"CONTAINER_CONNECTION", "", "farm", "CONTAINER_CONNECTION gives this account"},
		{"CONTAINERS_STORAGE_CONF", "/srv/storage.conf", "", "CONTAINERS_STORAGE_CONF gives this account"},
	} {
		for _, name := range []string{"XDG_DATA_HOME", "XDG_CONFIG_HOME", "CONTAINER_HOST", "CONTAINER_CONNECTION", "CONTAINERS_STORAGE_CONF"} {
			t.Setenv(name, "")
		}
		t.Setenv(tc.name, tc.here)
		host := linuxHost{"systemctl": "LANG=C\nHOME=/home/ada\n"}
		if tc.there != "" {
			host["systemctl"] += tc.name + "=" + tc.there + "\n"
		}
		_, err := forLinux(context.Background(), strings.NewReader(""), os.Stderr, host, testVersion)
		if tc.want != "" {
			mustFail(t, err, tc.want)
		} else if err != nil {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestASessionWithoutServicesIsRefused(t *testing.T) {
	_, err := forLinux(context.Background(), strings.NewReader(""), os.Stderr, linuxHost{"systemctl": "!Failed to connect to bus: No medium found"}, testVersion)
	mustFail(t, err, "no systemd session (Failed to connect to bus: No medium found); log in as ")
}

func TestTheRunnerImageIsListedBesideTheContainers(t *testing.T) {
	host := linuxHost{"podman ps": `[{"Names":["trf-linux-2x4-abc-0123456789abcdef"],"State":"running"}]`, "podman images": "localhost/linux-runner-base-abc\n"}
	guests, err := containers(context.Background(), host)
	if err != nil || len(guests) != 2 || guests[0].Power != domain.InstancePowerRunning ||
		guests[1].Name != "linux-runner-base-abc" || guests[1].Power != domain.InstancePowerStopped {
		t.Errorf("guests %+v, %v", guests, err)
	}
	for call, want := range map[string]string{"podman ps": "exit status", "podman images": "podman images"} {
		_, err := containers(context.Background(), linuxHost{"podman ps": "[]", call: "!broken"})
		mustFail(t, err, want)
	}
}

func TestALinuxMachineIsMeasured(t *testing.T) {
	meminfo := filepath.Join(t.TempDir(), "meminfo")
	_, err := measureLinux(meminfo, "/")
	mustFail(t, err, "no such file")
	for body, want := range map[string]int{"MemTotal:       16269788 kB\nMemFree: 1 kB\n": 15, "nothing": 0} {
		if err := os.WriteFile(meminfo, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		machine, err := measureLinux(meminfo, t.TempDir())
		if want == 0 {
			mustFail(t, err, meminfo)
			continue
		}
		if err != nil || machine.MemoryGB != want || machine.CPU != runtime.NumCPU() || machine.DiskGB <= 0 || machine.StoreGB <= 0 {
			t.Errorf("machine %+v, %v", machine, err)
		}
	}
}

func TestALinuxSetupUsesTheToolsOfItsHost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("SSH_CONNECTION", "198.51.100.4 50000 192.0.2.7 22")
	host := linuxHost{"podman ps": "[]"}
	s, err := forLinux(context.Background(), strings.NewReader(""), os.Stderr, host, testVersion)
	if err != nil || len(s.platform.browser) != 0 || !strings.HasSuffix(s.Remote, "@192.0.2.7") {
		t.Fatalf("browser %v, remote %q, %v", s.platform.browser, s.Remote, err)
	}
	if missing := s.Missing(context.Background(), true); len(missing) == 0 {
		t.Error("a host without Podman lacks nothing")
	}
	if guests, err := s.Guests(context.Background()); err != nil || len(guests) != 0 {
		t.Errorf("guests %v, %v", guests, err)
	}
	if err := s.BuildImage(context.Background(), "a b"); err == nil {
		t.Error("an unusable image name was built")
	}
	if _, err := s.Provision(githubscaleset.GitHubAppAdminConfig{}); err == nil {
		t.Error("a provisioner without a key was made")
	}
	if _, err := s.Retirer(githubscaleset.GitHubAppAdminConfig{}); err == nil {
		t.Error("a remover without a key was made")
	}
	if _, err := s.Machine(context.Background()); err == nil {
		t.Error("the disk of a directory that does not exist was measured")
	}
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("SSH_CONNECTION", "198.51.100.4 50000 192.0.2.7 2222")
	s, err = forLinux(context.Background(), strings.NewReader(""), os.Stderr, host, testVersion)
	if err != nil || !slices.Contains(s.platform.browser, "xdg-open") || !strings.HasPrefix(s.Remote, "-p 2222 ") {
		t.Errorf("browser %v, remote %q, %v", s.platform.browser, s.Remote, err)
	}
	if len(linux.browser) != 0 {
		t.Error("the platform itself changed")
	}
	if os.Geteuid() != 0 && runtime.GOOS == "linux" {
		if s, err := ForThisHost(context.Background(), strings.NewReader(""), os.Stderr, host, testVersion); err != nil || s.platform.workflow != "linux" {
			t.Errorf("this host is %q, %v", s.platform.workflow, err)
		}
	}
}
