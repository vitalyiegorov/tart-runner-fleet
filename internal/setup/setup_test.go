package setup

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/filelock"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/hostpaths"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/provision"
)

const testVersion = "v9.9.9"

var testKey = sync.OnceValue(func() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
})

// world is one machine, one GitHub and one operator with a browser.
type world struct {
	t       *testing.T
	home    string
	setup   Setup
	out     *bytes.Buffer
	github  *httptest.Server
	mu      sync.Mutex
	calls   []string
	fail    map[string]error
	onCall  func(string)
	browser sync.WaitGroup

	accounts     map[string]string
	repositories []repository
	manifest     map[string]any
	form         string
	secrets      []string
	conversion   string
	callback     string
	apps         int
	installed    bool
	appStatus    int
	selection    string
	refuse       string
	uninstalled  bool

	sets     map[int]string
	jobs     map[int]int
	setErr   error
	guests   []executor.Instance
	units    map[string]bool
	built    int
	buildErr error
	cleaned  int
	cleanErr error
	doctored int
}

func newWorld(t *testing.T, answers ...string) *world {
	t.Helper()
	return newWorldOn(t, mac, answers...)
}

func newWorldOn(t *testing.T, platform platform, answers ...string) *world {
	t.Helper()
	w := &world{t: t, units: map[string]bool{}, home: t.TempDir(), out: &bytes.Buffer{}, fail: map[string]error{}, sets: map[int]string{41: "somebody-elses"},
		accounts: map[string]string{"acme": "Organization", "ada": "User"}, repositories: []repository{{FullName: "acme/app", Private: true}}}
	w.github = httptest.NewServer(http.HandlerFunc(w.serveGitHub))
	t.Cleanup(func() { w.browser.Wait(); w.github.Close() })
	system := "darwin"
	if platform.workflow == "linux" {
		system = "linux"
	}
	layout := hostpaths.For(system, w.home, "", func(string) string { return "" }, 501)
	release := filepath.Join(layout.Root, "releases", testVersion)
	w.release(release, system)
	w.setup = Setup{platform: platform, Layout: layout, ReleaseDir: release, Version: testVersion, Out: w.out, Web: w.github.URL, API: w.github.URL + "/api",
		HTTP: w.github.Client(), Command: w, Machine: func(context.Context) (Machine, error) {
			return Machine{CPU: 10, MemoryGB: 24, DiskGB: 494, FreeGB: 200, StoreGB: 200}, nil
		},
		Missing: func(context.Context, bool) []string { return nil },
		Guests:  func(context.Context) ([]executor.Instance, error) { return slices.Clone(w.guests), nil },
		CleanBuild: func(context.Context) error {
			if w.cleanErr == nil {
				w.cleaned++
			}
			return w.cleanErr
		},
		BuildImage: w.build, HealthAddress: "127.0.0.1:1", // nothing listens there
		Poll: time.Millisecond, ReadyAttempts: 3,
		Provision: func(githubscaleset.GitHubAppAdminConfig) (provision.Client, error) { return w, nil },
		Retirer:   func(githubscaleset.GitHubAppAdminConfig) (provision.Retirer, error) { return w, nil },
		Doctor:    func(context.Context) { w.doctored++ },
	}
	w.answers(answers...)
	return w
}

// anotherDaemon answers on the daemon's port until the test ends.
func (w *world) anotherDaemon() {
	w.t.Helper()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = busy.Close() })
	w.setup.HealthAddress = busy.Addr().String()
}

func (w *world) answers(lines ...string) {
	w.setup.In = bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n"))
}

// release unpacks a release as install.sh does.
func (w *world) release(directory, system string) {
	w.t.Helper()
	services, fleet := []string{"launchd/com.vitalyiegorov.tart-runner-fleet.authority.plist"}, "fleet"
	if system == "linux" {
		fleet = autoupdate.SystemdTarget().ControllerAsset()
		services = []string{"systemd/tart-runner-fleet-authority.service", "systemd/tart-runner-fleet-updater.service", "systemd/tart-runner-fleet-updater.timer"}
	}
	files := map[string][]byte{"RELEASE_VERSION": []byte(testVersion + "\n"), "fleet": []byte("binary")}
	for _, service := range services {
		body, err := os.ReadFile("../../" + service)
		if err != nil {
			w.t.Fatal(err)
		}
		files[filepath.Base(service)] = body
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		w.t.Fatal(err)
	}
	var sums strings.Builder
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(directory, name), body, 0o700); err != nil {
			w.t.Fatal(err)
		}
		if name == "fleet" {
			name = fleet
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(body), name)
	}
	if err := os.WriteFile(filepath.Join(directory, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// Run is every command setup starts.
func (w *world) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{filepath.Base(name)}, args...), " ")
	w.mu.Lock()
	w.calls = append(w.calls, call)
	w.mu.Unlock()
	if w.onCall != nil {
		w.onCall(call)
	}
	for needle, err := range w.fail {
		if strings.Contains(call, needle) {
			return nil, err
		}
	}
	switch {
	case strings.HasPrefix(call, "open http://127.0.0.1:"+w.port()):
	case strings.HasPrefix(call, "open http://127.0.0.1:"):
		w.browser.Add(1)
		go func() { defer w.browser.Done(); w.browse(args[0]) }()
	case strings.HasPrefix(call, "fleet config validate --mode authority "):
		file, err := os.Open(args[len(args)-1])
		if err != nil {
			return nil, err
		}
		defer file.Close()
		cfg, err := config.Decode(file)
		if err != nil {
			return nil, err
		}
		for _, set := range cfg.GitHub.Scopes[0].ScaleSets {
			if set.ID == 0 {
				return nil, errors.New("a scale set has no ID")
			}
		}
		return nil, cfg.ValidateAuthority()
	case strings.HasPrefix(call, "fleet status"):
		return []byte(`{"data":{"controllerVersion":"` + testVersion + `","controllerMode":"authority","healthy":{"ok":true}}}`), nil
	case strings.HasPrefix(call, "launchctl print gui/501/"):
		return nil, missingService{}
	case strings.HasPrefix(call, "systemctl --user restart "), strings.HasPrefix(call, "systemctl --user enable "):
		w.units[args[len(args)-1]] = true
	case strings.HasPrefix(call, "systemctl --user stop "):
		for _, unit := range args[2:] {
			delete(w.units, unit)
		}
	case strings.HasPrefix(call, "systemctl --user show -p "):
		if w.units[args[len(args)-1]] {
			return []byte("ActiveState=active\n"), nil
		}
		return []byte("ActiveState=inactive\n"), nil
	case strings.HasPrefix(call, "tart delete "), strings.HasPrefix(call, "podman rm "), strings.HasPrefix(call, "podman image rm "):
		gone := strings.TrimPrefix(args[len(args)-1], "localhost/")
		w.guests = slices.DeleteFunc(w.guests, func(guest executor.Instance) bool { return guest.Name == gone })
	}
	return nil, nil
}

func (w *world) port() string {
	_, port, _ := strings.Cut(w.github.Listener.Addr().String(), ":")
	return port
}

func (w *world) build(_ context.Context, name string) error {
	if w.buildErr != nil {
		return w.buildErr
	}
	w.built++
	w.guests = append(w.guests, executor.Instance{Name: name, Power: domain.InstancePowerStopped})
	return nil
}

var (
	formAction   = regexp.MustCompile(`action="([^"]*)"`)
	formManifest = regexp.MustCompile(`name="manifest" value="([^"]*)"`)
)

// browse is an operator who agrees to everything GitHub shows.
func (w *world) browse(address string) {
	resp, err := http.Get(address)
	if err != nil {
		w.t.Error(err)
		return
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	action, manifest := formAction.FindSubmatch(body), formManifest.FindSubmatch(body)
	if action == nil || manifest == nil {
		w.t.Errorf("the page has no form: %s", body)
		return
	}
	resp, err = http.PostForm(html.UnescapeString(string(action[1])), url.Values{"manifest": {html.UnescapeString(string(manifest[1]))}})
	if err != nil {
		w.t.Error(err)
		return
	}
	_ = resp.Body.Close()
}

func (w *world) secret(value string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Contains(w.secrets, value) {
		w.secrets = append(w.secrets, value)
	}
	return value
}

func (w *world) serveGitHub(rw http.ResponseWriter, req *http.Request) {
	bearer := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if bearer != "" {
		w.secret(bearer)
	}
	asApp := strings.Count(bearer, ".") == 2
	answer := func(status int, body any) { rw.WriteHeader(status); _ = json.NewEncoder(rw).Encode(body) }
	path := req.Method + " " + req.URL.Path
	switch {
	case w.refuse != "" && strings.Contains(path, w.refuse):
		answer(503, nil)
	case strings.HasSuffix(path, "/settings/apps/new"):
		w.form = strings.TrimPrefix(path, "POST ")
		if err := json.Unmarshal([]byte(req.FormValue("manifest")), &w.manifest); err != nil {
			w.t.Error(err)
		}
		code := w.secret("temporary-code")
		w.callback = w.manifest["redirect_url"].(string) + "?code=" + code + "&state=" + req.FormValue("state")
		http.Redirect(rw, req, w.callback, http.StatusFound)
	case path == "POST /api/app-manifests/temporary-code/conversions":
		w.apps++
		// The operator reloads the page before GitHub has answered.
		again, err := http.Get(w.callback)
		if err == nil {
			_ = again.Body.Close()
		}
		if err != nil || again.StatusCode != http.StatusBadRequest {
			w.t.Errorf("a reloaded page: %v, %v", again, err)
		}
		owner := "Ada" // the account of the browser
		if strings.HasPrefix(w.form, "/organizations/acme/") {
			owner = "Acme"
		}
		if w.conversion != "" {
			answer(201, json.RawMessage(w.conversion))
			return
		}
		w.secret(testKey())
		w.secret(strings.Split(testKey(), "\n")[1])
		answer(201, map[string]any{"id": 7, "client_id": "Iv1.client", "slug": "unyoke-acme", "html_url": w.github.URL + "/apps/unyoke-acme",
			"pem": testKey(), "owner": map[string]string{"login": owner}, "webhook_secret": w.secret("webhook-secret"), "client_secret": w.secret("client-secret")})
	case path == "GET /apps/unyoke-acme/installations/new":
		w.installed = true
	case strings.HasPrefix(path, "GET /api/users/"):
		kind, known := w.accounts[strings.TrimPrefix(path, "GET /api/users/")]
		if !known {
			answer(404, nil)
			return
		}
		answer(200, map[string]any{"type": kind})
	case path == "GET /api/app/installations":
		if !asApp {
			w.t.Error("the installation was asked for without the App's own token")
		}
		found := []map[string]any{}
		if w.installed {
			found = append(found, map[string]any{"id": 99, "repository_selection": cmp.Or(w.selection, "selected")})
		}
		if w.appStatus != 0 {
			found = nil
		}
		answer(cmp.Or(w.appStatus, 200), found)
	case path == "POST /api/app/installations/99/access_tokens":
		answer(201, map[string]any{"token": w.secret("installation-token"), "expires_at": time.Now().Add(time.Hour)})
	case path == "GET /api/installation/repositories" && bearer == "installation-token":
		first := min(len(w.repositories), 100*(int(req.FormValue("page")[0]-'0')-1))
		answer(200, map[string]any{"total_count": len(w.repositories), "repositories": w.repositories[first:min(len(w.repositories), first+100)]})
	case path == "DELETE /api/app/installations/99" && asApp:
		w.uninstalled = true
		answer(202, nil)
	default:
		w.t.Errorf("unexpected request %s", path)
		answer(500, nil)
	}
}

func (w *world) Inspect(_ context.Context, spec githubscaleset.ScaleSetSpec) (githubscaleset.ScaleSetPlan, error) {
	for id, name := range w.sets {
		if name == spec.Name {
			return githubscaleset.ScaleSetPlan{Action: githubscaleset.ScaleSetReuse, ID: id}, nil
		}
	}
	return githubscaleset.ScaleSetPlan{Action: githubscaleset.ScaleSetCreate}, w.setErr
}

func (w *world) Ensure(_ context.Context, spec githubscaleset.ScaleSetSpec) (scaleset.RunnerScaleSet, error) {
	id := 100 + len(w.sets)
	w.sets[id] = spec.Name
	return scaleset.RunnerScaleSet{ID: id}, nil
}

func (w *world) List(context.Context, string) (sets []githubscaleset.ScaleSetSummary, _ error) {
	for id, name := range w.sets {
		sets = append(sets, githubscaleset.ScaleSetSummary{ID: id, Name: name})
	}
	return sets, w.setErr
}

func (w *world) Statistics(_ context.Context, id int) (githubscaleset.ScaleSetStatistics, error) {
	return githubscaleset.ScaleSetStatistics{AssignedJobs: w.jobs[id]}, w.fail["statistics"]
}

func (w *world) Delete(_ context.Context, id int) error {
	if err := w.fail["delete scale set"]; err != nil {
		return err
	}
	delete(w.sets, id)
	return nil
}

func (w *world) config() config.Config {
	w.t.Helper()
	file, err := os.Open(w.setup.Layout.ConfigPath)
	if err != nil {
		w.t.Fatal(err)
	}
	defer file.Close()
	cfg, err := config.Decode(file)
	if err != nil {
		w.t.Fatal(err)
	}
	return cfg
}

// tree is every file below the home directory and what it holds.
func (w *world) tree() map[string]string {
	w.t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(w.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path)
		files[path] = string(body)
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
	return files
}

func (w *world) install() {
	w.t.Helper()
	if err := w.setup.Run(context.Background()); err != nil {
		w.t.Fatalf("setup: %v\n%s", err, w.out)
	}
}

func mustFail(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one that says %q", parts)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not say %q", err, part)
		}
	}
}

func TestSetupInstallsAnOrganizationAndUninstallRemovesIt(t *testing.T) {
	w := newWorld(t, "https://github.com/acme/", startWord)
	w.repositories = append(w.repositories, repository{FullName: "acme/site"}, repository{FullName: "acme/old", Archived: true})
	w.install()

	if w.form != "/organizations/acme/settings/apps/new" || w.manifest["public"] != false || w.manifest["hook_attributes"] != nil {
		t.Errorf("App registered at %s with %v", w.form, w.manifest)
	}
	cfg := w.config()
	scope := cfg.GitHub.Scopes[0]
	if scope.Kind != config.ScopeOrganization || scope.ConfigURL != "https://github.com/acme" || !slices.Equal(scope.Targets, []string{"acme/app", "acme/site"}) {
		t.Errorf("scope = %+v", scope)
	}
	if cfg.GitHub.App.PrivateKeyFile != w.setup.state(keyFile) || cfg.GitHub.Installations[0].InstallationID != 99 || cfg.MacOS.BaseVM != w.own(macImage) {
		t.Errorf("github = %+v", cfg.GitHub)
	}
	if info, err := os.Stat(w.setup.state(keyFile)); err != nil || info.Mode() != 0o600 {
		t.Errorf("key file: %v, %v", info, err)
	}
	if w.built != 1 || len(w.sets) != 3 || w.doctored != 1 {
		t.Errorf("built %d, sets %v, doctored %d", w.built, w.sets, w.doctored)
	}
	for _, name := range []string{autoupdate.CanonicalPlist, autoupdate.UpdaterPlist} {
		if !exists(filepath.Join(w.setup.Layout.UnitsDir, name)) {
			t.Errorf("%s is not installed", name)
		}
	}
	for _, text := range []string{"acme/site  (public)", "Default runner group", "runs-on: [self-hosted, macos-builder]", "/current/fleet\" uninstall"} {
		if !strings.Contains(w.out.String(), text) {
			t.Errorf("output does not say %q:\n%s", text, w.out)
		}
	}

	before, calls := w.tree(), len(w.calls)
	w.install()
	if after := w.tree(); fmt.Sprint(after) != fmt.Sprint(before) || len(w.calls) != calls || w.apps != 1 || !strings.Contains(w.out.String(), "already runs jobs for acme") {
		t.Errorf("a second setup did something: %v", w.calls[calls:])
	}

	w.guests = append(w.guests, executor.Instance{Name: w.guest("macos-builder"), Power: domain.InstancePowerStopped},
		executor.Instance{Name: w.guest("macos-builder") + "-backup", Power: domain.InstancePowerRunning})
	w.answers(removeWord)
	if err := w.setup.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left := w.tree(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if w.cleaned != 1 || len(w.sets) != 1 || w.sets[41] == "" || !w.uninstalled || len(w.guests) != 1 || !strings.HasSuffix(w.guests[0].Name, "-backup") {
		t.Errorf("sets %v, uninstalled %t, guests %v", w.sets, w.uninstalled, w.guests)
	}
	if last := w.calls[len(w.calls)-1]; !strings.HasSuffix(last, "/organizations/acme/settings/apps/unyoke-acme/advanced") {
		t.Errorf("the App's own page was not opened: %s", last)
	}
}

// guest is a name the daemon of this node gives.
func (w *world) guest(shape string) string { return "trf-" + w.own(shape) + "-0123456789abcdef" }

func (w *world) own(name string) string {
	w.t.Helper()
	r, err := w.setup.read()
	if err != nil {
		w.t.Fatal(err)
	}
	return r.own(name)
}

func TestSetupServesOneRepositoryOfAPersonalAccount(t *testing.T) {
	w := newWorld(t, "ada/app", startWord)
	w.repositories = []repository{{FullName: "ada/notes"}, {FullName: "Ada/App"}}
	mustFail(t, w.setup.Run(context.Background()), "more repositories than ada/app", "/apps/unyoke-acme/installations/new")
	if !strings.Contains(w.out.String(), `choose "Only select repositories" and only ada/app`) {
		t.Errorf("output %s", w.out)
	}
	w.repositories = w.repositories[1:]
	w.selection = "all" // one repository today
	w.answers(startWord)
	mustFail(t, w.setup.Run(context.Background()), "more repositories than ada/app")
	w.selection = ""
	w.guests = []executor.Instance{{Name: macImage, Power: domain.InstancePowerStopped}}
	w.install()
	if w.form != "/settings/apps/new" || w.built != 1 {
		t.Errorf("form %s, built %d", w.form, w.built)
	}
	if scope := w.config().GitHub.Scopes[0]; scope.Kind != config.ScopeRepository || !slices.Equal(scope.Targets, []string{"Ada/App"}) {
		t.Errorf("scope = %+v", scope)
	}
	w.answers(removeWord)
	if err := w.setup.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.guests) != 1 {
		t.Error("the image that was there before setup was deleted")
	}
	if last := w.calls[len(w.calls)-1]; !strings.HasSuffix(last, w.github.URL+"/settings/apps/unyoke-acme/advanced") {
		t.Errorf("the App's own page was not opened: %s", last)
	}
}

// GitHub cannot offer a repository that was mistyped, and gives no runner token for it.
func TestUninstallUndoesARepositoryNamedByMistake(t *testing.T) {
	w := newWorld(t, "ada/ap")
	w.repositories = []repository{{FullName: "ada/app"}}
	mustFail(t, w.setup.Run(context.Background()), "more repositories than ada/ap", "uninstall")
	w.setErr = errors.New("no runner token for ada/ap")
	w.answers(removeWord)
	if err := w.setup.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left := w.tree(); !w.uninstalled || len(left) != 0 {
		t.Errorf("App uninstalled: %v, left behind: %v", w.uninstalled, left)
	}
}

func TestNoSecretLeavesTheKeyFile(t *testing.T) {
	w := newWorld(t, "acme", startWord)
	w.install()
	seen := map[string]string{"the output": w.out.String(), "the commands": strings.Join(w.calls, "\n")}
	for path, body := range w.tree() {
		if path != w.setup.state(keyFile) {
			seen[path] = body
		}
	}
	// Six: the code, the key and its first line, two unused secrets, the
	// installation token. The rest are the App's own tokens.
	if len(w.secrets) < 7 {
		t.Fatalf("only %d secrets were handed out", len(w.secrets))
	}
	for where, text := range seen {
		for index, secret := range w.secrets {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds secret %d", where, index)
			}
		}
	}
}

func TestTheAppAsksForWhatSecurityDocuments(t *testing.T) {
	body, err := os.ReadFile("../../docs/SECURITY.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]map[string]string{"organization": {}, "repository": {}}
	for _, row := range regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\| (read|write) \\| (organization|repository|both) \\| .+ \\|$").FindAllStringSubmatch(string(body), -1) {
		for scope := range documented {
			if row[3] == scope || row[3] == "both" {
				documented[scope][row[1]] = row[2]
			}
		}
	}
	for scope, want := range documented {
		if got := permissions(scope == "organization"); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: the manifest asks for %v, docs/SECURITY.md explains %v", scope, got, want)
		}
	}
}

func TestEveryMacGetsAConfigurationThatFits(t *testing.T) {
	for _, tc := range []struct {
		name             string
		machine          Machine
		builder, compact shape
		freeDisk         int
	}{
		{"M1 mini", Machine{8, 16, 256, 0, 0}, shape{builderLabel, 6, 9, 1}, shape{compactLabel, 4, 7, 1}, 30},
		{"M4 mini", Machine{10, 16, 256, 0, 0}, shape{builderLabel, 8, 9, 1}, shape{compactLabel, 4, 7, 1}, 30},
		{"M3 Pro", Machine{11, 18, 512, 0, 0}, shape{builderLabel, 9, 10, 1}, shape{compactLabel, 4, 7, 1}, 40},
		{"M4 mini 24", Machine{10, 24, 512, 0, 0}, shape{builderLabel, 8, 14, 1}, shape{compactLabel, 4, 8, 2}, 40},
		{"M4 Pro mini", Machine{14, 48, 1000, 0, 0}, shape{builderLabel, 10, 20, 1}, shape{compactLabel, 4, 8, 2}, 40},
		{"M2 Ultra", Machine{24, 192, 8000, 0, 0}, shape{builderLabel, 10, 20, 2}, shape{compactLabel, 4, 8, 2}, 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := fitMac(tc.machine)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.shapes, []shape{tc.builder, tc.compact}) || s.freeDiskGB != tc.freeDisk {
				t.Errorf("size = %+v", s)
			}
			for _, r := range []record{{Scope: "acme", Node: "unyoke-acme-1", ClientID: "c"}, {Scope: "acme/app", Node: "unyoke-acme-1", ClientID: "c"}} {
				cfg, err := nodeConfig(mac, s, r, 1, []repository{{FullName: "acme/app"}}, "/key")
				if err != nil {
					t.Fatalf("not a valid authority configuration: %v", err)
				}
				if cfg.HostBudget.CPU >= tc.machine.CPU || cfg.HostBudget.MemoryMiB > (tc.machine.MemoryGB-7)*1024 {
					t.Errorf("macOS keeps too little of %+v: %+v", tc.machine, cfg.HostBudget)
				}
				// A Mac with two thirds of its memory free starts the larger shape.
				free := executor.HostSnapshot{Freshness: executor.Fresh, FreeDiskGB: 50, AvailableMemoryMB: int64(tc.machine.MemoryGB) * 1024 * 2 / 3}
				guards := executor.Guardrails{MinFreeDiskGB: int64(cfg.Guards.MinFreeDiskGiB), MinAvailableMemoryMB: int64(cfg.Guards.MinAvailableMemoryMiB)}
				if got := guards.Evaluate(free, executor.AdmissionRequest{MemoryMB: int64(cfg.MacOS.Builder.MemoryMiB)}); !got.Allowed || !cfg.Guards.PressureMemoryAccounting {
					t.Errorf("no VM starts on an idle %+v: %+v", tc.machine, got)
				}
			}
		})
	}
	for _, small := range []Machine{{8, 8, 256, 0, 0}, {4, 32, 256, 0, 0}} {
		if _, err := fitMac(small); err == nil {
			t.Errorf("%+v was accepted", small)
		}
	}
	if _, err := nodeConfig(linux, size{}, record{Node: "-"}, 0, nil, ""); err == nil {
		t.Error("an empty configuration was accepted")
	}
}

func TestSetupLeavesAnotherInstallationAlone(t *testing.T) {
	for _, path := range []func(Setup) string{
		func(s Setup) string { return s.Layout.ConfigPath },
		func(s Setup) string { return s.state("fleet.db") },
		func(s Setup) string { return filepath.Join(s.Layout.UnitsDir, autoupdate.CanonicalPlist) },
	} {
		w := newWorld(t, "acme", startWord)
		file := path(w.setup)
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

func TestAnInterruptedSetupContinues(t *testing.T) {
	w := newWorld(t, "acme", "no")
	mustFail(t, w.setup.Run(context.Background()), "setup is not finished", "/current/fleet\" uninstall")
	if exists(w.setup.Layout.ConfigPath) || len(w.sets) != 1 || w.built != 0 {
		t.Fatal("something was created before the operator agreed")
	}
	w.answers(startWord)
	w.buildErr = errors.New("the disk is full")
	mustFail(t, w.setup.Run(context.Background()), "the disk is full")
	// The next build frees what this one left before it measures the disk.
	w.setup.Missing = func(_ context.Context, buildsImage bool) []string {
		if buildsImage {
			return []string{"the disk was measured before the leftovers were gone"}
		}
		return nil
	}
	w.buildErr = nil
	w.answers(startWord)
	w.setErr = errors.New("GitHub is down")
	mustFail(t, w.setup.Run(context.Background()), "register runners", "GitHub is down")
	w.setErr = nil
	// The release that goes on pins another runner than the image has.
	r, err := w.setup.read()
	if err != nil {
		t.Fatal(err)
	}
	r.ImageRunner = "2.300.0"
	if err := w.setup.write(*r); err != nil {
		t.Fatal(err)
	}
	w.answers(startWord)
	w.fail["fleet status"] = errors.New("connection refused")
	mustFail(t, w.setup.Run(context.Background()), "is not installed yet", "fleet-authority.stderr.log")
	if got := w.config().MacOS.BaseImageRunnerVersion; got != r.ImageRunner {
		t.Errorf("the configuration says that the image has runner %s", got)
	}
	delete(w.fail, "fleet status")
	// That daemon may have taken a job since.
	image := w.guests
	w.guests = append(slices.Clone(image), executor.Instance{Name: w.guest("macos-builder"), Power: domain.InstancePowerRunning})
	before := len(w.calls)
	w.answers(startWord)
	mustFail(t, w.setup.Run(context.Background()), w.guest("macos-builder"), "run this again")
	if calls := strings.Join(w.calls[before:], "\n"); strings.Contains(calls, "launchctl") {
		t.Errorf("the service was touched: %s", calls)
	}
	w.guests = image
	// Its own daemon answers on the port now.
	w.anotherDaemon()
	w.answers(startWord)
	w.install()
	if w.apps != 1 || w.built != 1 || len(w.sets) != 3 {
		t.Errorf("%d Apps, %d images, sets %v", w.apps, w.built, w.sets)
	}
}

// Fedora's own images make /home a link.
func TestSetupRunsBehindALinkedHome(t *testing.T) {
	w := newWorld(t, "acme", startWord)
	link := filepath.Join(t.TempDir(), "behind")
	if err := os.Symlink(filepath.Dir(w.setup.ReleaseDir), link); err != nil {
		t.Fatal(err)
	}
	w.setup.ReleaseDir = filepath.Join(link, testVersion)
	if err := w.setup.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSetupRefusesAMacThatIsNotReady(t *testing.T) {
	w := newWorld(t)
	w.anotherDaemon()
	w.setup.Machine = func(context.Context) (Machine, error) { return Machine{CPU: 8, MemoryGB: 8}, nil }
	w.setup.ReleaseDir = "/tmp/build"
	w.setup.Missing = func(_ context.Context, buildsImage bool) []string {
		return []string{fmt.Sprint("room for the image: ", buildsImage)}
	}
	mustFail(t, w.setup.Run(context.Background()), "8 cores and 16 GB", "room for the image: true", "/tmp/build", "another fleet")
	w.setup.Machine = func(context.Context) (Machine, error) { return Machine{}, errors.New("no sysctl") }
	mustFail(t, w.setup.Run(context.Background()), "cannot be measured", "no sysctl")

	w = newWorld(t)
	w.setup.Guests = func(context.Context) ([]executor.Instance, error) { return nil, errors.New("broken Tart") }
	mustFail(t, w.setup.Run(context.Background()), "broken Tart")
	if len(w.calls) != 0 {
		t.Errorf("calls = %v", w.calls)
	}
}

func TestSetupRefusesAnAnswerItCannotServe(t *testing.T) {
	many := make([]repository, 101)
	for index := range many {
		many[index].FullName = fmt.Sprintf("acme/%d", index)
	}
	for _, tc := range []struct {
		answer       string
		repositories []repository
		want         string
	}{
		{answer: "acme/app/tree", want: "names no organization or repository"},
		{answer: "../acme", want: "names no organization or repository"},
		{answer: "acme/..", want: "names no organization or repository"},
		{answer: "nobody", want: "no account named nobody"},
		{answer: "ada", want: "ada/app"},
		{answer: "acme", want: "no repository that is not archived"},
		{answer: "ada/app", repositories: []repository{{FullName: "ada/app", Archived: true}}, want: "no repository"},
		{answer: "acme", repositories: many, want: "can see 101 repositories"},
	} {
		w := newWorld(t, tc.answer, startWord)
		w.repositories = tc.repositories
		mustFail(t, w.setup.Run(context.Background()), tc.want)
	}
	w := newWorld(t)
	w.setup.In = bufio.NewReader(strings.NewReader(""))
	mustFail(t, w.setup.Run(context.Background()), "no answer")
	w = newWorld(t, "acme")
	lock, err := w.setup.lock()
	if err != nil {
		t.Fatal(err)
	}
	mustFail(t, w.setup.Run(context.Background()), "another setup is running")
	_ = lock.Close()
	if err := os.WriteFile(w.setup.state(recordFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustFail(t, w.setup.Run(context.Background()), recordFile)
	mustFail(t, w.setup.Remove(context.Background()), recordFile)
}

func TestTheAppIsCreatedOnlyByGitHubsAnswer(t *testing.T) {
	for conversion, want := range map[string]string{
		`{"slug":"x"}`: "incompletely; if ", `[`: "/organizations/acme/settings/apps lists an App named unyoke-acme-",
		`{"slug":"x","client_id":"c","pem":"p","html_url":"https://github.com/apps/x","owner":{"login":"mallory"}}`: `belongs to "mallory", not to acme; delete it at https://github.com/apps/x`,
	} {
		w := newWorld(t, "acme")
		w.conversion = conversion
		mustFail(t, w.setup.Run(context.Background()), want)
	}

	w := newWorld(t, "acme")
	w.fail["open "] = errors.New("no browser")
	opened := make(chan string, 1)
	w.onCall = func(call string) { opened <- strings.TrimPrefix(call, "open ") }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.setup.Run(ctx) }()
	home := <-opened
	for _, path := range []string{"created", "created?code=x&state=wrong", "created?code=x"} {
		resp, err := http.Get(home + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, home, nil)
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || w.apps != 0 {
		t.Errorf("another host: %d, %d Apps", resp.StatusCode, w.apps)
	}
	cancel()
	mustFail(t, <-done, "was not created")
}

type writerFunc func([]byte) (int, error)

func (write writerFunc) Write(text []byte) (int, error) { return write(text) }

func TestSetupSaysWhenGitHubFails(t *testing.T) {
	w := newWorld(t, "acme", startWord)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	w.appStatus = 500
	mustFail(t, w.setup.Run(ctx), "GitHub answered 500")
	// The App exists. Its installation page was closed.
	w.browser.Wait()
	w.appStatus = 0
	w.installed = false
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	w.setup.Out = writerFunc(func(text []byte) (int, error) {
		if strings.Contains(string(text), "Waiting for the App") {
			stop()
		}
		return w.out.Write(text)
	})
	mustFail(t, w.setup.Run(waiting), "was not installed on acme")
	if !strings.Contains(w.out.String(), "/apps/unyoke-acme/installations/new") {
		t.Errorf("output = %s", w.out)
	}
	w.setup.API = "http://127.0.0.1:1"
	_, err := w.setup.call(ctx, http.MethodPost, "/app-manifests/temporary-code/conversions", "", nil)
	mustFail(t, err, "cannot be reached")
	if strings.Contains(err.Error(), "temporary-code") {
		t.Errorf("the error holds the code: %v", err)
	}
	w.setup.API = "://"
	_, err = w.setup.call(ctx, http.MethodGet, "", "", nil)
	mustFail(t, err, "could not be made")
}

func TestUninstallWaitsForWhatStillRuns(t *testing.T) {
	w := newWorld(t, "acme", startWord)
	w.install()
	before := fmt.Sprint(w.tree())
	image := w.guests
	for _, power := range []domain.InstancePower{domain.InstancePowerRunning, domain.InstancePowerUnknown} {
		w.guests = append(slices.Clone(image), executor.Instance{Name: w.guest("macos-maestro"), Power: power})
		w.answers(removeWord)
		mustFail(t, w.setup.Remove(context.Background()), w.guest("macos-maestro"))
	}
	w.guests = image
	for id := range w.sets {
		w.jobs = map[int]int{id: 1}
		if w.sets[id] != "somebody-elses" {
			w.answers(removeWord)
			mustFail(t, w.setup.Remove(context.Background()), "still has jobs for "+w.sets[id])
		}
	}
	w.jobs = map[int]int{41: 1} // somebody else's
	w.fail["statistics"] = errors.New("no counters")
	mustFail(t, w.setup.Remove(context.Background()), "no counters")
	delete(w.fail, "statistics")
	w.answers("yes")
	mustFail(t, w.setup.Remove(context.Background()), "nothing was changed")
	if fmt.Sprint(w.tree()) != before {
		t.Fatal("a refused uninstall changed something")
	}

	// The daemon holds its lock until it has ended.
	held, err := filelock.TryAcquire(w.setup.state("fleet.db.authority.lock"))
	if err != nil {
		t.Fatal(err)
	}
	w.answers(removeWord)
	mustFail(t, w.setup.Remove(context.Background()), "the service did not stop", "or setup to keep")
	if exists(w.setup.state(autoupdate.InstalledGenerationFile)) {
		t.Error("a node without its service counts as installed")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	w.setup.Poll = time.Hour
	_, err = w.setup.awaitStop(canceled)
	mustFail(t, err, "canceled")
	w.setup.Poll = time.Millisecond
	_ = held.Close()

	// A job that started after the first look.
	w.onCall = func(call string) {
		if strings.HasPrefix(call, "launchctl bootout") {
			w.guests = append(slices.Clone(image), executor.Instance{Name: w.guest("macos-builder"), Power: domain.InstancePowerRunning})
		}
	}
	w.answers(removeWord)
	mustFail(t, w.setup.Remove(context.Background()), w.guest("macos-builder"), "the service is stopped", "tart stop")
	w.onCall, w.guests = nil, image

	// The operator changed their mind.
	w.answers(startWord)
	w.install()
	if !exists(w.setup.state(autoupdate.InstalledGenerationFile)) {
		t.Error("the node was not installed again")
	}

	// A fleet that somebody configured while the question was open.
	ours, err := os.ReadFile(w.setup.Layout.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	w.setup.In = bufio.NewReader(answering(func() string {
		_ = os.WriteFile(w.setup.Layout.ConfigPath, []byte(`{"github":{"sessionOwner":"by-hand"}}`), 0o600)
		return removeWord + "\n"
	}))
	untouched := len(w.calls)
	mustFail(t, w.setup.Remove(context.Background()), "not the configuration that setup wrote")
	if calls := strings.Join(w.calls[untouched:], "\n"); strings.Contains(calls, "launchctl") {
		t.Errorf("the service was touched: %s", calls)
	}
	if err := os.WriteFile(w.setup.Layout.ConfigPath, ours, 0o600); err != nil {
		t.Fatal(err)
	}

	// A job that started while the question was open.
	w.setup.In = bufio.NewReader(answering(func() string {
		w.guests = append(slices.Clone(image), executor.Instance{Name: w.guest("macos-builder"), Power: domain.InstancePowerRunning})
		return removeWord + "\n"
	}))
	stopped := len(w.calls)
	mustFail(t, w.setup.Remove(context.Background()), w.guest("macos-builder"))
	if calls := strings.Join(w.calls[stopped:], "\n"); strings.Contains(calls, "launchctl") {
		t.Errorf("the service was touched: %s", calls)
	}
	w.guests = image

	// GitHub stops accepting the App while the question is open, and then while the
	// service stops.
	w.setup.In = bufio.NewReader(answering(func() string { w.appStatus = 401; return removeWord + "\n" }))
	stopped = len(w.calls)
	mustFail(t, w.setup.Remove(context.Background()), "installation has changed", "nothing was changed")
	if calls := strings.Join(w.calls[stopped:], "\n"); strings.Contains(calls, "launchctl") {
		t.Errorf("the service was touched: %s", calls)
	}
	w.appStatus = 0
	w.onCall = func(call string) {
		if strings.HasPrefix(call, "launchctl bootout") {
			w.appStatus = 401
		}
	}
	w.answers(removeWord)
	mustFail(t, w.setup.Remove(context.Background()), "the service is stopped", "installation has changed", "run uninstall again")
	w.onCall, w.appStatus = nil, 0

	w.fail["delete scale set"] = errors.New("GitHub is down")
	w.answers(removeWord)
	mustFail(t, w.setup.Remove(context.Background()), "run uninstall again", "GitHub is down")
	delete(w.fail, "delete scale set")
	w.setErr = errors.New("no list")
	w.answers(removeWord)
	mustFail(t, w.setup.Remove(context.Background()), "no list")
	w.setErr = nil
	w.fail["tart delete"] = errors.New("locked")
	w.answers(removeWord)
	mustFail(t, w.setup.Remove(context.Background()), w.own(macImage), "locked")
	delete(w.fail, "tart delete")

	// The operator deleted the App first.
	w.appStatus = 401
	w.answers(removeWord)
	if err := w.setup.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(w.tree()) != 0 || !strings.Contains(w.out.String(), "So nothing can be deleted at GitHub") {
		t.Errorf("left %v, output %s", w.tree(), w.out)
	}
}

func TestAMacIsMeasuredWithItsOwnTools(t *testing.T) {
	bin := t.TempDir()
	for name, body := range map[string]string{"tart": `[ "$1" = list ] && echo '[]' || echo 2.32.1`} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	w := newWorld(t)
	host, err := forMac(strings.NewReader(""), w.out, w, testVersion)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(host.Layout.Root), 0o700); err != nil {
		t.Fatal(err)
	}
	w.fail["sysctl"] = errors.New("no sysctl")
	_, err = host.Machine(context.Background())
	mustFail(t, err, "no sysctl")
	delete(w.fail, "sysctl")
	_, err = host.Machine(context.Background())
	mustFail(t, err, "read sysctl")
	host.Command = sysctl("10\n25769803776\n")
	machine, err := measureMac(context.Background(), host.Command, w.home)
	if err != nil || machine.CPU != 10 || machine.MemoryGB != 24 || machine.DiskGB <= 0 || machine.FreeGB > machine.DiskGB {
		t.Errorf("machine %+v, %v", machine, err)
	}
	_, err = measureMac(context.Background(), host.Command, "/no/such/directory")
	mustFail(t, err, "no such file")

	w.fail["launchctl print"] = errors.New("no such domain")
	for _, buildsImage := range []bool{true, false} {
		missing := strings.Join(host.Missing(context.Background(), buildsImage), "\n")
		for _, text := range []string{bin, "no desktop session"} {
			if !strings.Contains(missing, text) {
				t.Errorf("missing does not say %q: %s", text, missing)
			}
		}
	}
	if vms, err := host.Guests(context.Background()); err != nil || len(vms) != 0 {
		t.Errorf("VMs %v, %v", vms, err)
	}
	if err := host.BuildImage(context.Background(), "a b"); err == nil {
		t.Error("an unusable image name was built")
	}
	if _, err := host.Provision(githubscaleset.GitHubAppAdminConfig{}); err == nil {
		t.Error("a provisioner without a key was made")
	}
	if _, err := host.Retirer(githubscaleset.GitHubAppAdminConfig{}); err == nil {
		t.Error("a remover without a key was made")
	}
	t.Setenv("TART_HOME", "/elsewhere")
	_, err = forMac(strings.NewReader(""), w.out, w, testVersion)
	mustFail(t, err, "TART_HOME")
	t.Setenv("TART_HOME", "relative")
	_, err = forMac(strings.NewReader(""), w.out, w, testVersion)
	mustFail(t, err, "not an absolute path")
}

// answering is a terminal at which something happens before the answer.
type answering func() string

func (a answering) Read(p []byte) (int, error) { return copy(p, a()), nil }

type sysctl string

// missingService is launchctl's exit for a service it does not know.
type missingService struct{}

func (missingService) Error() string { return "not loaded" }
func (missingService) ExitCode() int { return 113 }

func (s sysctl) Run(context.Context, string, ...string) ([]byte, error) { return []byte(s), nil }

// interrupted is a Mac whose setup got as far as the last question.
func interrupted(t *testing.T) *world {
	t.Helper()
	w := newWorld(t, "acme", "not yet")
	mustFail(t, w.setup.Run(context.Background()), "setup is not finished")
	w.browser.Wait()
	w.answers(startWord)
	return w
}

func (w *world) chmod(path string, mode fs.FileMode) {
	w.t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		w.t.Fatal(err)
	}
}

func TestSetupStopsAtTheFirstFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*world)
		want    string
	}{
		{"new account", func(w *world) { w.refuse = "/users/" }, "GitHub answered 503"},
		{"new state directory", func(w *world) { w.chmod(w.setup.Layout.Root, 0o500) }, "permission denied"},
		{"new App", func(w *world) {
			w.onCall = func(string) { w.chmod(w.setup.Layout.StateDir, 0o500) }
		}, "delete it at"},
		{"new key", func(w *world) {
			w.onCall = func(string) { _ = os.MkdirAll(filepath.Join(w.setup.state(keyFile), "in the way"), 0o700) }
		}, "delete it at"},
		{"new root link", func(w *world) {
			elsewhere := w.t.TempDir()
			_ = errors.Join(os.RemoveAll(w.setup.Layout.Root), os.Symlink(elsewhere, w.setup.Layout.Root))
			w.t.Cleanup(func() {
				if exists(filepath.Join(elsewhere, "state")) {
					w.t.Error("something was created behind the link")
				}
			})
		}, "not a link"},
		{"new state link", func(w *world) {
			_ = errors.Join(os.RemoveAll(w.setup.Layout.StateDir), os.Symlink(w.t.TempDir(), w.setup.Layout.StateDir))
		}, "not a link"},
		{"another configuration", func(w *world) {
			_ = os.WriteFile(w.setup.Layout.ConfigPath, []byte(`{"github":{"sessionOwner":"by-hand"}}`), 0o600)
		}, "not the configuration that setup wrote"},
		{"unreadable configuration", func(w *world) { _ = os.WriteFile(w.setup.Layout.ConfigPath, []byte("{"), 0o600) }, "not the configuration that setup wrote"},
		{"another database", func(w *world) { _ = os.WriteFile(w.setup.state("fleet.db"), nil, 0o600) }, "a fleet that setup did not install"},
		{"VM of another fleet", func(w *world) {
			w.guests = []executor.Instance{{Name: "trf-macos-builder-0123456789abcdef", Power: domain.InstancePowerStopped}}
		}, "trf-macos-builder-0123456789abcdef belongs to another fleet"},
		{"disk", func(w *world) {
			w.guests = []executor.Instance{{Name: w.own(macImage), Power: domain.InstancePowerStopped}}
			w.setup.Machine = func(context.Context) (Machine, error) {
				return Machine{CPU: 10, MemoryGB: 24, DiskGB: 494, FreeGB: 30, StoreGB: 30}, nil
			}
		}, "40 GB of free disk space is required; this machine has 30 GB"},
		{"key mode", func(w *world) { w.chmod(w.setup.state(keyFile), 0o644) }, "0600"},
		{"key", func(w *world) { _ = os.WriteFile(w.setup.state(keyFile), []byte("x"), 0o600) }, "parse GitHub App private key"},
		{"token", func(w *world) { w.refuse = "/access_tokens" }, "503"},
		{"repositories", func(w *world) { w.refuse = "/installation/repositories" }, "503"},
		{"configuration", func(w *world) { w.repositories = []repository{{FullName: "acme"}} }, "the configuration for this machine"},
		{"record", func(w *world) { w.chmod(w.setup.Layout.StateDir, 0o500) }, "permission denied"},
		{"service domain", func(w *world) { w.setup.Layout.ServiceDomain = "nowhere" }, "nowhere"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, "acme")
			if !strings.HasPrefix(tc.name, "new ") {
				w = interrupted(t)
			}
			tc.prepare(w)
			mustFail(t, w.setup.Run(context.Background()), tc.want)
			_ = os.Chmod(w.setup.Layout.Root, 0o700)
			_ = os.Chmod(w.setup.Layout.StateDir, 0o700)
			if strings.HasPrefix(tc.name, "new ") && exists(w.setup.state(recordFile)) {
				t.Error("a setup without its key was recorded")
			}
			if exists(filepath.Join(w.setup.Layout.UnitsDir, autoupdate.CanonicalPlist)) {
				t.Error("the service was installed")
			}
		})
	}
}

func TestCtrlCEndsAQuestion(t *testing.T) {
	w := newWorld(t)
	terminal, typing := io.Pipe()
	defer func() { _ = typing.Close() }()
	w.setup.In = bufio.NewReader(terminal)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mustFail(t, w.setup.Run(ctx), context.Canceled.Error())
	if w.apps != 0 {
		t.Error("an App was created")
	}
}

// install.sh has run, and the operator left at the first question.
func TestUninstallRemovesAReleaseThatSetNothingUp(t *testing.T) {
	w := newWorld(t, "")
	mustFail(t, w.setup.Run(context.Background()), "names no organization")
	w.answers("no")
	mustFail(t, w.setup.Remove(context.Background()), "nothing was changed")
	// Somebody has begun to configure a node by hand.
	byHand := w.setup.state(keyFile)
	if err := os.WriteFile(byHand, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustFail(t, w.setup.Run(context.Background()), byHand, "move it away")
	w.answers(removeWord)
	if err := w.setup.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left := w.tree(); len(left) != 1 || left[byHand] != "theirs" {
		t.Errorf("left behind: %v", left)
	}
	if err := os.Remove(byHand); err != nil {
		t.Fatal(err)
	}
	w.setup.In = bufio.NewReader(answering(func() string {
		_ = os.WriteFile(w.setup.Layout.ConfigPath, nil, 0o600)
		return removeWord + "\n"
	}))
	_ = os.MkdirAll(w.setup.ReleaseDir, 0o700)
	mustFail(t, w.setup.Remove(context.Background()), "did not install")
	if !exists(w.setup.ReleaseDir) || !strings.Contains(w.out.String(), "\n  "+testVersion+"\n") {
		t.Error("the release of a fleet configured meanwhile was deleted, or was not named")
	}
	_ = os.Remove(w.setup.Layout.ConfigPath)
	w.chmod(filepath.Dir(w.setup.ReleaseDir), 0o000)
	mustFail(t, w.setup.Remove(context.Background()), "permission denied")
	w.chmod(filepath.Dir(w.setup.ReleaseDir), 0o500)
	w.answers(removeWord)
	mustFail(t, w.setup.Remove(context.Background()), "permission denied")
	w.chmod(filepath.Dir(w.setup.ReleaseDir), 0o700)
	link := filepath.Join(w.setup.Layout.Root, autoupdate.CurrentGenerationLink)
	_ = errors.Join(os.Remove(link), os.Symlink(w.t.TempDir(), link))
	w.answers(removeWord)
	if err := w.setup.Remove(context.Background()); err != nil || !exists(link) || exists(w.setup.ReleaseDir) {
		t.Errorf("a link to somewhere else was deleted: %v", err)
	}
	_ = errors.Join(os.Remove(link), os.Symlink(w.setup.ReleaseDir, link))
	w.answers(removeWord)
	if err := w.setup.Remove(context.Background()); err != nil || exists(w.setup.Layout.Root) {
		t.Errorf("the empty directory is left: %v", err)
	}
	mustFail(t, w.setup.Remove(context.Background()), "did not install")
}

func TestUninstallStopsAtTheFirstFailure(t *testing.T) {
	installed := newWorld(t, "acme", startWord)
	installed.install()
	for _, tc := range []struct {
		name    string
		prepare func(*world) func()
		want    string
	}{
		{"lock", func(w *world) func() {
			lock, err := w.setup.lock()
			if err != nil {
				t.Fatal(err)
			}
			return func() { _ = lock.Close() }
		}, "another setup is running"},
		{"VMs", func(w *world) func() {
			list := w.setup.Guests
			w.setup.Guests = func(context.Context) ([]executor.Instance, error) { return nil, errors.New("broken Tart") }
			return func() { w.setup.Guests = list }
		}, "broken Tart"},
		{"service domain", func(w *world) func() {
			domain := w.setup.Layout.ServiceDomain
			w.setup.Layout.ServiceDomain = "nowhere"
			return func() { w.setup.Layout.ServiceDomain = domain }
		}, "nowhere"},
		{"key", func(w *world) func() {
			w.chmod(w.setup.state(keyFile), 0o644)
			return func() { w.chmod(w.setup.state(keyFile), 0o600) }
		}, "0600"},
		{"installation", func(w *world) func() { w.appStatus = 500; return func() { w.appStatus = 0 } }, "GitHub answered 500"},
		{"empty installation", func(w *world) func() { w.appStatus = 200; return func() { w.appStatus = 0 } }, "names no installation"},
		{"client", func(w *world) func() {
			open := w.setup.Retirer
			w.setup.Retirer = func(githubscaleset.GitHubAppAdminConfig) (provision.Retirer, error) {
				return nil, errors.New("no client")
			}
			return func() { w.setup.Retirer = open }
		}, "no client"},
		{"image build", func(w *world) func() { w.cleanErr = errors.New("still building"); return func() { w.cleanErr = nil } }, "still building"},
		{"directory", func(w *world) func() {
			locked := filepath.Join(w.setup.Layout.Root, "locked")
			if err := os.MkdirAll(filepath.Join(locked, "child"), 0o700); err != nil {
				t.Fatal(err)
			}
			w.chmod(locked, 0o500)
			return func() { w.chmod(filepath.Join(w.setup.Layout.Root+".removed", "locked"), 0o700) }
		}, ".removed"},
	} {
		restore := tc.prepare(installed)
		installed.answers(removeWord)
		mustFail(t, installed.setup.Remove(context.Background()), tc.want)
		restore()
	}
}
