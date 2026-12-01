package contract_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The OOM-protection setup (issue #548, ADR 0104) is a host script the owner
// runs as root, so this drives it against a scratch root with a fake
// systemctl: the drop-ins it writes, the value it derives from the guest
// envelope, the live write to the user manager, idempotence and undo.

const ubuntuVitaliiMeminfo = "MemTotal:       62327344 kB\nMemAvailable:   34000000 kB\nSwapTotal:       8388604 kB\n"

func runOOMScript(t *testing.T, root string, args ...string) string {
	t.Helper()
	script, err := filepath.Abs("../../deploy/oom-protection/oom-protection.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), "UNYOKE_OOM_ROOT="+root,
		"UNYOKE_OOM_MEMINFO="+filepath.Join(root, "meminfo"), "SYSTEMCTL="+filepath.Join(root, "systemctl"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("oom-protection.sh %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func oomScratchRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	fake := "#!/bin/sh\necho \"$*\" >>\"$(dirname \"$0\")/systemctl.log\"\n[ \"$1\" = show ] && echo 4242\nexit 0\n"
	for path, body := range map[string]string{
		"meminfo": ubuntuVitaliiMeminfo, "systemctl": fake, "proc/4242/oom_score_adj": "100\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func readScratch(t *testing.T, root, path string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestOOMProtectionScriptAppliesIdempotentlyAndUndoes(t *testing.T) {
	root := oomScratchRoot(t)
	uid := strconv.Itoa(os.Getuid() + 1)
	files := map[string]string{
		"etc/systemd/user.conf.d/50-unyoke-oom-protection.conf":                                "DefaultOOMScoreAdjust=200\n",
		"etc/systemd/system/user@" + uid + ".service.d/50-unyoke-oom-protection.conf":          "OOMScoreAdjust=-416\n",
		"etc/systemd/user/tart-runner-fleet-authority.service.d/50-unyoke-oom-protection.conf": "OOMScoreAdjust=-416\n",
	}

	// ubuntu-vitalii: a 28672 MiB envelope over 69058 MiB of RAM plus swap.
	out := runOOMScript(t, root, uid, "28672")
	if !strings.Contains(out, "oom_score_adj -416") {
		t.Fatalf("derived the wrong adjustment:\n%s", out)
	}
	for path, want := range files {
		if body := readScratch(t, root, path); !strings.HasSuffix(body, want) {
			t.Fatalf("%s = %q, want suffix %q", path, body, want)
		}
	}
	if got := readScratch(t, root, "proc/4242/oom_score_adj"); got != "-416\n" {
		t.Fatalf("the running user manager was given %q", got)
	}
	if log := readScratch(t, root, "systemctl.log"); !strings.Contains(log, "daemon-reload") ||
		strings.Contains(log, "restart") {
		t.Fatalf("systemctl calls: %s", log)
	}

	if again := runOOMScript(t, root, uid, "28672"); strings.Count(again, "unchanged: ") != len(files) {
		t.Fatalf("a second run rewrote a drop-in:\n%s", again)
	}

	runOOMScript(t, root, "--undo", uid)
	for path := range files {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("undo left %s: %v", path, err)
		}
	}
	if got := readScratch(t, root, "proc/4242/oom_score_adj"); got != "100\n" {
		t.Fatalf("undo gave the user manager %q, want the stock 100", got)
	}
}

func TestOOMProtectionScriptDryRunChangesNothing(t *testing.T) {
	root := oomScratchRoot(t)
	out := runOOMScript(t, root, "--dry-run", "1000", "28672")
	if !strings.Contains(out, "would write: ") || !strings.Contains(out, "dry run: nothing changed") {
		t.Fatalf("dry run output:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "etc")); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote under etc: %v", err)
	}
	if got := readScratch(t, root, "proc/4242/oom_score_adj"); got != "100\n" {
		t.Fatalf("dry run wrote the manager's value: %q", got)
	}
}

// An envelope as large as RAM plus swap would need -1000, which also exempts
// guests from their own container's limit, so the script refuses it.
func TestOOMProtectionScriptRefusesAnEnvelopeThatNeedsMinus1000(t *testing.T) {
	root := oomScratchRoot(t)
	script, _ := filepath.Abs("../../deploy/oom-protection/oom-protection.sh")
	cmd := exec.Command("bash", script, "1000", "69058")
	cmd.Env = append(os.Environ(), "UNYOKE_OOM_ROOT="+root, "UNYOKE_OOM_MEMINFO="+filepath.Join(root, "meminfo"),
		"SYSTEMCTL="+filepath.Join(root, "systemctl"))
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "not below this host's RAM plus swap") {
		t.Fatalf("an envelope the size of the host was accepted: %v\n%s", err, out)
	}
}
