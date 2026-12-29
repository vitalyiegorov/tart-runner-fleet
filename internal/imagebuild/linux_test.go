package imagebuild

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// podmanWorld is a release and a Podman that keeps one file per image.
type podmanWorld struct {
	t       *testing.T
	root    string
	out     bytes.Buffer
	builder LinuxBuilder
}

func newPodmanWorld(t *testing.T) *podmanWorld {
	t.Helper()
	w := &podmanWorld{t: t, root: t.TempDir()}
	w.builder = LinuxBuilder{Podman: filepath.Join(w.root, "podman"), ReleaseDir: w.root, Out: &w.out}
	w.write(linuxHelperAsset, "helper")
	w.write("SHA256SUMS", sum("helper")+"  "+linuxHelperAsset+"\n")
	w.write("podman", `#!/bin/sh
cd "$(dirname "$0")" || exit 125
echo "$*" >> calls
[ -e broken ] && { echo "no storage" >&2; exit 125; }
[ -e "broken-${3##*@}" ] && { echo "no storage" >&2; exit 125; }
case "$1 $2" in
"image exists") [ -e "image-${3##*/}" ] ;;
"image rm") rm -f "image-${5##*/}" ;;
"build "*)
	for context; do case "$context" in BASE=*) touch "image-${context##*/}" ;; esac; done
	ls "$context" > context; cat "$context/tart-runner-fleet-bootstrap" >> context
	[ -e hangs ] && { trap 'touch cleaned; exit 1' TERM; touch started; while :; do sleep 0.01; done; }
	[ -e fails ] && { echo "no network"; exit 1; }
	while [ "$1" != --tag ]; do shift; done
	touch "image-${2##*/}"
esac
`)
	return w
}

func (w *podmanWorld) write(name, body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.root, name), []byte(body), 0o700); err != nil {
		w.t.Fatal(err)
	}
}

func (w *podmanWorld) read(name string) string {
	body, _ := os.ReadFile(filepath.Join(w.root, name))
	return string(body)
}

func linuxRequest() Request {
	return Request{Name: DefaultLinuxName, RunnerVersion: DefaultRunnerVersion, RunnerSHA256: DefaultLinuxRunnerSHA256}
}

func TestLinuxBuildMakesOneImageFromPinnedInputs(t *testing.T) {
	w := newPodmanWorld(t)
	t.Setenv("TMPDIR", t.TempDir())
	if err := w.builder.Build(context.Background(), linuxRequest()); err != nil {
		t.Fatalf("%v\n%s", err, &w.out)
	}
	calls := w.read("calls")
	for _, input := range []string{"--layers=false", "--tag localhost/linux-runner-base ", "BASE=docker.io/library/ubuntu@sha256:",
		"RUNNER_VERSION=" + DefaultRunnerVersion, "RUNNER_SHA256=" + DefaultLinuxRunnerSHA256} {
		if !strings.Contains(calls, input) {
			t.Errorf("podman was not given %s: %s", input, calls)
		}
	}
	if got := w.read("context"); got != "Containerfile.base\ninstall-runner-tools.sh\nrunner-tools.txt\ntart-runner-fleet-bootstrap\nhelper" {
		t.Errorf("context:\n%s", got)
	}
	if left, err := os.ReadDir(os.Getenv("TMPDIR")); err != nil || len(left) != 0 {
		t.Errorf("left %v, %v", left, err)
	}
	if images := w.images(); !slices.Equal(images, []string{"image-linux-runner-base"}) {
		t.Errorf("images %v", images)
	}
	// The service may start its next container from the image that is there.
	if err := w.builder.Build(context.Background(), linuxRequest()); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second build: %v", err)
	}
	if strings.Count(w.read("calls"), "build ") != 1 {
		t.Errorf("the image was built again: %s", w.read("calls"))
	}
}

func TestLinuxBuildStopsAtTheFirstFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*podmanWorld, *Request)
		want    string
	}{
		"name":           {func(_ *podmanWorld, r *Request) { r.Name = "trf-mine" }, "belong to the fleet"},
		"helper":         {func(w *podmanWorld, _ *Request) { w.write(linuxHelperAsset, "changed") }, "installed release"},
		"podman":         {func(w *podmanWorld, _ *Request) { w.write("broken", "") }, "ask Podman for localhost/linux-runner-base"},
		"base":           {func(w *podmanWorld, _ *Request) { w.write("broken-"+linuxBase[strings.Index(linuxBase, "@")+1:], "") }, "ask Podman for docker.io/library/ubuntu"},
		"no podman":      {func(w *podmanWorld, _ *Request) { w.builder.Podman = "/absent" }, "ask Podman"},
		"build":          {func(w *podmanWorld, _ *Request) { w.write("fails", "") }, "Nothing was named localhost/linux-runner-base"},
		"temporary":      {func(*podmanWorld, *Request) { t.Setenv("TMPDIR", "/absent") }, "/absent"},
		"full temporary": {func(w *podmanWorld, _ *Request) { t.Setenv("TMPDIR", w.sealed()) }, "permission denied"},
	} {
		t.Run(name, func(t *testing.T) {
			w, request := newPodmanWorld(t), linuxRequest()
			tc.prepare(w, &request)
			err := w.builder.Build(context.Background(), request)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v", err)
			}
			if images := w.images(); len(images) != 0 {
				t.Errorf("images %v", images)
			}
		})
		t.Setenv("TMPDIR", "")
	}
}

func (w *podmanWorld) images() []string {
	found, _ := filepath.Glob(filepath.Join(w.root, "image-*"))
	for i := range found {
		found[i] = filepath.Base(found[i])
	}
	return found
}

// sealed is a directory in which nothing can be made.
func (w *podmanWorld) sealed() string {
	directory := filepath.Join(w.root, "sealed")
	if err := os.Mkdir(directory, 0o500); err != nil {
		w.t.Fatal(err)
	}
	return directory
}

// A killed Podman would leave its working container, which holds gigabytes.
func TestACancelledLinuxBuildLetsPodmanCleanUp(t *testing.T) {
	w := newPodmanWorld(t)
	w.write("hangs", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for w.read("started") == "" {
			if _, err := os.Stat(filepath.Join(w.root, "started")); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	if err := w.builder.Build(ctx, linuxRequest()); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.root, "cleaned")); err != nil {
		t.Error("Podman was killed before it could clean up")
	}
}

func TestLinuxBuildKeepsAnUbuntuImageThatWasThere(t *testing.T) {
	w := newPodmanWorld(t)
	ubuntu := "image-" + filepath.Base(linuxBase)
	w.write(ubuntu, "")
	if err := w.builder.Build(context.Background(), linuxRequest()); err != nil {
		t.Fatal(err)
	}
	if images := w.images(); !slices.Contains(images, ubuntu) || len(images) != 2 {
		t.Errorf("images %v", images)
	}
}

func TestTheLinuxInputsArePinned(t *testing.T) {
	t.Parallel()
	builder, err := LinuxForThisHost(io.Discard)
	if err != nil || builder.Podman != "podman" || !filepath.IsAbs(builder.ReleaseDir) {
		t.Fatalf("%+v, %v", builder, err)
	}
	if err := linuxRequest().validate(); err != nil {
		t.Error(err)
	}
	if _, digest, _ := strings.Cut(linuxBase, "@sha256:"); !sha256Grammar.MatchString(digest) {
		t.Errorf("base %q", linuxBase)
	}
}
