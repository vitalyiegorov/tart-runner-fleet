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
}

func newInstallHost(t *testing.T) installHost {
	t.Helper()
	h := installHost{t: t, home: t.TempDir(), served: t.TempDir()}
	h.root = filepath.Join(h.home, "Library/Application Support/tart-runner-fleet")
	h.write(filepath.Join(h.served, "bin/curl"), fakeCurl)
	h.write(filepath.Join(h.served, "bin/uname"), "#!/bin/sh\n[ \"$1\" = -s ] && echo Darwin || echo arm64\n")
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
	name := "tart-runner-fleet-" + installVersion + "-darwin-arm64.tar.gz"
	h.write(filepath.Join(h.served, name), archive.String())
	h.write(filepath.Join(h.served, "SHA256SUMS"), fmt.Sprintf("%x  %s\n%x  fleet\n", sha256.Sum256(archive.Bytes()), name, sha256.Sum256([]byte(fakeFleet))))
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
	command.Env = append(os.Environ(), "HOME="+h.home, "SERVED="+h.served, "PATH="+filepath.Join(h.served, "bin")+":"+os.Getenv("PATH"))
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
	h := newInstallHost(t)
	for range 2 {
		output, err := h.run()
		if err == nil || !strings.Contains(output, "Open Terminal and run: \""+h.root+"/releases/"+installVersion+"/fleet\" setup") {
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
	if count := strings.Count(string(log), "darwin-arm64.tar.gz"); count != 1 {
		t.Errorf("the archive was downloaded %d times", count)
	}
	h.write(filepath.Join(release, "fleet"), "damaged")
	if output, err := h.run(); err == nil || !strings.Contains(output, "is damaged") {
		t.Errorf("%v: %s", err, output)
	}
}

func TestInstallScriptKeepsNothingItCannotVerify(t *testing.T) {
	archive := "tart-runner-fleet-" + installVersion + "-darwin-arm64.tar.gz"
	for name, tc := range map[string]struct {
		prepare func(installHost)
		want    string
	}{
		"damaged archive":     {func(h installHost) { h.write(filepath.Join(h.served, archive), "damaged") }, "does not match its checksum"},
		"unlisted archive":    {func(h installHost) { h.write(filepath.Join(h.served, "SHA256SUMS"), "00  other\n") }, "does not list its own archive"},
		"another release":     {func(h installHost) { h.publish("v0.1.6") }, "holds another release"},
		"unusable version":    {func(h installHost) { h.write(filepath.Join(h.served, "RELEASE_VERSION"), "v1/../..\n") }, "no usable version"},
		"root":                {func(h installHost) { h.write(filepath.Join(h.served, "bin/id"), "#!/bin/sh\necho 0\n") }, "without sudo"},
		"another machine":     {func(h installHost) { h.write(filepath.Join(h.served, "bin/uname"), "#!/bin/sh\necho Linux\n") }, "Apple silicon"},
		"download that fails": {func(h installHost) { _ = os.Remove(filepath.Join(h.served, archive)) }, archive},
	} {
		t.Run(name, func(t *testing.T) {
			h := newInstallHost(t)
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

func TestInstallScriptLeavesAnInstallationAlone(t *testing.T) {
	for _, files := range [][]string{
		{"Library/Application Support/tart-runner-fleet/state/fleet.json"},
		{"Library/Application Support/tart-runner-fleet/state/fleet.db"},
		{"Library/LaunchAgents/com.vitalyiegorov.tart-runner-fleet.plist"},
		{"Library/Application Support/tart-runner-fleet/state/setup.json", "Library/Application Support/tart-runner-fleet/state/installed-generation.json"},
	} {
		h := newInstallHost(t)
		for _, file := range files {
			h.write(filepath.Join(h.home, file), "theirs")
		}
		output, err := h.run()
		if err != nil || !strings.Contains(output, "Nothing was changed") || len(h.installed()) != 0 {
			t.Errorf("%v: %v: %s", files, err, output)
		}
	}
}
