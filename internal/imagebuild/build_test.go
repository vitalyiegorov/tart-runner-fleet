package imagebuild

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/filelock"
)

const testImageName = "macos-test-base"

// TestMain lets this binary play the two other processes of these tests: the `tart`
// command, and a whole build that a step can kill.
func TestMain(m *testing.M) {
	switch os.Getenv("IMAGEBUILD_ROLE") {
	case "tart":
		os.Exit(fakeTart(os.Getenv("FAKE_ROOT"), os.Args[1:]))
	case "build":
		if err := newWorld(os.Getenv("FAKE_ROOT")).builder().Build(context.Background(), testRequest()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// One script for every test, written before any test starts a process: a process
	// that is just starting would otherwise keep the file open and block its execution.
	directory, err := os.MkdirTemp("", "imagebuild")
	if err != nil {
		panic(err)
	}
	fakeTartScript = filepath.Join(directory, "tart")
	script := "#!/bin/sh\nIMAGEBUILD_ROLE=tart FAKE_ROOT=\"${0%/*}\" exec '" + os.Args[0] + "' \"$@\"\n"
	if err := os.WriteFile(fakeTartScript, []byte(script), 0o700); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(directory)
	os.Exit(code)
}

// fakeTartScript runs this binary as `tart` for the world its link lies in.
var fakeTartScript string

func sum(body string) string {
	digest := sha256.Sum256([]byte(body))
	return hex.EncodeToString(digest[:])
}

const testDisk = "first piece, second piece"

func testManifest() string {
	layer := func(piece string) map[string]any {
		return map[string]any{"mediaType": diskLayerType, "annotations": map[string]string{
			layerSizeAnnotation: strconv.Itoa(len(piece)), layerDigestAnnotation: "sha256:" + sum(piece)}}
	}
	file := func(kind string) map[string]any {
		return map[string]any{"mediaType": "application/vnd.cirruslabs.tart." + kind + ".v1", "digest": "sha256:" + sum(kind)}
	}
	body, _ := json.Marshal(map[string]any{"layers": []any{
		file("config"), layer(testDisk[:11]), layer(testDisk[11:]), file("nvram")}})
	return string(body)
}

var testImage = image{Repository: "example.test/macos", Digest: "sha256:" + sum(testManifest()),
	XcodeApp: "/Applications/Xcode.app", Simulator: "iPhone"}

func testRequest() Request {
	return Request{Name: testImageName, RunnerVersion: "2.0.0", RunnerSHA256: sum("runner")}
}

// world is one Mac: its Tart home and its release directory.
type world struct{ root string }

// home is the build's own Tart home.
const home = "tart/" + buildHome

// building is a VM that an earlier build left.
const building = "building-1"

func newWorld(root string) world { return world{root: root} }

func (w world) path(parts ...string) string {
	return filepath.Join(append([]string{w.root}, parts...)...)
}

// arrange writes a release and a `tart` that fails or kills its caller at call failAt.
func arrange(t *testing.T, mode string, failAt int) world {
	t.Helper()
	w := newWorld(t.TempDir())
	for _, directory := range []string{"release", "tart/vms"} {
		if err := os.MkdirAll(w.path(directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w.write(t, "release/"+helperAsset, "helper")
	w.write(t, "release/SHA256SUMS", sum("helper")+"  "+helperAsset+"\n")
	if err := os.Symlink(fakeTartScript, w.path("bin")); err != nil {
		t.Fatal(err)
	}
	w.failAt(t, mode, failAt)
	return w
}

func (w world) failAt(t *testing.T, mode string, call int) {
	t.Helper()
	w.write(t, "calls", "")
	w.write(t, "fault", fmt.Sprintf("%s %d", mode, call))
}

func (w world) write(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(w.path(name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w world) read(name string) string {
	body, _ := os.ReadFile(w.path(name))
	return string(body)
}

func (w world) names(directory string) []string {
	entries, err := os.ReadDir(w.path(directory))
	names := []string{}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		names = append(names, err.Error()) // unknown is not empty
	}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

type transport map[string]string

// brokenOff is the body of a download whose connection is lost.
const brokenOff = "broken off"

func (t transport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, ok := t[filepath.Base(request.URL.Path)]
	status := http.StatusOK
	if !ok {
		status = http.StatusNotFound
	}
	content := io.Reader(strings.NewReader(body))
	if body == brokenOff {
		content = io.MultiReader(content, iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(content), Request: request}, nil
}

func readyHost() Host {
	return Host{Platform: "darwin/arm64",
		MacOSVersion: func() (string, error) { return "26.5", nil },
		TartVersion:  func(context.Context) (string, error) { return "2.32.1", nil },
		FreeBytes:    func() (uint64, error) { return 500 * gigabyte, nil }}
}

func (w world) builder() Builder {
	return Builder{Host: readyHost(), Tart: w.path("bin"), TartHome: w.path("tart"),
		ReleaseDir: w.path("release"), Out: io.Discard, image: testImage,
		Client:      &http.Client{Transport: transport{"actions-runner-osx-arm64-2.0.0.tar.gz": "runner"}},
		bootTimeout: 20 * time.Second, haltTimeout: 2 * time.Second, poll: 5 * time.Millisecond}
}

// assertBuilt proves the image was installed into, shut down cleanly and checked,
// and that nothing else is left.
func (w world) assertBuilt(t *testing.T) {
	t.Helper()
	if got := w.names("tart/vms"); !slices.Equal(got, []string{testImageName}) {
		t.Fatalf("VMs after the build: %q", got)
	}
	if got := w.read("tart/vms/" + testImageName + "/disk"); got != "image+provisioned+halted" {
		t.Fatalf("image content: %q", got)
	}
	if !exists(w.path("checked")) {
		t.Fatal("the image has its name without a passed check")
	}
	if got := w.names(home); !slices.Equal(got, []string{"build.lock", "build.log"}) {
		t.Fatalf("the build kept %q", got)
	}
}

// killedBuild runs a build in a process of its own and kills it when the fake `tart`
// says that the step was reached. Only this function sends a signal, and only to the
// child it started and has not yet waited for. A fake that signalled its parent could
// outlive it and hit whatever adopted the orphan, such as the user's service manager.
func (w world) killedBuild(t *testing.T) error {
	t.Helper()
	build := exec.Command(os.Args[0])
	build.Env = append(os.Environ(), "IMAGEBUILD_ROLE=build", "FAKE_ROOT="+w.root)
	if err := build.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); !exists(w.path("reached")); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = build.Process.Kill()
			_ = build.Wait()
			t.Fatal("the build never reached the step")
		}
	}
	if err := build.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	err := build.Wait()
	w.write(t, "killed", "")
	return err
}

// awaitKill tells the test that the step was reached and waits until it has killed
// the build.
func (w world) awaitKill() {
	_ = os.WriteFile(w.path("reached"), nil, 0o600)
	for deadline := time.Now().Add(20 * time.Second); !exists(w.path("killed")) && time.Now().Before(deadline); {
		time.Sleep(2 * time.Millisecond)
	}
}

func (w world) calls() []string { return strings.Split(strings.TrimSpace(w.read("calls")), "\n") }

func TestBuildMakesACheckedImageAndRemovesWhatItNeeded(t *testing.T) {
	t.Parallel()
	w := arrange(t, "fail", 0)
	var out bytes.Buffer
	builder := w.builder()
	builder.Out = &out
	if err := builder.Build(context.Background(), testRequest()); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	w.assertBuilt(t)
	for _, call := range w.calls() {
		if !strings.HasSuffix(call, " prune=off home="+buildHome) {
			t.Errorf("Tart may touch the operator's images during %q", call)
		}
	}
	log := w.read(home + "/build.log")
	if !strings.Contains(out.String(), "check output") || !strings.Contains(log, "check output") {
		t.Error("the check's output reached neither the operator nor the log")
	}
}

// The image is finished by then, so space that cannot be freed is worth a word but
// no failure.
func TestSpaceThatCannotBeFreedDoesNotFailTheBuild(t *testing.T) {
	t.Parallel()
	w := arrange(t, "fail", 0)
	builder := w.builder()
	var out bytes.Buffer
	builder.Out = writerFunc(func(text []byte) (int, error) {
		if strings.Contains(string(text), "Built ") {
			_ = os.Chmod(w.path(home, "inputs"), 0o500)
		}
		return out.Write(text)
	})
	t.Cleanup(func() { _ = os.Chmod(w.path(home, "inputs"), 0o700) })
	if err := builder.Build(context.Background(), testRequest()); err != nil {
		t.Fatal(err)
	}
	if !exists(w.path("tart/vms", testImageName)) {
		t.Fatal("no image")
	}
	if os.Geteuid() != 0 && !strings.Contains(out.String(), "could not free the space") {
		t.Fatalf("no word about it: %s", out.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(text []byte) (int, error) { return f(text) }

// TestBuildSurvivesEveryInterruption breaks the build at each Tart call in turn,
// once with an error and once by killing the whole build, and then runs it again.
func TestBuildSurvivesEveryInterruption(t *testing.T) {
	t.Parallel()
	reference := arrange(t, "fail", 0)
	if err := reference.builder().Build(context.Background(), testRequest()); err != nil {
		t.Fatal(err)
	}
	steps := reference.calls()
	if len(steps) < 9 {
		t.Fatalf("only %d Tart calls: %q", len(steps), steps)
	}
	for index, step := range steps {
		for _, mode := range []string{"fail", "kill", "kill-after"} {
			t.Run(fmt.Sprintf("%s at %d %s", mode, index+1, strings.Fields(step)[0]), func(t *testing.T) {
				t.Parallel()
				w := arrange(t, mode, index+1)
				var err error
				if mode == "fail" {
					err = w.builder().Build(context.Background(), testRequest())
				} else {
					err = w.killedBuild(t)
				}
				if exists(w.path("tart/vms", testImageName)) {
					if got := w.read("tart/vms/" + testImageName + "/disk"); got != "image+provisioned+halted" {
						t.Fatalf("a half-built image has the final name: %q", got)
					}
					if !exists(w.path("checked")) {
						t.Fatal("an unchecked image has the final name")
					}
				} else if err == nil {
					t.Fatal("the build reported success without an image")
				}
				if mode == "fail" && (err == nil || exists(w.path("tart/vms", testImageName)) || len(w.names(home+"/vms")) != 0) {
					t.Fatalf("a failed step gave error %v and left VMs %q", err, w.names(home+"/vms"))
				}
				w.failAt(t, "fail", 0)
				if err != nil {
					again := w.builder().Build(context.Background(), testRequest())
					// A process that a parallel test is just starting holds a copy of this
					// test's lock until it executes. Real builds do not share a process.
					for tries := 0; errors.Is(again, filelock.ErrHeld) && tries < 200; tries++ {
						time.Sleep(10 * time.Millisecond)
						again = w.builder().Build(context.Background(), testRequest())
					}
					if again != nil {
						t.Fatalf("the second run failed: %v", again)
					}
				}
				w.assertBuilt(t)
			})
		}
	}
}

func TestBuildStopsOnAnUnpinnedInput(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Builder, *Request){
		"runner": func(_ *Builder, r *Request) { r.RunnerSHA256 = sum("another runner") },
		"image": func(b *Builder, _ *Request) {
			pullImage(world{root: filepath.Dir(b.TartHome)})
			_ = os.WriteFile(filepath.Join(b.image.cachePath(b.home()), "manifest.json"), []byte("another manifest"), 0o600)
		},
		"image without its manifest": func(b *Builder, _ *Request) {
			pullImage(world{root: filepath.Dir(b.TartHome)})
			_ = os.Remove(filepath.Join(b.image.cachePath(b.home()), "manifest.json"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := arrange(t, "fail", 0)
			builder, request := w.builder(), testRequest()
			change(&builder, &request)
			err := builder.Build(context.Background(), request)
			if !errors.Is(err, errChecksum) && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("got %v", err)
			}
			if got := w.names(home + "/vms"); len(got) != 0 {
				t.Fatalf("the build went on to make %q", got)
			}
			if strings.HasPrefix(name, "image") && exists(testImage.cachePath(w.path(home))) {
				t.Fatal("the damaged download was kept, so no later run can succeed")
			}
		})
	}
	t.Run("helper", func(t *testing.T) {
		t.Parallel()
		w := arrange(t, "fail", 0)
		w.write(t, "release/"+helperAsset, "another helper")
		if err := w.builder().Build(context.Background(), testRequest()); err == nil || !strings.Contains(err.Error(), helperAsset) {
			t.Fatalf("got %v", err)
		}
		if got := w.read("calls"); got != "" {
			t.Fatalf("Tart was called: %q", got)
		}
	})
}

func TestVerifyImageReadsTheWholeDisk(t *testing.T) {
	t.Parallel()
	for name, change := range map[string][2]string{
		"changed first piece": {"disk.img", "First piece, second piece"}, "changed last piece": {"disk.img", "first piece, second piecE"},
		"short": {"disk.img", testDisk[:12]}, "long": {"disk.img", testDisk + "!"}, "missing": {"disk.img", ""},
		"changed configuration": {"config.json", "Config"}, "no NVRAM": {"nvram.bin", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := arrange(t, "fail", 0)
			pullImage(w)
			directory := testImage.cachePath(w.path(home))
			path := filepath.Join(directory, change[0])
			_ = os.Remove(path)
			if change[1] != "" {
				_ = os.WriteFile(path, []byte(change[1]), 0o600)
			}
			if err := verifyImage(context.Background(), directory, testImage.Digest); err == nil {
				t.Fatal("a wrong image passed")
			}
		})
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	w := arrange(t, "fail", 0)
	pullImage(w)
	if err := verifyImage(cancelled, testImage.cachePath(w.path(home)), testImage.Digest); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled verification passed: %v", err)
	}
	for _, body := range []string{"not json", `{"layers":[]}`, `{"layers":[{"mediaType":"` + diskLayerType + `"}]}`} {
		directory := t.TempDir()
		_ = os.WriteFile(filepath.Join(directory, "manifest.json"), []byte(body), 0o600)
		_ = os.WriteFile(filepath.Join(directory, "disk.img"), nil, 0o600)
		if err := verifyImage(context.Background(), directory, "sha256:"+sum(body)); err == nil {
			t.Fatalf("manifest %q passed", body)
		}
	}
	if err := verifyImage(context.Background(), t.TempDir(), testImage.Digest); err == nil {
		t.Fatal("a missing manifest passed")
	}
}

// Someone may use the build's directory as a Tart home of its own.
func TestAVMThatNoBuildMadeStopsTheBuild(t *testing.T) {
	t.Parallel()
	w := arrange(t, "fail", 0)
	_ = os.MkdirAll(w.path(home, "vms", testImageName), 0o700)
	w.write(t, home+"/vms/"+testImageName+"/config.json", "{}")
	if err := w.builder().Build(context.Background(), testRequest()); err == nil || !strings.Contains(err.Error(), "not made by a build") {
		t.Fatalf("got %v", err)
	}
	if !exists(w.path(home, "vms", testImageName, "config.json")) || w.read("calls") != "" {
		t.Fatalf("the VM was touched: %q", w.read("calls"))
	}
}

// TestBuildLeavesVMsItDidNotMakeAlone has the operator's own VMs present before the
// build, and one that takes the image's name while the build runs.
func TestBuildLeavesVMsItDidNotMakeAlone(t *testing.T) {
	t.Parallel()
	own := func(t *testing.T, w world, name string) {
		_ = os.Mkdir(w.path("tart/vms", name), 0o700)
		w.write(t, "tart/vms/"+name+"/disk", "someone else's")
	}
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late %t", late), func(t *testing.T) {
			t.Parallel()
			w := arrange(t, "fail", 0)
			for _, name := range []string{building, "checking-1"} {
				own(t, w, name)
			}
			builder := w.builder()
			if late {
				builder.Host.FreeBytes = func() (uint64, error) { own(t, w, testImageName); return 500 * gigabyte, nil }
			} else {
				own(t, w, testImageName)
			}
			if err := builder.Build(context.Background(), testRequest()); err == nil || !strings.Contains(err.Error(), testImageName) {
				t.Fatalf("got %v", err)
			}
			for _, name := range []string{testImageName, building, "checking-1"} {
				if got := w.read("tart/vms/" + name + "/disk"); got != "someone else's" {
					t.Fatalf("%s was changed: %q", name, got)
				}
			}
		})
	}
}

// TestSpaceIsMeasuredAfterTheLeftoversAreGone: an interrupted build may have filled
// the disk with what the next one deletes.
func TestSpaceIsMeasuredAfterTheLeftoversAreGone(t *testing.T) {
	t.Parallel()
	w := arrange(t, "fail", 0)
	_ = os.MkdirAll(w.path(home, "vms", building), 0o700)
	w.write(t, home+"/vms/.DS_Store", "")
	builder := w.builder()
	builder.Host.FreeBytes = func() (uint64, error) {
		if exists(w.path(home, "vms", building)) {
			return 0, nil
		}
		return 500 * gigabyte, nil
	}
	if err := builder.Build(context.Background(), testRequest()); err != nil {
		t.Fatal(err)
	}
	w.assertBuilt(t)
}

func TestOnlyOneBuildRunsAtATime(t *testing.T) {
	t.Parallel()
	w := arrange(t, "fail", 0)
	if err := os.Mkdir(w.path(home), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.TryAcquire(w.path(home, "build.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := w.builder().Build(context.Background(), testRequest()); !errors.Is(err, filelock.ErrHeld) {
		t.Fatalf("got %v", err)
	}
}

// Not parallel: a process that another test starts holds a copy of the lock until it runs.
func TestCleanRemovesWhatBuildsLeft(t *testing.T) {
	w := arrange(t, "fail", 0)
	builder := w.builder()
	clean := func(want string) {
		t.Helper()
		if err := builder.Clean(context.Background()); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want %q", err, want)
		}
	}
	clean("") // nothing was built
	for _, name := range []string{building, "mine"} {
		_ = os.MkdirAll(w.path(home, "vms", name), 0o700)
	}
	lock, err := filelock.TryAcquire(w.path(home, "build.lock"))
	if err != nil {
		t.Fatal(err)
	}
	clean("an image build is running")
	_ = lock.Close()
	clean("not made by a build")
	_ = os.Remove(w.path(home, "vms", "mine"))
	// A link would lead the cleaning to another Tart home.
	theirs := t.TempDir()
	_ = os.Mkdir(filepath.Join(theirs, building), 0o700)
	if err := errors.Join(os.RemoveAll(w.path(home, "vms")), os.Symlink(theirs, w.path(home, "vms"))); err != nil {
		t.Fatal(err)
	}
	clean("not a link")
	if !exists(filepath.Join(theirs, building)) {
		t.Fatal("a VM behind a link was deleted")
	}
	_ = os.Remove(w.path(home, "vms"))
	// The second time, an interrupted cleaning left what it had renamed.
	for range 2 {
		clean("")
		if exists(w.path(home)) || exists(w.path(home+".removed")) {
			t.Fatal("the build's files were left behind")
		}
		_ = os.MkdirAll(w.path(home+".removed", "cache"), 0o700)
	}
}

func TestACancelledBuildCleansUp(t *testing.T) {
	t.Parallel()
	w := arrange(t, "hang", 5)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for len(w.calls()) < 5 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	if err := w.builder().Build(ctx, testRequest()); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if got := w.names(home + "/vms"); len(got) != 0 {
		t.Fatalf("left behind: %q", got)
	}
}

func TestAGuestThatNeverAnswersFailsTheBuild(t *testing.T) {
	t.Parallel()
	w := arrange(t, "mute", 0)
	builder := w.builder()
	builder.bootTimeout = 100 * time.Millisecond
	if err := builder.Build(context.Background(), testRequest()); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("got %v", err)
	}
	if got := w.names(home + "/vms"); len(got) != 0 {
		t.Fatalf("left behind: %q", got)
	}
}

func TestAVMThatCannotStartIsAnError(t *testing.T) {
	t.Parallel()
	w := arrange(t, "fail", 0)
	builder := w.builder()
	builder.Tart = w.path("absent")
	if _, err := builder.boot(context.Background(), building, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("got %v", err)
	}
}

func TestDownloadsAreReusedOnlyWhenVerified(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	tool := download{URL: "https://example.test/tool.tar.gz", SHA256: sum("tool")}
	good, gone := &http.Client{Transport: transport{"tool.tar.gz": "tool"}}, &http.Client{Transport: transport{}}
	if err := fetch(context.Background(), gone, tool, directory); err == nil {
		t.Fatal("a 404 passed")
	}
	path := filepath.Join(directory, "tool.tar.gz")
	if err := os.WriteFile(path, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fetch(context.Background(), good, tool, directory); err != nil {
		t.Fatal(err)
	}
	if err := fetch(context.Background(), gone, tool, directory); err != nil {
		t.Fatalf("the verified copy was not reused: %v", err)
	}
	if err := fetch(context.Background(), good, tool, filepath.Join(directory, "absent")); err == nil {
		t.Fatal("a missing directory passed")
	}
	if err := fetch(context.Background(), good, download{URL: ":"}, directory); err == nil {
		t.Fatal("an unusable URL passed")
	}
	broken := &http.Client{Transport: transport{"tool.tar.gz": brokenOff}}
	if err := fetch(context.Background(), broken, tool, t.TempDir()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a download that broke off gave %v", err)
	}
	if _, err := fileSHA256(directory); err == nil {
		t.Fatal("a directory has a checksum")
	}
	if err := copyFile(filepath.Join(directory, "absent"), filepath.Join(directory, "copy")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("copying nothing gave %v", err)
	}
	refused := &http.Client{Transport: refusing{}}
	if err := fetch(context.Background(), refused, tool, t.TempDir()); err == nil {
		t.Fatal("a refused connection passed")
	}
}

type refusing struct{}

func (refusing) RoundTrip(*http.Request) (*http.Response, error) { return nil, errors.New("refused") }

func TestTheHostIsCheckedBeforeAnythingIsDownloaded(t *testing.T) {
	t.Parallel()
	broken := errors.New("unreadable")
	for name, tc := range map[string]struct {
		change func(*Host)
		want   []string
	}{
		"linux":        {func(h *Host) { h.Platform = "linux/amd64" }, []string{"Apple silicon", "linux/amd64"}},
		"old macOS":    {func(h *Host) { h.MacOSVersion = answer("14.7") }, []string{"macOS 15 to 26", "14.7"}},
		"new macOS":    {func(h *Host) { h.MacOSVersion = answer("27.0.1") }, []string{"macOS 15 to 26", "27.0.1"}},
		"odd macOS":    {func(h *Host) { h.MacOSVersion = answer("tahoe") }, []string{"macOS 15 to 26", "tahoe"}},
		"hidden macOS": {func(h *Host) { h.MacOSVersion = func() (string, error) { return "", broken } }, []string{"macOS version", "unreadable"}},
		"no Tart":      {func(h *Host) { h.TartVersion = func(context.Context) (string, error) { return "", broken } }, []string{"Tart", "https://tart.run"}},
		"old Tart":     {func(h *Host) { h.TartVersion = tartAnswer("2.31.9") }, []string{"2.32.1 or later", "2.31.9"}},
		"odd Tart":     {func(h *Host) { h.TartVersion = tartAnswer("2.x.1") }, []string{"2.32.1 or later", "2.x.1"}},
		"short Tart":   {func(h *Host) { h.TartVersion = tartAnswer("2") }, []string{"2.32.1 or later"}},
		"small disk":   {func(h *Host) { h.FreeBytes = func() (uint64, error) { return 129 * gigabyte, nil } }, []string{"130 GB", "129 GB"}},
		"hidden disk":  {func(h *Host) { h.FreeBytes = func() (uint64, error) { return 0, broken } }, []string{"disk space", "unreadable"}},
		"everything": {func(h *Host) {
			h.MacOSVersion, h.TartVersion = answer("14.0"), tartAnswer("1.0.0")
			h.FreeBytes = func() (uint64, error) { return gigabyte, nil }
		}, []string{"macOS 15", "Tart 2.32.1", "130 GB"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := arrange(t, "fail", 0)
			builder := w.builder()
			tc.change(&builder.Host)
			err := builder.Build(context.Background(), testRequest())
			if err == nil {
				t.Fatal("the build started")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q does not say %q", err, want)
				}
			}
			if w.read("calls") != "" || len(w.names(home+"/inputs")) != 0 {
				t.Error("the build went ahead")
			}
		})
	}
	newer := readyHost()
	newer.TartVersion = tartAnswer("2.40.0")
	newer.FreeBytes = func() (uint64, error) { return neededBytes, nil }
	if missing := newer.Missing(context.Background()); len(missing) != 0 {
		t.Errorf("a ready host was refused: %q", missing)
	}
}

func answer(version string) func() (string, error) {
	return func() (string, error) { return version, nil }
}

func tartAnswer(version string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return version, nil }
}

func TestRequestNamesAUsableImageAndRunner(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Request){
		"the fleet's own prefix": func(r *Request) { r.Name = "trf-macos-base" },
		"path as name":           func(r *Request) { r.Name = "../base" },
		"version as path":        func(r *Request) { r.RunnerVersion = "2.0.0/../.." },
		"short checksum":         func(r *Request) { r.RunnerSHA256 = "abc" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := arrange(t, "fail", 0)
			request := testRequest()
			change(&request)
			if err := w.builder().Build(context.Background(), request); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestTheBuildsOwnDirectoryMustBeUsable(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*testing.T, world){
		"a file": func(t *testing.T, w world) { w.write(t, home, "") },
		"a link": func(_ *testing.T, w world) { _ = os.Symlink(w.path("tart"), w.path(home)) },
		"VMs that link back": func(_ *testing.T, w world) {
			_ = os.MkdirAll(w.path(home, "inputs"), 0o700)
			_ = os.Remove(w.path("tart/vms"))
			_ = os.Symlink(w.path(home, "inputs"), w.path("tart/vms"))
		},
		"linked VMs": func(_ *testing.T, w world) {
			_ = os.Mkdir(w.path(home), 0o700)
			_ = os.Symlink(w.path("tart/vms"), w.path(home, "vms"))
		},
		"a VM that cannot be deleted": func(t *testing.T, w world) {
			_ = os.MkdirAll(w.path(home, "vms", building), 0o700)
			w.write(t, home+"/vms/"+building+"/config.json", "{}")
			w.failAt(t, "fail", 2)
		},
		"inputs are a file": func(t *testing.T, w world) {
			_ = os.Mkdir(w.path(home), 0o700)
			w.write(t, home+"/inputs", "")
		},
		"the helper's place is taken": func(_ *testing.T, w world) { _ = os.MkdirAll(w.path(home, "inputs", helperAsset), 0o700) },
		"log is a directory":          func(_ *testing.T, w world) { _ = os.MkdirAll(w.path(home, "build.log"), 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := arrange(t, "fail", 0)
			spoil(t, w)
			if err := w.builder().Build(context.Background(), testRequest()); err == nil {
				t.Fatal("the build went on")
			}
			if strings.Contains(w.read("calls"), "pull") {
				t.Fatal("the build went on to download")
			}
		})
	}
}

func TestDefaultInputsArePinned(t *testing.T) {
	t.Parallel()
	builder, err := ForThisHost(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(builder.image.Digest, "sha256:") || !sha256Grammar.MatchString(builder.image.Digest[7:]) {
		t.Errorf("image digest %q", builder.image.Digest)
	}
	request := Request{Name: "base", RunnerVersion: DefaultRunnerVersion, RunnerSHA256: DefaultRunnerSHA256}
	if err := request.validate(); err != nil {
		t.Error(err)
	}
}

func TestThisHostAnswersForItself(t *testing.T) {
	bin, tartHome := t.TempDir(), t.TempDir()
	if err := os.Symlink(fakeTartScript, filepath.Join(bin, "tart")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TART_HOME", tartHome)
	builder, err := ForThisHost(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if version, err := builder.Host.TartVersion(context.Background()); err != nil || version != minimumTartVersion {
		t.Errorf("Tart version %q, error %v", version, err)
	}
	if free, err := builder.Host.FreeBytes(); err != nil || free == 0 {
		t.Errorf("free %d, error %v", free, err)
	}
	t.Setenv("TART_HOME", "relative")
	if _, err := ForThisHost(io.Discard); err == nil {
		t.Error("a build would delete VMs below the working directory")
	}
}

func TestFreeBytesCountsWhatTheBuildAlreadyHolds(t *testing.T) {
	home := t.TempDir()
	held := filepath.Join(home, buildHome)
	if err := os.Mkdir(held, 0o700); err != nil {
		t.Fatal(err)
	}
	// Enough to stand out from what the rest of the machine writes meanwhile.
	const size = 64 << 20
	if err := os.WriteFile(filepath.Join(held, "download"), bytes.Repeat([]byte{1}, size), 0o600); err != nil {
		t.Fatal(err)
	}
	var volume syscall.Statfs_t
	if err := syscall.Statfs(home, &volume); err != nil {
		t.Fatal(err)
	}
	free, err := freeBytes(home, held)
	if err != nil || free < volume.Bavail*uint64(volume.Bsize)+size/2 {
		t.Fatalf("free %d of %d, error %v", free, volume.Bavail*uint64(volume.Bsize), err)
	}
	if _, err := freeBytes(home, filepath.Join(home, "absent")); err != nil {
		t.Fatalf("no download yet: %v", err)
	}
	if _, err := freeBytes(home, strings.Repeat("a", 5000)); err == nil {
		t.Fatal("an unreadable download counted as absent")
	}
	if _, err := freeBytes(filepath.Join(home, "no Tart home yet"), held); err != nil {
		t.Fatalf("a Tart that has not run yet: %v", err)
	}
	if _, err := freeBytes(filepath.Join(home, "absent", "home"), held); err == nil {
		t.Fatal("an absent volume was measured")
	}
}

// pullImage puts the test image into Tart's cache, as `tart pull` does.
func pullImage(w world) {
	directory := testImage.cachePath(w.path(home))
	_ = os.MkdirAll(directory, 0o700)
	_ = os.WriteFile(filepath.Join(directory, "manifest.json"), []byte(testManifest()), 0o600)
	_ = os.WriteFile(filepath.Join(directory, "disk.img"), []byte(testDisk), 0o600)
	_ = os.WriteFile(filepath.Join(directory, "config.json"), []byte("config"), 0o600)
	_ = os.WriteFile(filepath.Join(directory, "nvram.bin"), []byte("nvram"), 0o600)
}

// fakeTart is the part of `tart` a build uses. A VM is a directory with a `disk`
// that records what happened to it; its running process holds a lock on it, so it
// stops being "running" the instant the process dies, as with the real one.
func fakeTart(root string, args []string) int {
	w := newWorld(root)
	if args[0] == "--version" {
		fmt.Println(minimumTartVersion)
		return 0
	}
	mode, failAt, _ := strings.Cut(w.read("fault"), " ")
	vm := func(name string) string { return w.path(home, "vms", name) }
	fail := func(text string) int { fmt.Fprintln(os.Stderr, text); return 1 }
	probe := args[0] == "exec" && args[len(args)-1] == "true"
	if probe && mode == "mute" {
		return 1
	}
	reached := false
	if !probe {
		calls, err := os.OpenFile(w.path("calls"), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return fail(err.Error())
		}
		verb := args[0]
		if verb == "exec" && slices.Contains(args, "sudo") {
			verb = "shutdown"
		}
		prune := "on"
		if os.Getenv("TART_NO_AUTO_PRUNE") != "" {
			prune = "off"
		}
		fmt.Fprintf(calls, "%s %s prune=%s home=%s\n", verb, args[1], prune, filepath.Base(os.Getenv("TART_HOME")))
		reached = strconv.Itoa(len(w.calls())) == failAt
	}
	if reached {
		switch mode {
		case "fail":
			return fail("tart failed")
		case "hang":
			time.Sleep(time.Minute)
		case "kill":
			w.awaitKill()
			if args[0] != "clone" {
				return 1
			}
			// A clone that outlives its build finishes while the next build runs.
		case "kill-after":
			if args[0] != "run" { // a VM says so itself, once it runs
				defer w.awaitKill()
			}
		}
	}
	// Asking whether a VM runs takes its lock for a moment, so only a lock that stays
	// held means that it does.
	running := func(name string) bool {
		for range 20 {
			lock, err := filelock.TryAcquire(filepath.Join(vm(name), "lock"))
			if err == nil {
				_ = lock.Close()
				return false
			}
			time.Sleep(time.Millisecond)
		}
		return true
	}
	switch args[0] {
	case "pull":
		if !exists(testImage.cachePath(w.path(home))) {
			pullImage(w)
		}
	case "clone":
		disk := "image"
		if args[1] != testImage.reference() {
			if running(args[1]) {
				return fail("source is running")
			}
			disk = w.read(home + "/vms/" + args[1] + "/disk")
		}
		// Tart too moves a finished copy into place.
		copied, err := os.MkdirTemp(root, "clone")
		if err != nil {
			return fail(err.Error())
		}
		_ = os.WriteFile(filepath.Join(copied, "disk"), []byte(disk), 0o600)
		_ = os.WriteFile(filepath.Join(copied, "config.json"), []byte("{}"), 0o600)
		if err := os.Rename(copied, vm(args[2])); err != nil {
			return fail(err.Error())
		}
	case "set":
	case "run":
		lock, err := filelock.TryAcquire(filepath.Join(vm(args[1]), "lock"))
		for tries := 0; errors.Is(err, filelock.ErrHeld) && tries < 500; tries++ {
			time.Sleep(time.Millisecond)
			lock, err = filelock.TryAcquire(filepath.Join(vm(args[1]), "lock"))
		}
		if err != nil {
			return fail(err.Error())
		}
		defer func() { _ = lock.Close() }()
		if reached {
			_ = os.WriteFile(w.path("reached"), nil, 0o600)
		}
		halt := filepath.Join(vm(args[1]), "halt")
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline) && !exists(halt); {
			time.Sleep(2 * time.Millisecond)
		}
		_ = os.Remove(halt)
	case "exec":
		if !running(args[1]) {
			return fail("not running")
		}
		disk := filepath.Join(vm(args[1]), "disk")
		note := func(text string) {
			body, _ := os.ReadFile(disk)
			_ = os.WriteFile(disk, append(body, text...), 0o600)
		}
		switch script := args[len(args)-1]; script {
		case "true":
		case provisionScript:
			note("+provisioned")
		case checkScript:
			if body, _ := os.ReadFile(disk); string(body) != "image+provisioned+halted" {
				return fail("checked " + string(body))
			}
			fmt.Println("check output")
			_ = os.WriteFile(w.path("checked"), nil, 0o600)
		default:
			note("+halted")
			_ = os.WriteFile(filepath.Join(vm(args[1]), "halt"), nil, 0o600)
		}
	case "delete":
		if !exists(filepath.Join(vm(args[1]), "config.json")) {
			return fail("no configuration") // half deleted, as after an interrupted deletion
		}
		if running(args[1]) {
			return fail("still running")
		}
		_ = os.RemoveAll(vm(args[1]))
	case "stop":
		if !running(args[1]) {
			return fail("not running")
		}
		_ = os.WriteFile(filepath.Join(vm(args[1]), "halt"), nil, 0o600)
		for running(args[1]) {
			time.Sleep(2 * time.Millisecond)
		}
	default:
		return fail("unexpected tart " + args[0])
	}
	return 0
}
