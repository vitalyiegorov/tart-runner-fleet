package contract_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const installVersion = "v0.1.7+main.0123456789ab"

const fakeFleet = "#!/bin/sh\necho started\n"

// fakeCurl serves the files of one directory by the last part of their address.
const fakeCurl = `#!/bin/sh
output=
while [ $# -gt 1 ]; do
  [ "$1" = -o ] && output=$2
  shift
done
echo "$1" >>"$SERVED/log"
case "$1" in
https://github.com/vitalyiegorov/tart-runner-fleet/releases/*) ;;
*) exit 6 ;;
esac
if [ -n "$output" ]; then cp "$SERVED/${1##*/}" "$output"; else cat "$SERVED/${1##*/}"; fi
`

type installHost struct {
	t                  *testing.T
	home, served, root string
	// platform is the end of the archive's name, and controller the executable's in SHA256SUMS.
	platform, controller string
}

// installSystems are the two that install.sh supports.
var installSystems = map[string]func(*testing.T) installHost{"mac": newInstallHost, "linux": newLinuxInstallHost}

func newInstallHost(t *testing.T) installHost {
	t.Helper()
	return newInstallHostOn(t, "Darwin", "arm64", installHost{root: "Library/Application Support/tart-runner-fleet", platform: "darwin-arm64", controller: "fleet"})
}

func newLinuxInstallHost(t *testing.T) installHost {
	t.Helper()
	return newInstallHostOn(t, "Linux", "x86_64", installHost{root: ".local/share/tart-runner-fleet", platform: "linux-amd64", controller: "fleet-linux-amd64"})
}

func newInstallHostOn(t *testing.T, system, machine string, h installHost) installHost {
	t.Helper()
	h.t, h.home, h.served = t, t.TempDir(), t.TempDir()
	h.root = filepath.Join(h.home, h.root)
	h.write(filepath.Join(h.served, "bin/curl"), fakeCurl)
	h.write(filepath.Join(h.served, "bin/uname"), "#!/bin/sh\n[ \"$1\" = -s ] && echo "+system+" || echo "+machine+"\n")
	h.write(filepath.Join(h.served, "bin/id"), "#!/bin/sh\necho 501\n")
	h.write(filepath.Join(h.served, "RELEASE_VERSION"), installVersion+"\n")
	h.publish(installVersion)
	return h
}

func (h installHost) write(path, body string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		h.t.Fatal(err)
	}
}

func (h installHost) publish(contains string) {
	h.t.Helper()
	var archive bytes.Buffer
	zip := gzip.NewWriter(&archive)
	members := tar.NewWriter(zip)
	for name, body := range map[string]string{"fleet": fakeFleet, "RELEASE_VERSION": contains + "\n"} {
		if err := members.WriteHeader(&tar.Header{Name: name, Mode: 0o700, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			h.t.Fatal(err)
		}
		if _, err := members.Write([]byte(body)); err != nil {
			h.t.Fatal(err)
		}
	}
	_ = members.Close()
	_ = zip.Close()
	name := "tart-runner-fleet-" + installVersion + "-" + h.platform + ".tar.gz"
	h.write(filepath.Join(h.served, name), archive.String())
	h.write(filepath.Join(h.served, "SHA256SUMS"), fmt.Sprintf("%x  %s\n%x  %s\n", sha256.Sum256(archive.Bytes()), name, sha256.Sum256([]byte(fakeFleet)), h.controller))
}

// run starts the script as a pipe does, and without a terminal.
func (h installHost) run() (string, error) {
	h.t.Helper()
	script, err := os.Open(filepath.Join(documentationRoot(h.t), "install.sh"))
	if err != nil {
		h.t.Fatal(err)
	}
	defer script.Close()
	command := exec.Command("sh")
	command.Stdin = script
	command.Env = append(os.Environ(), "HOME="+h.home, "SERVED="+h.served, "XDG_DATA_HOME=relative", "XDG_CONFIG_HOME=", "PATH="+filepath.Join(h.served, "bin")+":"+os.Getenv("PATH"))
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	output, err := command.CombinedOutput()
	return string(output), err
}

func (h installHost) installed() []string {
	entries, _ := os.ReadDir(filepath.Join(h.root, "releases"))
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestInstallScriptUnpacksAVerifiedReleaseOnce(t *testing.T) {
	for name, host := range installSystems {
		t.Run(name, func(t *testing.T) { unpacksAVerifiedReleaseOnce(t, host(t)) })
	}
}

func unpacksAVerifiedReleaseOnce(t *testing.T, h installHost) {
	t.Helper()
	for range 2 {
		output, err := h.run()
		if err == nil || !strings.Contains(output, "Open a terminal and run: \""+h.root+"/releases/"+installVersion+"/fleet\" setup") {
			t.Fatalf("%v: %s", err, output)
		}
		if names := h.installed(); len(names) != 1 || names[0] != installVersion {
			t.Fatalf("releases = %v", names)
		}
	}
	release := filepath.Join(h.root, "releases", installVersion)
	if _, err := os.Stat(filepath.Join(release, "SHA256SUMS")); err != nil {
		t.Error(err)
	}
	if output, err := exec.Command(filepath.Join(release, "fleet")).Output(); err != nil || string(output) != "started\n" {
		t.Errorf("fleet: %q, %v", output, err)
	}
	// The documented uninstall command works before setup has finished.
	if target, err := os.Readlink(filepath.Join(h.root, "current")); err != nil || target != release {
		t.Errorf("current -> %q, %v", target, err)
	}
	log, _ := os.ReadFile(filepath.Join(h.served, "log"))
	if count := strings.Count(string(log), h.platform+".tar.gz"); count != 1 {
		t.Errorf("the archive was downloaded %d times", count)
	}
	sums, _ := os.ReadFile(filepath.Join(release, "SHA256SUMS"))
	h.write(filepath.Join(release, "SHA256SUMS"), "")
	if output, err := h.run(); err == nil || !strings.Contains(output, "is damaged") {
		t.Errorf("an executable without a checksum ran: %v: %s", err, output)
	}
	h.write(filepath.Join(release, "SHA256SUMS"), string(sums))
	h.write(filepath.Join(release, "fleet"), "damaged")
	if output, err := h.run(); err == nil || !strings.Contains(output, "is damaged") {
		t.Errorf("%v: %s", err, output)
	}
}

func TestInstallScriptKeepsNothingItCannotVerify(t *testing.T) {
	archive := func(h installHost) string {
		return filepath.Join(h.served, "tart-runner-fleet-"+installVersion+"-"+h.platform+".tar.gz")
	}
	for name, tc := range map[string]struct {
		prepare func(installHost)
		want    string
	}{
		"damaged archive":     {func(h installHost) { h.write(archive(h), "damaged") }, "does not match its checksum"},
		"unlisted archive":    {func(h installHost) { h.write(filepath.Join(h.served, "SHA256SUMS"), "00  other\n") }, "does not list its own archive"},
		"another release":     {func(h installHost) { h.publish("v0.1.6") }, "holds another release"},
		"unusable version":    {func(h installHost) { h.write(filepath.Join(h.served, "RELEASE_VERSION"), "v1/../..\n") }, "no usable version"},
		"root":                {func(h installHost) { h.write(filepath.Join(h.served, "bin/id"), "#!/bin/sh\necho 0\n") }, "without sudo"},
		"another machine":     {func(h installHost) { h.write(filepath.Join(h.served, "bin/uname"), "#!/bin/sh\necho FreeBSD\n") }, "x86-64 Linux machine is required"},
		"download that fails": {func(h installHost) { _ = os.Remove(archive(h)) }, installVersion},
	} {
		for system, host := range installSystems {
			t.Run(name+" on "+system, func(t *testing.T) {
				h := host(t)
				tc.prepare(h)
				output, err := h.run()
				if err == nil || !strings.Contains(output, tc.want) {
					t.Errorf("%v: %s", err, output)
				}
				if names := h.installed(); len(names) != 0 {
					t.Errorf("kept %v", names)
				}
			})
		}
	}
}

func TestInstallScriptLeavesAnInstallationAlone(t *testing.T) {
	for _, files := range [][]string{
		{"Library/Application Support/tart-runner-fleet/state/fleet.json"},
		{"Library/Application Support/tart-runner-fleet/state/fleet.db"},
		{"Library/LaunchAgents/com.vitalyiegorov.tart-runner-fleet.plist"},
		{"Library/Application Support/tart-runner-fleet/state/setup.json", "Library/Application Support/tart-runner-fleet/state/installed-generation.json"},
		{".local/share/tart-runner-fleet/state/fleet.json"},
		{".local/share/tart-runner-fleet/state/fleet.db"},
		{".config/systemd/user/tart-runner-fleet.service"},
		{".config/systemd/user/tart-runner-fleet-authority.service"},
		{".config/systemd/user/tart-runner-fleet-shadow.service"},
		{".config/systemd/user/tart-runner-fleet-canary.service"},
		{".config/systemd/user/tart-runner-fleet-updater.timer"},
		{".config/systemd/user/tart-runner-fleet-updater.service"},
		{".local/share/tart-runner-fleet/state/setup.json", ".local/share/tart-runner-fleet/state/installed-generation.json"},
	} {
		h := newInstallHost(t)
		if strings.HasPrefix(files[0], ".") {
			h = newLinuxInstallHost(t)
		}
		for _, file := range files {
			h.write(filepath.Join(h.home, file), "theirs")
		}
		output, err := h.run()
		if err != nil || !strings.Contains(output, "Nothing was changed") || len(h.installed()) != 0 {
			t.Errorf("%v: %v: %s", files, err, output)
		}
	}
}
