package autoupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalHostConstructionAndCurrentFailClosed(t *testing.T) {
	valid := LocalHostConfig{RootDir: "/root", StateDir: "/state", LaunchAgentsDir: "/agents", Domain: "gui/1",
		Repository: "owner/repo", ReadyAttempts: 1, ReadyDelay: time.Second}
	tests := []LocalHostConfig{
		{},
		{RootDir: "relative", StateDir: "/state", LaunchAgentsDir: "/agents", Domain: "gui/1", Repository: "owner/repo", ReadyAttempts: 1},
		{RootDir: "/root", StateDir: "/state", LaunchAgentsDir: "/agents", Domain: "gui/1", Repository: "bad", ReadyAttempts: 1},
		{RootDir: "/root", StateDir: "/state", LaunchAgentsDir: "/agents", Domain: "gui/1", Repository: "owner/repo", ReadyAttempts: 0},
	}
	for _, cfg := range tests {
		if _, err := NewLocalHost(cfg, &fakeCommand{}); !errors.Is(err, ErrInvalidGeneration) {
			t.Fatalf("cfg=%+v error=%v", cfg, err)
		}
	}
	// A node whose service manager is not launchd names no launchd domain, and
	// the transaction refuses before it can half-apply a generation. `user` is
	// exactly what hostpaths.Layout.ServiceDomain reports on ADR 0034's Linux
	// node, so this is the message an operator there actually receives.
	for _, domain := range []string{"", "  ", "user", "systemd", "gui/", "gui/abc", "session/1"} {
		unsupervised := valid
		unsupervised.Domain = domain
		if _, err := NewLocalHost(unsupervised, &fakeCommand{}); !errors.Is(err, ErrUnsupervised) {
			t.Fatalf("domain %q error=%v, want ErrUnsupervised", domain, err)
		}
	}
	for _, domain := range []string{"system", "gui/501", "user/1000", "pid/42"} {
		supervised := valid
		supervised.Domain = domain
		if _, err := NewLocalHost(supervised, &fakeCommand{}); err != nil {
			t.Fatalf("launchd domain %q was rejected: %v", domain, err)
		}
	}

	valid.UpdateInterval = time.Second
	if _, err := NewLocalHost(valid, &fakeCommand{}); !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("short interval error=%v", err)
	}
	if _, err := NewLocalHost(valid, nil); !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("nil command error=%v", err)
	}

	host, _, _, _, _ := hostFixture(t)
	installed := filepath.Join(host.stateDir, InstalledGenerationFile)
	if err := os.Remove(installed); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Current(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing current error=%v", err)
	}
	for _, body := range [][]byte{[]byte(`{"unknown":true}`), []byte(`{`), []byte(`{}`)} {
		if err := os.WriteFile(installed, body, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := host.Current(context.Background()); err == nil {
			t.Fatalf("invalid installed generation accepted: %s", body)
		}
	}
}

func TestInstallBootsTheFirstGenerationAndRemoveUndoesIt(t *testing.T) {
	host, command, _, candidate, canonical := hostFixture(t)
	command.launchPrint = "missing"
	command.fail = map[string]error{"launchctl print gui/501/": missingService(113)}
	if err := os.RemoveAll(host.launchAgentsDir); err != nil {
		t.Fatal(err)
	}
	command.current = ""
	if err := host.Install(context.Background(), candidate); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(canonical); err != nil || !namesPlistArgument(string(body), candidate.ReleaseDir+"/fleet") {
		t.Fatalf("canonical plist %q, %v", body, err)
	}
	if installed, err := host.Current(context.Background()); err != nil || installed != candidate {
		t.Fatalf("installed %+v, %v", installed, err)
	}
	command.calls = nil
	if err := host.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(host.launchAgentsDir); err != nil || len(left) != 0 {
		t.Fatalf("left %v, %v", left, err)
	}
	if _, err := host.Current(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the generation still counts as installed: %v", err)
	}
	// The updater goes first, so that it cannot start what is being stopped.
	if len(command.calls) != 7 || !strings.HasSuffix(command.calls[3], ".updater") || !strings.HasSuffix(command.calls[5], ".authority") {
		t.Fatalf("calls = %q", command.calls)
	}
	// Half of a removal must not look like an installation, nor block the next one.
	installed, journal := filepath.Join(host.stateDir, InstalledGenerationFile), filepath.Join(host.stateDir, UpdateJournalFile)
	for _, path := range []string{installed, journal} {
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command.fail = map[string]error{"launchctl print": errors.New("no such domain")}
	if err := host.Remove(context.Background()); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatalf("services were reported removed without launchd's word: %v", err)
	}
	if _, err := os.Stat(installed); err != nil {
		t.Fatalf("a removal that could not begin changed something: %v", err)
	}
	command.fail = map[string]error{"launchctl print gui/501/": errors.New("input/output error")}
	if err := host.Remove(context.Background()); err == nil || !strings.Contains(err.Error(), "ask launchd about") {
		t.Fatalf("a service that launchd could not look up counts as stopped: %v", err)
	}
	if err := os.WriteFile(installed, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The updater stops and the daemon does not.
	command.fail = map[string]error{".updater": missingService(113)}
	if err := host.Remove(context.Background()); err == nil || !strings.Contains(err.Error(), ".authority did not stop") {
		t.Fatal(err)
	}
	for _, path := range []string{installed, journal} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s outlived the updater: %v", path, err)
		}
	}
	command.fail = nil // launchd still knows the service
	if err := host.Remove(context.Background()); err == nil || !strings.Contains(err.Error(), "did not stop") {
		t.Fatalf("a loaded service was reported removed: %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	host.readyAttempts, host.readyDelay = 2, time.Hour
	if err := host.Remove(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	soon, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if err := host.Remove(soon); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	command.fail = map[string]error{"launchctl print gui/501/": missingService(113)}
	if err := os.MkdirAll(filepath.Join(canonical, "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := host.Remove(context.Background()); err == nil {
		t.Fatal("a LaunchAgent that is still there was reported removed")
	}
}

// What cannot be deleted must not be reported removed.
func TestRemoveReportsAFileThatStays(t *testing.T) {
	for _, name := range []string{InstalledGenerationFile, UpdateJournalFile} {
		host, command, _, _, _ := hostFixture(t)
		command.fail = map[string]error{"launchctl print gui/501/": missingService(113)}
		path := filepath.Join(host.stateDir, name)
		if err := errors.Join(os.RemoveAll(path), os.MkdirAll(filepath.Join(path, "in the way"), 0o700)); err != nil {
			t.Fatal(err)
		}
		if err := host.Remove(context.Background()); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInstallStopsAtTheFirstFailure(t *testing.T) {
	for _, needle := range []string{"config validate", "plutil", "bootstrap", "status --require-healthy"} {
		host, command, _, candidate, _ := hostFixture(t)
		command.fail = map[string]error{needle: errors.New("refused by " + needle)}
		if err := host.Install(context.Background(), candidate); err == nil || !strings.Contains(err.Error(), needle) {
			t.Errorf("%s: %v", needle, err)
		}
		if _, err := os.Stat(filepath.Join(host.launchAgentsDir, UpdaterPlist)); err == nil {
			t.Errorf("%s: the updater was installed", needle)
		}
	}
	host, _, _, candidate, _ := hostFixture(t)
	if err := os.RemoveAll(host.launchAgentsDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(host.launchAgentsDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := host.Install(context.Background(), candidate); err == nil {
		t.Error("a file in place of the LaunchAgents directory was accepted")
	}
}

func TestAdoptRequiresMatchingHealthyBootAndNoTransaction(t *testing.T) {
	host, _, current, _, canonical := hostFixture(t)
	if err := os.WriteFile(canonical, []byte("<string>"+current.ReleaseDir+"/fleet</string><string>--mode=authority</string>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := host.Adopt(context.Background(), current); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(host.launchAgentsDir, UpdaterPlist)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host.stateDir, UpdateJournalFile), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := host.Adopt(context.Background(), current); !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("transaction adoption error=%v", err)
	}
	if err := os.Remove(filepath.Join(host.stateDir, UpdateJournalFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(canonical, []byte("wrong"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := host.Adopt(context.Background(), current); !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("mismatched boot error=%v", err)
	}
	host, command, current, _, canonical := hostFixture(t)
	if err := os.WriteFile(canonical, []byte("<string>"+current.ReleaseDir+"/fleet</string><string>--mode=authority</string>"), 0o600); err != nil {
		t.Fatal(err)
	}
	command.currentErr = errors.New("offline")
	if err := host.Adopt(context.Background(), current); err == nil {
		t.Fatal("unhealthy generation adopted")
	}
	current.ReleaseDir = "relative"
	if err := host.Adopt(context.Background(), current); !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("invalid adoption error=%v", err)
	}
}

func TestValidationAndPreparationRejectEveryUntrustedBoundary(t *testing.T) {
	t.Run("invalid generation", func(t *testing.T) {
		host, _, _, _, _ := hostFixture(t)
		if err := host.Validate(context.Background(), Generation{}); !errors.Is(err, ErrInvalidGeneration) {
			t.Fatal(err)
		}
	})
	t.Run("canary", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		candidate.Mode = "canary"
		if err := host.Validate(context.Background(), candidate); !errors.Is(err, ErrInvalidGeneration) {
			t.Fatal(err)
		}
	})
	t.Run("release path", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		candidate.ReleaseDir = filepath.Dir(candidate.ReleaseDir)
		if err := host.Validate(context.Background(), candidate); !errors.Is(err, ErrInvalidGeneration) {
			t.Fatal(err)
		}
	})
	t.Run("identity", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		if err := os.WriteFile(filepath.Join(candidate.ReleaseDir, "RELEASE_VERSION"), []byte("wrong"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := host.Validate(context.Background(), candidate); !errors.Is(err, ErrInvalidGeneration) {
			t.Fatal(err)
		}
	})
	t.Run("config", func(t *testing.T) {
		host, command, _, candidate, _ := hostFixture(t)
		command.fail = map[string]error{"config validate": errors.New("schema")}
		if err := host.Validate(context.Background(), candidate); err == nil {
			t.Fatal("candidate config failure ignored")
		}
	})
	t.Run("target mode", func(t *testing.T) {
		for _, mode := range []string{"observe", "shadow", "authority"} {
			host, command, _, candidate, _ := hostFixture(t)
			candidate.Mode = mode
			if err := host.Validate(context.Background(), candidate); err != nil {
				t.Fatalf("mode=%s: %v", mode, err)
			}
			joined := strings.Join(command.calls, "\n")
			if want := "fleet config validate --mode " + mode; !strings.Contains(joined, want) {
				t.Fatalf("mode=%s missing %q in calls:\n%s", mode, want, joined)
			}
		}
	})
	t.Run("template placeholder", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		path := filepath.Join(candidate.ReleaseDir, "com.vitalyiegorov.tart-runner-fleet.authority.plist")
		if err := os.WriteFile(path, []byte("__RELEASE_DIR__/fleet --config=__STATE_DIR__/fleet.json __UNKNOWN__"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); !errors.Is(err, ErrInvalidGeneration) {
			t.Fatal(err)
		}
	})
	t.Run("plist lint", func(t *testing.T) {
		host, command, current, candidate, _ := hostFixture(t)
		command.fail = map[string]error{"plutil -lint": errors.New("bad plist")}
		if err := host.Prepare(context.Background(), current, candidate); err == nil {
			t.Fatal("plist failure ignored")
		}
	})
}

func TestActivationReadinessCommitAndRollbackFaults(t *testing.T) {
	t.Run("missing journal", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		if err := host.Activate(context.Background(), candidate); !errors.Is(err, ErrInvalidGeneration) {
			t.Fatal(err)
		}
	})
	t.Run("bootstrap", func(t *testing.T) {
		host, command, current, candidate, _ := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		command.bootstrap = errors.New("bootstrap")
		if err := host.Activate(context.Background(), candidate); err == nil {
			t.Fatal("bootstrap failure ignored")
		}
	})
	t.Run("readiness identity and retry", func(t *testing.T) {
		host, command, _, candidate, _ := hostFixture(t)
		host.readyAttempts = 2
		host.readyDelay = time.Millisecond
		command.ready = `{"data":{"controllerVersion":"wrong","controllerMode":"authority","ready":{"ok":true}}}`
		if err := host.Ready(context.Background(), candidate); err == nil {
			t.Fatal("wrong controller accepted")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		command.readyErr = errors.New("offline")
		if err := host.Ready(ctx, candidate); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled readiness=%v", err)
		}
	})
	t.Run("updater bootstrap", func(t *testing.T) {
		host, command, _, candidate, _ := hostFixture(t)
		command.fail = map[string]error{"launchctl print": errors.New("missing"), "launchctl bootstrap": errors.New("denied")}
		if err := host.Commit(context.Background(), candidate); err == nil {
			t.Fatal("updater bootstrap failure ignored")
		}
	})
	t.Run("restore updater", func(t *testing.T) {
		host, command, current, candidate, canonical := hostFixture(t)
		updater := filepath.Join(host.launchAgentsDir, UpdaterPlist)
		if err := os.WriteFile(updater, []byte("old-updater"), 0o600); err != nil {
			t.Fatal(err)
		}
		command.readyErr = errors.New("offline")
		if err := (Controller{Host: host}).Apply(context.Background(), candidate); err == nil {
			t.Fatal("readiness failure accepted")
		}
		body, _ := os.ReadFile(updater)
		boot, _ := os.ReadFile(canonical)
		installed, _ := host.Current(context.Background())
		if string(body) != "old-updater" || string(boot) != "old-v1-plist" || installed != current {
			t.Fatalf("updater=%q boot=%q installed=%+v", body, boot, installed)
		}
	})
}

func TestQuiescenceRejectsInvalidIdentityAndOperations(t *testing.T) {
	for _, status := range []string{
		`not-json`,
		`{"data":{"controllerVersion":"wrong","controllerMode":"authority"}}`,
		`{"data":{"controllerVersion":"v1","controllerMode":"authority","operations":{"retrying":1}}}`,
		`{"data":{"controllerVersion":"v1","controllerMode":"authority","instances":[{"count":1}]}}`,
	} {
		host, command, current, _, _ := hostFixture(t)
		command.current = status
		if err := host.ensureQuiescent(context.Background(), current); err == nil {
			t.Fatalf("unsafe status accepted: %s", status)
		}
	}
	host, command, current, _, _ := hostFixture(t)
	command.currentErr = errors.New("offline")
	if err := host.ensureQuiescent(context.Background(), current); err == nil {
		t.Fatal("offline controller accepted")
	}
}

func TestJournalAndServiceHelpers(t *testing.T) {
	host, _, _, _, _ := hostFixture(t)
	if _, err := host.readJournal(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if serviceLabel("observe") != "com.vitalyiegorov.tart-runner-fleet" || !strings.HasSuffix(serviceLabel("authority"), ".authority") {
		t.Fatal("service labels changed")
	}
	journal, _ := json.Marshal(updateJournal{})
	if err := os.WriteFile(filepath.Join(host.stateDir, UpdateJournalFile), journal, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := host.readJournal(); err != nil {
		t.Fatal(err)
	}
}

func TestChecksumVerifierRejectsMissingMalformedAndUnreadableEntries(t *testing.T) {
	dir := t.TempDir()
	if err := verifyChecksums(dir, testTarget); err == nil {
		t.Fatal("missing checksum file accepted")
	}
	for _, sums := range []string{
		"malformed\n",
		strings.Repeat("x", 2<<20),
		strings.Repeat("0", 64) + "  ../fleet\n",
		strings.Repeat("0", 64) + "  fleet\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := verifyChecksums(dir, testTarget); err == nil {
			t.Fatalf("unsafe sums accepted: %.20q", sums)
		}
	}
	body := []byte("fleet")
	digest := sha256.Sum256(body)
	if err := os.WriteFile(filepath.Join(dir, "fleet"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(hex.EncodeToString(digest[:])+"  fleet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyChecksums(dir, testTarget); !errors.Is(err, ErrChecksum) {
		t.Fatalf("incomplete sums error=%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(strings.Repeat("0", 64)+"  ignored\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyChecksums(dir, testTarget); !errors.Is(err, ErrChecksum) {
		t.Fatalf("untracked sums error=%v", err)
	}
}

func TestPrepareActivateCommitAndRollbackFilesystemFailures(t *testing.T) {
	t.Run("rollback missing journal", func(t *testing.T) {
		host, _, current, _, _ := hostFixture(t)
		if err := host.Rollback(context.Background(), current); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	})
	t.Run("template missing", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		if err := os.Remove(filepath.Join(candidate.ReleaseDir, "com.vitalyiegorov.tart-runner-fleet.authority.plist")); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err == nil {
			t.Fatal("missing template accepted")
		}
	})
	t.Run("canonical missing", func(t *testing.T) {
		host, _, current, candidate, canonical := hostFixture(t)
		if err := os.Remove(canonical); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err == nil {
			t.Fatal("missing current boot plist accepted")
		}
	})
	t.Run("generation directory", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		if err := os.WriteFile(filepath.Join(host.rootDir, "launchd"), []byte("blocked"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err == nil {
			t.Fatal("unwritable generation directory accepted")
		}
	})
	t.Run("updater unreadable", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		if err := os.Mkdir(filepath.Join(host.launchAgentsDir, UpdaterPlist), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err == nil {
			t.Fatal("unreadable updater accepted")
		}
	})
	t.Run("journal path", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		journal := filepath.Join(host.stateDir, UpdateJournalFile)
		if err := os.Mkdir(journal, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err == nil {
			t.Fatal("unwritable journal accepted")
		}
	})
	t.Run("prepared missing", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		journal, _ := host.readJournal()
		if err := os.Remove(journal.PreparedPlist); err != nil {
			t.Fatal(err)
		}
		if err := host.Activate(context.Background(), candidate); err == nil {
			t.Fatal("missing prepared plist accepted")
		}
	})
	t.Run("kickstart", func(t *testing.T) {
		host, command, current, candidate, _ := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		command.fail = map[string]error{"launchctl kickstart": errors.New("kickstart")}
		if err := host.Activate(context.Background(), candidate); err == nil {
			t.Fatal("kickstart failure ignored")
		}
	})
	t.Run("installed manifest", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		path := filepath.Join(host.stateDir, InstalledGenerationFile)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := host.Commit(context.Background(), candidate); err == nil {
			t.Fatal("unwritable manifest ignored")
		}
	})
	t.Run("updater install and initial bootstrap", func(t *testing.T) {
		host, command, _, candidate, _ := hostFixture(t)
		command.fail = map[string]error{"launchctl print": errors.New("missing")}
		if err := host.Commit(context.Background(), candidate); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(command.calls, "\n"), "launchctl bootstrap") {
			t.Fatal("initial updater was not bootstrapped")
		}
	})
	t.Run("updater handoff bootstrap", func(t *testing.T) {
		host, command, _, candidate, _ := hostFixture(t)
		command.fail = map[string]error{"launchctl bootstrap gui/501 " + filepath.Join(host.launchAgentsDir, UpdaterHandoffPlist): errors.New("denied")}
		if err := host.Commit(context.Background(), candidate); err == nil {
			t.Fatal("loaded updater handoff failure ignored")
		}
	})
	t.Run("commit cleanup", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		journal := filepath.Join(host.stateDir, UpdateJournalFile)
		replacePathWithNonEmptyDirectory(t, journal)
		if err := host.Commit(context.Background(), candidate); err == nil {
			t.Fatal("cleanup failure ignored")
		}
	})
	t.Run("cleanup preserves commit marker on invalid backup", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		replacePathWithNonEmptyDirectory(t, filepath.Join(host.stateDir, updateBackupUpdaterFile))
		if err := host.clearTransaction(); err == nil {
			t.Fatal("invalid rollback backup accepted")
		}
		if info, err := os.Stat(filepath.Join(host.stateDir, UpdateJournalFile)); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("commit marker removed before cleanup completed: info=%v err=%v", info, err)
		}
	})
	t.Run("rollback boundaries", func(t *testing.T) {
		for _, needle := range []string{"launchctl bootstrap", "launchctl kickstart"} {
			host, command, current, candidate, _ := hostFixture(t)
			if err := host.Prepare(context.Background(), current, candidate); err != nil {
				t.Fatal(err)
			}
			command.fail = map[string]error{needle: errors.New("denied")}
			if err := host.Rollback(context.Background(), current); err == nil {
				t.Fatalf("%s failure ignored", needle)
			}
		}
		host, _, current, candidate, _ := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		journal, _ := host.readJournal()
		if err := os.Remove(journal.BackupPlist); err != nil {
			t.Fatal(err)
		}
		if err := host.Rollback(context.Background(), current); err == nil {
			t.Fatal("missing rollback plist ignored")
		}
	})
	t.Run("rollback canonical", func(t *testing.T) {
		host, _, current, candidate, canonical := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		replaceFileWithDirectory(t, canonical)
		if err := host.Rollback(context.Background(), current); err == nil {
			t.Fatal("canonical rollback failure ignored")
		}
	})
	t.Run("rollback updater backup", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		updater := filepath.Join(host.launchAgentsDir, UpdaterPlist)
		if err := os.WriteFile(updater, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		journal, _ := host.readJournal()
		if err := os.Remove(journal.BackupUpdater); err != nil {
			t.Fatal(err)
		}
		if err := host.Rollback(context.Background(), current); err == nil {
			t.Fatal("missing updater backup ignored")
		}
	})
	t.Run("rollback removes new updater", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		updater := filepath.Join(host.launchAgentsDir, UpdaterPlist)
		if err := os.Mkdir(updater, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(updater, "child"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := host.Rollback(context.Background(), current); err == nil {
			t.Fatal("updater removal failure ignored")
		}
	})
}

func TestRemainingGenerationFilesystemBoundaries(t *testing.T) {
	t.Run("observe template", func(t *testing.T) {
		host, command, current, candidate, _ := hostFixture(t)
		current.Mode, candidate.Mode = "observe", "observe"
		command.current = `{"data":{"controllerVersion":"v1","controllerMode":"observe","queues":[],"instances":[],"operations":{}}}`
		if err := os.WriteFile(filepath.Join(candidate.ReleaseDir, CanonicalPlist), []byte("__RELEASE_DIR__/fleet --config=__STATE_DIR__/fleet.json --mode=observe"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("config argument cardinality", func(t *testing.T) {
		for name, template := range map[string]string{
			"missing":   "__RELEASE_DIR__/fleet --mode=authority",
			"duplicate": "__RELEASE_DIR__/fleet --config=__STATE_DIR__/fleet.json --config=__STATE_DIR__/fleet.json --mode=authority",
		} {
			t.Run(name, func(t *testing.T) {
				host, _, current, candidate, _ := hostFixture(t)
				path := filepath.Join(candidate.ReleaseDir, "com.vitalyiegorov.tart-runner-fleet.authority.plist")
				if err := os.WriteFile(path, []byte(template), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := host.Prepare(context.Background(), current, candidate); !errors.Is(err, ErrInvalidGeneration) {
					t.Fatalf("config argument cardinality accepted: %v", err)
				}
			})
		}
	})
	t.Run("prepared path", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		path := filepath.Join(host.rootDir, "launchd", candidate.Version, candidate.Mode+".plist")
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err == nil {
			t.Fatal("unwritable prepared plist accepted")
		}
	})
	t.Run("backup paths", func(t *testing.T) {
		for _, updater := range []bool{false, true} {
			host, _, current, candidate, _ := hostFixture(t)
			blocked := updateBackupFile
			if updater {
				blocked = updateBackupUpdaterFile
				if err := os.WriteFile(filepath.Join(host.launchAgentsDir, UpdaterPlist), []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(filepath.Join(host.stateDir, blocked), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := host.Prepare(context.Background(), current, candidate); err == nil {
				t.Fatalf("unwritable backup accepted: %s", blocked)
			}
		}
	})
	t.Run("activate canonical", func(t *testing.T) {
		host, _, current, candidate, canonical := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		replaceFileWithDirectory(t, canonical)
		if err := host.Activate(context.Background(), candidate); err == nil {
			t.Fatal("unwritable canonical accepted")
		}
	})
	t.Run("commit updater", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		if err := os.Mkdir(filepath.Join(host.launchAgentsDir, UpdaterPlist), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := host.Commit(context.Background(), candidate); err == nil {
			t.Fatal("unwritable updater accepted")
		}
	})
	t.Run("commit updater handoff", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		if err := os.Mkdir(filepath.Join(host.launchAgentsDir, UpdaterHandoffPlist), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := host.Commit(context.Background(), candidate); err == nil {
			t.Fatal("unwritable updater handoff accepted")
		}
	})
	t.Run("commit current generation link", func(t *testing.T) {
		host, _, _, candidate, _ := hostFixture(t)
		current := filepath.Join(host.rootDir, CurrentGenerationLink)
		replacePathWithNonEmptyDirectory(t, current)
		if err := host.Commit(context.Background(), candidate); err == nil {
			t.Fatal("unwritable current generation link accepted")
		}
	})
	t.Run("rollback updater write", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		updater := filepath.Join(host.launchAgentsDir, UpdaterPlist)
		if err := os.WriteFile(updater, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(updater); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(updater, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := host.Rollback(context.Background(), current); err == nil {
			t.Fatal("unwritable updater restore accepted")
		}
	})
	t.Run("rollback updater handoff cleanup", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		handoff := filepath.Join(host.launchAgentsDir, UpdaterHandoffPlist)
		replacePathWithNonEmptyDirectory(t, handoff)
		if err := host.Rollback(context.Background(), current); err == nil {
			t.Fatal("unremovable updater handoff accepted")
		}
	})
	t.Run("rollback installed generation", func(t *testing.T) {
		host, _, current, candidate, _ := hostFixture(t)
		if err := host.Prepare(context.Background(), current, candidate); err != nil {
			t.Fatal(err)
		}
		replaceFileWithDirectory(t, filepath.Join(host.stateDir, InstalledGenerationFile))
		if err := host.Rollback(context.Background(), current); err == nil {
			t.Fatal("unwritable installed generation accepted")
		}
	})
	t.Run("invalid journal", func(t *testing.T) {
		host, _, _, _, _ := hostFixture(t)
		if err := os.WriteFile(filepath.Join(host.stateDir, UpdateJournalFile), []byte(`{`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := host.readJournal(); err == nil {
			t.Fatal("invalid journal accepted")
		}
	})
}

func replaceFileWithDirectory(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func replacePathWithNonEmptyDirectory(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "child"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAtomicWriteRejectsInvalidParents(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWrite(filepath.Join(parent, "child"), []byte("x"), 0o600); err == nil {
		t.Fatal("invalid parent accepted")
	}
}

type failingAtomicFile struct {
	stage string
}

func (f *failingAtomicFile) Name() string { return "/tmp/atomic" }
func (f *failingAtomicFile) Write(body []byte) (int, error) {
	if f.stage == "write" {
		return 0, errors.New("write")
	}
	return len(body), nil
}
func (f *failingAtomicFile) Chmod(os.FileMode) error {
	if f.stage == "chmod" {
		return errors.New("chmod")
	}
	return nil
}
func (f *failingAtomicFile) Sync() error {
	if f.stage == "sync" || f.stage == "dir sync" {
		return errors.New("sync")
	}
	return nil
}
func (f *failingAtomicFile) Close() error {
	if f.stage == "close" || f.stage == "dir close" {
		return errors.New("close")
	}
	return nil
}

func TestAtomicWriteReportsEveryDurabilityFailure(t *testing.T) {
	for _, stage := range []string{"mkdir", "create", "chmod", "write", "sync", "close", "rename", "open dir", "dir sync", "dir close"} {
		t.Run(stage, func(t *testing.T) {
			file := &failingAtomicFile{stage: stage}
			if strings.HasPrefix(stage, "dir ") {
				file = &failingAtomicFile{}
			}
			ops := atomicWriteOps{
				mkdirAll: func(string, os.FileMode) error {
					if stage == "mkdir" {
						return errors.New(stage)
					}
					return nil
				},
				createTemp: func(string, string) (atomicWriteFile, error) {
					if stage == "create" {
						return nil, errors.New(stage)
					}
					return file, nil
				},
				remove: func(string) error { return nil },
				rename: func(string, string) error {
					if stage == "rename" {
						return errors.New(stage)
					}
					return nil
				},
				openDirectory: func(string) (atomicSyncCloser, error) {
					if stage == "open dir" {
						return nil, errors.New(stage)
					}
					return &failingAtomicFile{stage: stage}, nil
				},
			}
			if err := atomicWriteWith("/target/file", []byte("body"), 0o600, ops); err == nil {
				t.Fatalf("%s failure ignored", stage)
			}
		})
	}
	file := &failingAtomicFile{}
	ops := atomicWriteOps{mkdirAll: func(string, os.FileMode) error { return nil },
		createTemp: func(string, string) (atomicWriteFile, error) { return file, nil }, remove: func(string) error { return nil },
		rename: func(string, string) error { return nil }, openDirectory: func(string) (atomicSyncCloser, error) { return file, nil }}
	if err := atomicWriteWith("/target/file", []byte("body"), 0o600, ops); err != nil {
		t.Fatal(err)
	}
}

func TestAtomicSymlinkReportsEveryDurabilityFailure(t *testing.T) {
	for _, stage := range []string{"create", "close", "remove", "symlink", "rename", "open dir", "dir sync", "dir close"} {
		t.Run(stage, func(t *testing.T) {
			file := &failingAtomicFile{stage: stage}
			if strings.HasPrefix(stage, "dir ") {
				file = &failingAtomicFile{}
			}
			removeCalls := 0
			ops := atomicSymlinkOps{
				createTemp: func(string, string) (atomicWriteFile, error) {
					if stage == "create" {
						return nil, errors.New(stage)
					}
					return file, nil
				},
				remove: func(string) error {
					removeCalls++
					if stage == "remove" && removeCalls == 1 {
						return errors.New(stage)
					}
					return nil
				},
				symlink: func(string, string) error {
					if stage == "symlink" {
						return errors.New(stage)
					}
					return nil
				},
				rename: func(string, string) error {
					if stage == "rename" {
						return errors.New(stage)
					}
					return nil
				},
				openDirectory: func(string) (atomicSyncCloser, error) {
					if stage == "open dir" {
						return nil, errors.New(stage)
					}
					return &failingAtomicFile{stage: stage}, nil
				},
			}
			if err := atomicSymlinkWith("/releases/v2", "/root/current", ops); err == nil {
				t.Fatalf("%s failure ignored", stage)
			}
		})
	}
	file := &failingAtomicFile{}
	ops := atomicSymlinkOps{
		createTemp:    func(string, string) (atomicWriteFile, error) { return file, nil },
		remove:        func(string) error { return nil },
		symlink:       func(string, string) error { return nil },
		rename:        func(string, string) error { return nil },
		openDirectory: func(string) (atomicSyncCloser, error) { return file, nil },
	}
	if err := atomicSymlinkWith("/releases/v2", "/root/current", ops); err != nil {
		t.Fatal(err)
	}
}

// retiredExecutables are the names ADR 0019 merged into `fleet`. Both are
// extended by that new name, so `fleet` is a strict prefix of each: a bare
// `strings.Contains(body, releaseDir+"/fleet")` is satisfied by a plist or a
// launchd program that still resolves to the retired executable. Every boot and
// handoff assertion must reject them.
var retiredExecutables = []string{"fleetd", "fleetctl"}

// TestAdoptRejectsACanonicalPlistNamingARetiredExecutable pins the precondition
// the rename silently erased. ADR 0011 requires the boot tuple to name the exact
// generation executable; before the merge, `fleetd` and `fleetctl` were distinct
// strings and this check discriminated between them. Existing negative coverage
// only ever supplied a wholly wrong plist body, which cannot detect the loss.
func TestAdoptRejectsACanonicalPlistNamingARetiredExecutable(t *testing.T) {
	for _, retired := range retiredExecutables {
		t.Run(retired, func(t *testing.T) {
			host, _, current, _, canonical := hostFixture(t)
			body := "<string>" + current.ReleaseDir + "/" + retired + "</string>\n<string>--mode=authority</string>"
			if err := os.WriteFile(canonical, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := host.Adopt(context.Background(), current); !errors.Is(err, ErrInvalidGeneration) {
				t.Fatalf("adopted a generation whose boot plist launches %q: err=%v", retired, err)
			}
		})
	}
}

// TestAdoptAcceptsACanonicalPlistNamingTheExactExecutable keeps the tightened
// precondition satisfiable by a plist rendered from the shipped template, so the
// fix cannot be a blanket rejection.
func TestAdoptAcceptsACanonicalPlistNamingTheExactExecutable(t *testing.T) {
	host, _, current, _, canonical := hostFixture(t)
	body := "<string>" + current.ReleaseDir + "/fleet</string>\n<string>--mode=authority</string>"
	if err := os.WriteFile(canonical, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := host.Adopt(context.Background(), current); err != nil {
		t.Fatalf("rejected a correctly rendered boot plist: %v", err)
	}
}

// TestFinishUpdaterHandoffRejectsALoadedRetiredExecutable pins ADR 0011's gate
// that launchd's loaded program names the exact candidate release. The handoff is
// the most defect-prone path in this repository, so a program name that merely
// starts with the committed one must not satisfy it.
func TestFinishUpdaterHandoffRejectsALoadedRetiredExecutable(t *testing.T) {
	for _, retired := range retiredExecutables {
		t.Run(retired, func(t *testing.T) {
			host, command, _, candidate, _ := committedHandoffFixture(t)
			command.launchPrint = "\tprogram = " + candidate.ReleaseDir + "/" + retired + "\n"
			if err := host.FinishUpdaterHandoff(context.Background(), candidate); !errors.Is(err, ErrInvalidGeneration) {
				t.Fatalf("handoff accepted launchd running %q: err=%v", retired, err)
			}
		})
	}
}

// TestFinishUpdaterHandoffRejectsOutputNamingNoProgram fails closed when
// launchd's output cannot be shown to name the committed executable at all,
// rather than treating an unrecognised format as proof of success.
func TestFinishUpdaterHandoffRejectsOutputNamingNoProgram(t *testing.T) {
	host, command, _, candidate, _ := committedHandoffFixture(t)
	command.launchPrint = "\tstate = running\n\tpid = 1234\n"
	if err := host.FinishUpdaterHandoff(context.Background(), candidate); !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("handoff accepted output that names no program: err=%v", err)
	}
}

// TestFinishUpdaterHandoffAcceptsTheRealLaunchctlShapes keeps both shapes real
// `launchctl print` emits satisfiable: the `program =` line, and argv[0] listed
// on its own line inside the `arguments = { ... }` block.
func TestFinishUpdaterHandoffAcceptsTheRealLaunchctlShapes(t *testing.T) {
	for name, output := range map[string]string{
		"program line": "\tprogram = %s\n\tstate = running\n",
		"arguments":    "\tstate = running\n\targuments = {\n\t\t%s\n\t\tupdate\n\t}\n",
	} {
		t.Run(name, func(t *testing.T) {
			host, command, _, candidate, _ := committedHandoffFixture(t)
			command.launchPrint = strings.Replace(output, "%s", candidate.ReleaseDir+"/fleet", 1)
			if err := host.FinishUpdaterHandoff(context.Background(), candidate); err != nil {
				t.Fatalf("handoff rejected a real launchctl shape: %v", err)
			}
		})
	}
}
