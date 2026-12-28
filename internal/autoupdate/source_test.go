package autoupdate

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type releaseCommand struct {
	metadata    string
	assets      string
	calls       []string
	apiErr      error
	downloadErr error
}

func (c *releaseCommand) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	c.calls = append(c.calls, name+" "+strings.Join(args, " "))
	if name == "gh" && len(args) > 1 && args[0] == "api" {
		return []byte(c.metadata), c.apiErr
	}
	if name == "gh" && len(args) > 1 && args[0] == "release" {
		if c.downloadErr != nil {
			return nil, c.downloadErr
		}
		destination := args[len(args)-1]
		entries, err := os.ReadDir(c.assets)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			body, readErr := os.ReadFile(filepath.Join(c.assets, entry.Name()))
			if readErr != nil {
				return nil, readErr
			}
			if writeErr := os.WriteFile(filepath.Join(destination, entry.Name()), body, 0o600); writeErr != nil {
				return nil, writeErr
			}
		}
		return nil, nil
	}
	return nil, errors.New("unexpected command")
}

// A node set up without a GitHub login (ADR 0110) reads the public release.
type publicCommand struct {
	*releaseCommand
	calls   int
	failing int
}

func (c *publicCommand) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		return nil, errors.New(name + " may run forever")
	}
	if name != "curl" {
		return nil, exec.ErrNotFound
	}
	c.calls++
	if c.calls == c.failing {
		return nil, errors.New("offline")
	}
	if len(args) == 2 {
		if args[1] != "https://api.github.com/repos/owner/repo/releases/latest" {
			return nil, errors.New("unexpected address " + args[1])
		}
		return c.releaseCommand.Run(ctx, "gh", "api", "")
	}
	for _, asset := range args[len(args)-2:] {
		if !strings.HasPrefix(asset, "https://github.com/owner/repo/releases/download/v2/") {
			return nil, errors.New("unexpected address " + asset)
		}
	}
	return c.releaseCommand.Run(ctx, "gh", "release", args[2])
}

func TestAPublicReleaseNeedsNoGitHubCLI(t *testing.T) {
	assets := makeReleaseAssets(t, t.TempDir(), "v2", false)
	for failing, want := range []string{"", "query latest release", "download release"} {
		command := &publicCommand{releaseCommand: &releaseCommand{metadata: `{"tag_name":"v2"}`, assets: assets}, failing: failing}
		release, err := LatestProductionRelease(context.Background(), t.TempDir(), "owner/repo", command, testTarget)
		if want == "" {
			if err != nil || release.Version != "v2" {
				t.Fatalf("release %+v, %v", release, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "offline") {
			t.Errorf("error = %v, want %q and both causes", err, want)
		}
	}
}

func TestLatestProductionReleaseFailsClosedAtSourceBoundaries(t *testing.T) {
	for _, test := range []struct {
		name, root, repository, metadata string
		command                          Command
	}{
		{name: "relative root", root: "relative", repository: "owner/repo", command: &releaseCommand{}},
		{name: "unsafe repository", root: t.TempDir(), repository: "owner/repo/extra", command: &releaseCommand{}},
		{name: "nil command", root: t.TempDir(), repository: "owner/repo"},
		{name: "API", root: t.TempDir(), repository: "owner/repo", command: &releaseCommand{apiErr: errors.New("offline")}},
		{name: "invalid JSON", root: t.TempDir(), repository: "owner/repo", command: &releaseCommand{metadata: `{`}},
		{name: "draft", root: t.TempDir(), repository: "owner/repo", command: &releaseCommand{metadata: `{"tag_name":"v2","draft":true}`}},
		{name: "tag", root: t.TempDir(), repository: "owner/repo", command: &releaseCommand{metadata: `{"tag_name":"../../bad"}`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := LatestProductionRelease(context.Background(), test.root, test.repository, test.command, testTarget); err == nil {
				t.Fatal("unsafe source accepted")
			}
		})
	}

	root := t.TempDir()
	invalid := filepath.Join(root, "releases", "v2")
	if err := os.MkdirAll(invalid, 0o700); err != nil {
		t.Fatal(err)
	}
	command := &releaseCommand{metadata: `{"tag_name":"v2"}`}
	if _, err := LatestProductionRelease(context.Background(), root, "owner/repo", command, testTarget); err == nil {
		t.Fatal("invalid existing generation accepted")
	}

	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "releases"), 0o700); err != nil {
		t.Fatal(err)
	}
	command = &releaseCommand{metadata: `{"tag_name":"v2"}`, downloadErr: errors.New("download")}
	if _, err := LatestProductionRelease(context.Background(), root, "owner/repo", command, testTarget); err == nil {
		t.Fatal("download failure ignored")
	}

	root = t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "downloads"), []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	command = &releaseCommand{metadata: `{"tag_name":"v2"}`}
	if _, err := LatestProductionRelease(context.Background(), root, "owner/repo", command, testTarget); err == nil {
		t.Fatal("download directory failure ignored")
	}

	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "releases"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "releases", "v2"), []byte("not a generation"), 0o600); err != nil {
		t.Fatal(err)
	}
	command = &releaseCommand{metadata: `{"tag_name":"v2"}`, assets: makeReleaseAssets(t, root, "v2", false)}
	if _, err := LatestProductionRelease(context.Background(), root, "owner/repo", command, testTarget); err == nil {
		t.Fatal("release path collision ignored")
	}

	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "releases"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("v2", filepath.Join(root, "releases", "v2")); err != nil {
		t.Fatal(err)
	}
	if _, err := LatestProductionRelease(context.Background(), root, "owner/repo", &releaseCommand{metadata: `{"tag_name":"v2"}`}, testTarget); err == nil {
		t.Fatal("unreadable release path accepted")
	}

	root = t.TempDir()
	downloads := filepath.Join(root, "downloads")
	if err := os.Mkdir(downloads, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(downloads, 0o700)
	if _, err := LatestProductionRelease(context.Background(), root, "owner/repo", &releaseCommand{metadata: `{"tag_name":"v2"}`}, testTarget); err == nil {
		t.Fatal("unwritable download directory accepted")
	}
}

func TestChecksumAndArchiveReadersRejectMalformedInputs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "asset"), []byte("asset"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, sum := range []string{"", "bad line\n", strings.Repeat("x", 2<<20)} {
		path := filepath.Join(dir, "sums")
		if err := os.WriteFile(path, []byte(sum), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := VerifyNamedChecksum(path, dir, "asset"); err == nil {
			t.Fatalf("malformed checksum accepted: %.20q", sum)
		}
	}
	if err := VerifyNamedChecksum(filepath.Join(dir, "missing"), dir, "asset"); err == nil {
		t.Fatal("missing checksum accepted")
	}
	missingAssetDir := t.TempDir()
	digest := sha256.Sum256([]byte("missing"))
	if err := os.WriteFile(filepath.Join(missingAssetDir, "sums"), []byte(hex.EncodeToString(digest[:])+"  asset\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyNamedChecksum(filepath.Join(missingAssetDir, "sums"), missingAssetDir, "asset"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing asset error=%v", err)
	}
	badArchive := filepath.Join(dir, "bad.tar.gz")
	if err := os.WriteFile(badArchive, []byte("bad gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractRelease(badArchive, t.TempDir()); err == nil {
		t.Fatal("bad gzip accepted")
	}
	if err := extractRelease(filepath.Join(dir, "missing.tar.gz"), t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing archive error=%v", err)
	}

	for _, header := range []*tar.Header{
		{Name: "directory", Typeflag: tar.TypeDir},
		{Name: "../escape", Typeflag: tar.TypeReg},
		{Name: "huge", Typeflag: tar.TypeReg, Size: (256 << 20) + 1},
	} {
		archive := filepath.Join(t.TempDir(), "case.tar.gz")
		file, _ := os.Create(archive)
		gzipWriter := gzip.NewWriter(file)
		tarWriter := tar.NewWriter(gzipWriter)
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		_ = tarWriter.Close()
		_ = gzipWriter.Close()
		_ = file.Close()
		if err := extractRelease(archive, t.TempDir()); err == nil {
			t.Fatalf("unsafe header accepted: %+v", header)
		}
	}
}

func TestArchiveExtractorRejectsDuplicateAndExcessiveMembers(t *testing.T) {
	makeArchive := func(t *testing.T, names []string) string {
		t.Helper()
		archive := filepath.Join(t.TempDir(), "case.tar.gz")
		file, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		gzipWriter := gzip.NewWriter(file)
		tarWriter := tar.NewWriter(gzipWriter)
		for _, name := range names {
			if err := tarWriter.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := tarWriter.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		if err := tarWriter.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gzipWriter.Close(); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		return archive
	}
	if err := extractRelease(makeArchive(t, []string{"same", "same"}), t.TempDir()); err == nil {
		t.Fatal("duplicate archive member accepted")
	}
	names := make([]string, 129)
	for index := range names {
		names[index] = fmt.Sprintf("file-%03d", index)
	}
	if err := extractRelease(makeArchive(t, names), t.TempDir()); !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("excessive archive error=%v", err)
	}
}

func TestStageChecksumManifestCopiesExternalAssetWithoutOverwriting(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	source := filepath.Join(sourceDir, "SHA256SUMS")
	destination := filepath.Join(destinationDir, "SHA256SUMS")
	if err := os.WriteFile(source, []byte("external manifest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stageChecksumManifest(source, destination); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(destination)
	if err != nil || string(body) != "external manifest\n" {
		t.Fatalf("manifest=%q err=%v", body, err)
	}
	if err := stageChecksumManifest(filepath.Join(sourceDir, "missing"), filepath.Join(destinationDir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source error=%v", err)
	}
	if err := stageChecksumManifest(source, destination); !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("archive manifest overwrite error=%v", err)
	}
	blocked := filepath.Join(destinationDir, "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stageChecksumManifest(source, filepath.Join(blocked, "SHA256SUMS")); err == nil {
		t.Fatal("invalid destination accepted")
	}
}

// testTarget fixes the platform every source fixture is built for. CI runs on
// whichever node it owns, so reading runtime.GOOS here would make these
// assertions pass on one machine and fail on the other.
var testTarget = Target{OS: "darwin", Arch: "arm64"}

// TestTargetNamesOnePlatformsAssets pins both halves of the per-node release:
// the archive an updater downloads and the service definition its generation
// must carry a verified copy of.
func TestTargetNamesOnePlatformsAssets(t *testing.T) {
	apple := Target{OS: "darwin", Arch: "arm64"}
	geekom := Target{OS: "linux", Arch: "amd64"}
	if name := apple.ArchiveName("v1.2.3"); name != "tart-runner-fleet-v1.2.3-darwin-arm64.tar.gz" {
		t.Errorf("darwin archive = %q", name)
	}
	if name := geekom.ArchiveName("v1.2.3"); name != "tart-runner-fleet-v1.2.3-linux-amd64.tar.gz" {
		t.Errorf("linux archive = %q", name)
	}
	if definition := apple.ServiceDefinition(); definition != "com.vitalyiegorov.tart-runner-fleet.authority.plist" {
		t.Errorf("darwin service definition = %q", definition)
	}
	if definition := geekom.ServiceDefinition(); definition != "tart-runner-fleet-authority.service" {
		t.Errorf("linux service definition = %q", definition)
	}
	if current := CurrentTarget(); current.OS == "" || current.Arch == "" {
		t.Errorf("current target = %#v", current)
	}
}

// TestUnnamedTargetIsRefused keeps a caller from downloading whatever asset a
// zero value happens to name.
func TestUnnamedTargetIsRefused(t *testing.T) {
	for _, target := range []Target{{}, {OS: "linux"}, {Arch: "amd64"}} {
		if _, err := LatestProductionRelease(context.Background(), "/root", "owner/repo",
			&releaseCommand{metadata: `{"tag_name":"v2"}`}, target); !errors.Is(err, ErrInvalidGeneration) {
			t.Errorf("target %#v was accepted: %v", target, err)
		}
	}
}

func makeReleaseAssets(t *testing.T, root, version string, malicious bool, embedManifest ...bool) string {
	t.Helper()
	releaseRoot := filepath.Join(t.TempDir(), "fixture")
	dir := makeRelease(t, releaseRoot, version)
	assets := filepath.Join(t.TempDir(), "assets")
	if err := os.MkdirAll(assets, 0o700); err != nil {
		t.Fatal(err)
	}
	archiveName := testTarget.ArchiveName(version)
	archivePath := filepath.Join(assets, archiveName)
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		// Production creates the archive before the external checksum manifest,
		// because embedding an archive's own digest would be circular.
		if entry.Name() == "SHA256SUMS" && (len(embedManifest) == 0 || !embedManifest[0]) {
			continue
		}
		body, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		if readErr != nil {
			t.Fatal(readErr)
		}
		name := entry.Name()
		if malicious && name == "fleet" {
			name = "../fleet"
		}
		if err := tarWriter.WriteHeader(&tar.Header{Name: name, Mode: 0o700, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(tarWriter, strings.NewReader(string(body))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(archivePath)
	digest := sha256.Sum256(body)
	releaseSums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	externalSums := append(releaseSums, []byte(hex.EncodeToString(digest[:])+"  "+archiveName+"\n")...)
	if err := os.WriteFile(filepath.Join(assets, "SHA256SUMS"), externalSums, 0o600); err != nil {
		t.Fatal(err)
	}
	return assets
}

func TestLatestProductionReleaseDownloadsVerifiesAndExtractsOnce(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "releases"), 0o700); err != nil {
		t.Fatal(err)
	}
	command := &releaseCommand{metadata: `{"tag_name":"v2","draft":false,"prerelease":false}`, assets: makeReleaseAssets(t, root, "v2", false)}
	release, err := LatestProductionRelease(context.Background(), root, "owner/repo", command, testTarget)
	if err != nil || release.Version != "v2" || release.Dir != filepath.Join(root, "releases", "v2") {
		t.Fatalf("release=%+v err=%v", release, err)
	}
	if _, err := os.Stat(filepath.Join(release.Dir, "fleet")); err != nil {
		t.Fatal(err)
	}
	if _, err := LatestProductionRelease(context.Background(), root, "owner/repo", command, testTarget); err != nil {
		t.Fatal(err)
	}
	downloads := 0
	for _, call := range command.calls {
		if strings.Contains(call, "release download") {
			downloads++
		}
	}
	if downloads != 1 {
		t.Fatalf("downloads=%d calls=%v", downloads, command.calls)
	}
}

func TestLatestProductionReleaseRejectsPrereleaseTamperingAndTraversal(t *testing.T) {
	for _, test := range []struct {
		name, metadata string
		malicious      bool
		tamper         bool
	}{
		{name: "prerelease", metadata: `{"tag_name":"v2","prerelease":true}`},
		{name: "archive traversal", metadata: `{"tag_name":"v2"}`, malicious: true},
		{name: "checksum", metadata: `{"tag_name":"v2"}`, tamper: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "releases"), 0o700); err != nil {
				t.Fatal(err)
			}
			assets := makeReleaseAssets(t, root, "v2", test.malicious)
			if test.tamper {
				entries, _ := os.ReadDir(assets)
				for _, entry := range entries {
					if strings.HasSuffix(entry.Name(), ".tar.gz") {
						if err := os.WriteFile(filepath.Join(assets, entry.Name()), []byte("tampered"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			_, err := LatestProductionRelease(context.Background(), root, "owner/repo", &releaseCommand{metadata: test.metadata, assets: assets}, testTarget)
			if err == nil {
				t.Fatal("unsafe release accepted")
			}
		})
	}
}

func TestLatestProductionReleaseRejectsArchiveEmbeddedChecksumManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "releases"), 0o700); err != nil {
		t.Fatal(err)
	}
	assets := makeReleaseAssets(t, root, "v2", false, true)
	_, err := LatestProductionRelease(context.Background(), root, "owner/repo", &releaseCommand{metadata: `{"tag_name":"v2"}`, assets: assets}, testTarget)
	if !errors.Is(err, ErrInvalidGeneration) {
		t.Fatalf("embedded checksum manifest error=%v", err)
	}
}
