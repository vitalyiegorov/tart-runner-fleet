package contract_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The OOM-protection setup (issue #548, ADR 0104) is a host script the owner
// runs as root, so this drives it against a scratch root with a fake
// systemctl and a fake /proc: the drop-ins it writes, the value it derives
// from the largest profile, the guarded live write to the user manager,
// idempotence, undo and every refusal.

const ubuntuVitaliiMeminfo = "MemTotal:       62327344 kB\nMemAvailable:   34000000 kB\nSwapTotal:       8388604 kB\n"

// fakeSystemctl answers from files in the scratch root: mainpid, loadstate
// and reload_rc, and logs every call.
const fakeSystemctl = `#!/bin/sh
dir=$(dirname "$0")
echo "$*" >>"$dir/systemctl.log"
case "$*" in
*"--property MainPID"*) [ "$(cat "$dir/mainpid")" = FAIL ] && exit 1; cat "$dir/mainpid" ;;
*"--property LoadState"*) cat "$dir/loadstate"; exit "$(cat "$dir/loadstate_rc")" ;;
*"--user"*daemon-reload*) exit "$(cat "$dir/reload_rc")" ;;
esac
exit 0
`

var oomUID = strconv.Itoa(os.Getuid())

type oomHost struct {
	t    *testing.T
	root string
}

func newOOMHost(t *testing.T) oomHost {
	t.Helper()
	// The script is for Linux hosts and takes its lock with flock(1), which
	// macOS does not ship.
	if runtime.GOOS != "linux" {
		t.Skip("oom-protection.sh runs on Linux only")
	}
	host := oomHost{t: t, root: t.TempDir()}
	for path, body := range map[string]string{
		"meminfo": ubuntuVitaliiMeminfo, "systemctl": fakeSystemctl, "mainpid": "4242\n",
		"loadstate": "loaded\n", "loadstate_rc": "0\n", "reload_rc": "0\n",
		"proc/4242/oom_score_adj": "100\n", "proc/4242/comm": "systemd\n",
		"proc/4242/cgroup": "0::/user.slice/user-" + oomUID + ".slice/user@" + oomUID + ".service/init.scope\n",
	} {
		host.write(path, body)
	}
	return host
}

func (h oomHost) write(path, body string) {
	h.t.Helper()
	full := filepath.Join(h.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

func (h oomHost) read(path string) string {
	h.t.Helper()
	body, err := os.ReadFile(filepath.Join(h.root, path))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(body)
}

// adj is the user manager's score in the fake /proc. A real proc file takes
// each write whole; the fake is a regular file written in place, so only its
// first field is the value.
func (h oomHost) adj() string {
	h.t.Helper()
	fields := strings.Fields(h.read("proc/4242/oom_score_adj"))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func (h oomHost) exists(path string) bool {
	_, err := os.Stat(filepath.Join(h.root, path))
	return err == nil
}

// run executes the real script and returns its output and whether it succeeded.
func (h oomHost) run(args ...string) (string, bool) {
	h.t.Helper()
	script, err := filepath.Abs("../../deploy/oom-protection/oom-protection.sh")
	if err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), "UNYOKE_OOM_ROOT="+h.root, "UNYOKE_OOM_PAGESIZE=4096",
		"UNYOKE_OOM_MEMINFO="+filepath.Join(h.root, "meminfo"), "SYSTEMCTL="+filepath.Join(h.root, "systemctl"))
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func (h oomHost) mustRun(args ...string) string {
	h.t.Helper()
	out, ok := h.run(args...)
	if !ok {
		h.t.Fatalf("oom-protection.sh %v failed:\n%s", args, out)
	}
	return out
}

func (h oomHost) mustRefuse(want string, args ...string) {
	h.t.Helper()
	out, ok := h.run(args...)
	if ok || !strings.Contains(out, want) {
		h.t.Fatalf("oom-protection.sh %v: ok=%v, want a refusal naming %q:\n%s", args, ok, want, out)
	}
}

var oomDropins = map[string]string{
	"etc/systemd/user.conf.d/50-unyoke-oom-protection.conf":                                "DefaultOOMScoreAdjust=200\n",
	"etc/systemd/system/user@" + oomUID + ".service.d/50-unyoke-oom-protection.conf":       "OOMScoreAdjust=-239\n",
	"etc/systemd/user/tart-runner-fleet-authority.service.d/50-unyoke-oom-protection.conf": "OOMScoreAdjust=-239\n",
}

const oomState = "var/lib/unyoke-oom-protection/user-"

func TestOOMProtectionScriptAppliesIdempotentlyAndUndoes(t *testing.T) {
	host := newOOMHost(t)
	host.write("proc/4242/oom_score_adj", "150\n")

	// ubuntu-vitalii's largest profile, linux-4x16, needs -239 (ADR 0104).
	if out := host.mustRun(oomUID, "16384"); !strings.Contains(out, "oom_score_adj -239") {
		t.Fatalf("derived the wrong adjustment:\n%s", out)
	}
	for path, want := range oomDropins {
		if body := host.read(path); !strings.HasSuffix(body, want) {
			t.Fatalf("%s = %q, want suffix %q", path, body, want)
		}
	}
	if got := host.adj(); got != "-239" {
		t.Fatalf("the running user manager was given %q", got)
	}
	if log := host.read("systemctl.log"); !strings.Contains(log, "daemon-reload") || strings.Contains(log, "restart") {
		t.Fatalf("systemctl calls: %s", log)
	}

	if again := host.mustRun(oomUID, "16384"); strings.Count(again, "unchanged: ") != len(oomDropins) {
		t.Fatalf("a second run rewrote a drop-in:\n%s", again)
	}
	host.mustRefuse("pass --unit tart-runner-fleet-authority.service", "--unit", "tart-runner-fleet.service", "--undo", oomUID)

	host.mustRun("--undo", oomUID)
	for path := range oomDropins {
		if host.exists(path) {
			t.Fatalf("undo left %s", path)
		}
	}
	if host.exists(oomState + oomUID + ".state") {
		t.Fatal("undo left its state file")
	}
	// The value the manager ran at before the first apply, not a stock guess.
	if got := host.adj(); got != "150" {
		t.Fatalf("undo gave the user manager %q, want the saved 150", got)
	}
}

func TestOOMProtectionScriptUndoWithoutASetupChangesNothing(t *testing.T) {
	host := newOOMHost(t)
	if out := host.mustRun("--undo", oomUID); !strings.Contains(out, "nothing to undo") {
		t.Fatalf("undo without a setup:\n%s", out)
	}
	if got := host.adj(); got != "100" {
		t.Fatalf("undo without a setup wrote %q", got)
	}
	if log := host.read("systemctl.log"); strings.Contains(log, "daemon-reload") {
		t.Fatalf("undo without a setup reloaded: %s", log)
	}
}

func TestOOMProtectionScriptDryRunChangesNothing(t *testing.T) {
	host := newOOMHost(t)
	out := host.mustRun("--dry-run", oomUID, "16384")
	if !strings.Contains(out, "would write: ") || !strings.Contains(out, "dry run: nothing changed") {
		t.Fatalf("dry run output:\n%s", out)
	}
	if host.exists("etc") || host.exists("var") {
		t.Fatal("dry run wrote files")
	}
	if got := host.adj(); got != "100" {
		t.Fatalf("dry run wrote the manager's value: %q", got)
	}
}

// A PID that no longer belongs to the user manager gets nothing written.
func TestOOMProtectionScriptRefusesAReusedPID(t *testing.T) {
	host := newOOMHost(t)
	host.write("proc/4242/comm", "bash\n")
	host.mustRefuse("no longer user@"+oomUID+".service's manager", oomUID, "16384")
	if host.adj() == "-239" {
		t.Fatal("a reused PID was given the value")
	}
	host = newOOMHost(t)
	host.write("proc/4242/cgroup", "0::/system.slice/sshd.service\n")
	host.mustRefuse("no longer user@", oomUID, "16384")
}

func TestOOMProtectionScriptRefusesAUnitThatIsNotLoaded(t *testing.T) {
	host := newOOMHost(t)
	host.write("loadstate", "not-found\n")
	host.mustRefuse("tart-runner-fleet-observe.service is not loaded", "--unit", "tart-runner-fleet-observe.service", oomUID, "16384")
	if host.exists("etc") {
		t.Fatal("drop-ins were written for a unit that is not loaded")
	}
}

// The DefaultOOMScoreAdjust pin is machine-wide, so a different value someone
// else set is never overridden; the same value is fine.
func TestOOMProtectionScriptNeverOverridesAnotherDefaultOOMScoreAdjust(t *testing.T) {
	host := newOOMHost(t)
	host.write("etc/systemd/user.conf.d/10-site.conf", "[Manager]\nDefaultOOMScoreAdjust = 300\n")
	host.mustRefuse("10-site.conf already sets DefaultOOMScoreAdjust=300", oomUID, "16384")
	host.write("etc/systemd/user.conf.d/10-site.conf", "[Manager]\n#DefaultOOMScoreAdjust=300\nDefaultOOMScoreAdjust=200\n")
	host.mustRun(oomUID, "16384")
}

// A user manager that is running and fails to reload leaves the setup
// incomplete, which must not read as done; one that is not running reads the
// drop-ins when it starts.
func TestOOMProtectionScriptFailsWhenTheUserManagerCannotReload(t *testing.T) {
	host := newOOMHost(t)
	host.write("reload_rc", "1\n")
	host.mustRefuse("the setup is incomplete", oomUID, "16384")

	host = newOOMHost(t)
	host.mustRun(oomUID, "16384")
	host.write("mainpid", "0\n")
	host.write("reload_rc", "1\n")
	if out := host.mustRun("--undo", oomUID); !strings.Contains(out, "is not running") {
		t.Fatalf("undo with the manager stopped:\n%s", out)
	}
	host.mustRefuse("is not running", oomUID, "16384")
}

func TestOOMProtectionScriptRefusesSizesItCannotProtect(t *testing.T) {
	host := newOOMHost(t)
	host.mustRefuse("needs -1000 on this host", oomUID, "69058")
	host.mustRefuse("from 1 to 9999999", oomUID, "99999999999999999999")
	host.mustRefuse("from 1 to 9999999", oomUID, "0")
}

// A conflicting setting on a last line with no trailing newline still counts.
func TestOOMProtectionScriptReadsAConflictOnALastLineWithoutANewline(t *testing.T) {
	host := newOOMHost(t)
	host.write("etc/systemd/user.conf.d/10-site.conf", "[Manager]\nDefaultOOMScoreAdjust=300")
	host.mustRefuse("10-site.conf already sets DefaultOOMScoreAdjust=300", oomUID, "16384")
}

// A failed MainPID lookup is never read as a stopped manager, and a prior score
// that cannot be read or was recorded wrong is never saved or restored.
func TestOOMProtectionScriptNeverLosesTheRecordedScore(t *testing.T) {
	host := newOOMHost(t)
	host.mustRun(oomUID, "16384")
	host.write("mainpid", "FAIL\n")
	host.mustRefuse("cannot look up user@"+oomUID+".service's MainPID", "--undo", oomUID)
	if !host.exists(oomState+oomUID+".state") || host.adj() != "-239" {
		t.Fatal("a failed lookup let undo drop the record or touch the manager")
	}
	host.mustRefuse("cannot look up", oomUID, "16384")

	host.write("mainpid", "4242\n")
	host.write(oomState+oomUID+".state", "unit=tart-runner-fleet-authority.service\nmanager_adj=\n")
	host.mustRefuse("records manager_adj '', not a score", "--undo", oomUID)
	if !host.exists(oomState + oomUID + ".state") {
		t.Fatal("undo dropped a record it could not restore from")
	}

	host = newOOMHost(t)
	if err := os.Remove(filepath.Join(host.root, "proc/4242/oom_score_adj")); err != nil {
		t.Fatal(err)
	}
	host.mustRefuse("cannot read user@"+oomUID+".service's oom_score_adj", oomUID, "16384")
	if host.exists("etc") || host.exists("var") {
		t.Fatal("apply wrote files without a prior score to record")
	}
}

// The pin and the unit drop-in are shared host-wide, so a second uid can
// neither set up over the first nor undo files the first still records.
func TestOOMProtectionScriptKeepsOneOwnerOfTheSharedDropins(t *testing.T) {
	other := oomState + "99999.state"
	host := newOOMHost(t)
	host.write(other, "unit=tart-runner-fleet-authority.service\nmanager_adj=100\n")
	host.mustRefuse("user-99999.state already records a setup", oomUID, "16384")
	if host.exists("etc") || host.exists(oomState+oomUID+".state") {
		t.Fatal("apply wrote files while another uid owns the setup")
	}

	host = newOOMHost(t)
	host.mustRun(oomUID, "16384")
	host.write(other, "unit=tart-runner-fleet-authority.service\nmanager_adj=100\n")
	host.mustRefuse("user-99999.state still records a setup", "--undo", oomUID)
	for path := range oomDropins {
		if !host.exists(path) {
			t.Fatalf("undo removed %s while another uid records it", path)
		}
	}
}

// Undo validates everything before it changes anything: a manager whose
// identity no longer checks out leaves every drop-in and the record in place.
func TestOOMProtectionScriptUndoChangesNothingBeforeTheManagerChecksOut(t *testing.T) {
	host := newOOMHost(t)
	host.mustRun(oomUID, "16384")
	host.write("proc/4242/cgroup", "0::/system.slice/sshd.service\n")
	host.mustRefuse("no longer user@"+oomUID+".service's manager", "--undo", oomUID)
	for path := range oomDropins {
		if !host.exists(path) {
			t.Fatalf("undo removed %s before refusing", path)
		}
	}
	if !host.exists(oomState + oomUID + ".state") {
		t.Fatal("undo dropped the record before refusing")
	}
}

// A LoadState printed by a systemctl that failed is not evidence.
func TestOOMProtectionScriptRefusesALoadStateFromAFailedLookup(t *testing.T) {
	host := newOOMHost(t)
	host.write("loadstate_rc", "1\n")
	host.mustRefuse("cannot look up the LoadState", oomUID, "16384")
	if host.exists("etc") || host.exists("var") {
		t.Fatal("apply wrote files after a failed LoadState lookup")
	}
}

// The prior score is read from the process whose identity was checked: a
// reused PID's score is never recorded, so undo can never restore it to the
// real manager.
func TestOOMProtectionScriptNeverRecordsAReusedPIDsScore(t *testing.T) {
	host := newOOMHost(t)
	host.write("proc/4242/comm", "bash\n")
	host.write("proc/4242/oom_score_adj", "450\n")
	host.mustRefuse("no longer user@", oomUID, "16384")
	if host.exists(oomState + oomUID + ".state") {
		t.Fatalf("recorded a reused PID's score: %s", host.read(oomState+oomUID+".state"))
	}
}

// One run at a time: a second run fails fast while the host-wide lock is held.
func TestOOMProtectionScriptFailsFastWhileAnotherRunHoldsTheLock(t *testing.T) {
	host := newOOMHost(t)
	host.write("run/lock/unyoke-oom-protection.lock", "")
	lock, err := os.OpenFile(filepath.Join(host.root, "run/lock/unyoke-oom-protection.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	host.mustRefuse("another oom-protection.sh run holds", oomUID, "16384")
	host.mustRefuse("another oom-protection.sh run holds", "--undo", oomUID)
	if host.exists("etc") || host.exists("var") {
		t.Fatal("a run wrote files without the lock")
	}
}

// systemd reads user.conf from vendor and runtime directories too, so a
// conflicting value there is refused like one in /etc; 200 anywhere is fine.
func TestOOMProtectionScriptReadsEveryUserConfLocation(t *testing.T) {
	for _, path := range []string{
		"usr/lib/systemd/user.conf", "usr/lib/systemd/user.conf.d/10-vendor.conf",
		"usr/local/lib/systemd/user.conf.d/10-local.conf", "run/systemd/user.conf.d/10-runtime.conf",
	} {
		host := newOOMHost(t)
		host.write(path, "[Manager]\nDefaultOOMScoreAdjust=300\n")
		host.mustRefuse(filepath.Base(path)+" already sets DefaultOOMScoreAdjust=300", oomUID, "16384")
		if host.exists("etc") {
			t.Fatalf("%s: apply wrote files over a conflicting vendor setting", path)
		}
	}
	host := newOOMHost(t)
	host.write("usr/lib/systemd/user.conf.d/10-vendor.conf", "[Manager]\nDefaultOOMScoreAdjust=200\n")
	host.mustRun(oomUID, "16384")
}
