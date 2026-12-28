package imagebuild

import (
	"context"
	"crypto/md5" // #nosec G501 -- see partialPath.
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrChecksum reports an input whose content is not the pinned one.
var ErrChecksum = errors.New("content does not match its pinned SHA-256")

// Image is the public image a build starts from, with the two facts about its
// content the guest scripts need.
type Image struct {
	Repository string
	Digest     string
	XcodeApp   string
	Simulator  string
}

// partialPath is where Tart 2.32.1 keeps an unfinished pull. Should that change, a
// partial download no longer counts as free space, and nothing else happens.
func (i Image) partialPath(tartHome string) string {
	sum := md5.Sum([]byte(i.reference())) // #nosec G401 -- Tart's choice of a file name, not a check.
	return filepath.Join(tartHome, "tmp", hex.EncodeToString(sum[:]))
}

func (i Image) reference() string { return i.Repository + "@" + i.Digest }

// cachePath is where Tart keeps the pulled image under its home directory.
func (i Image) cachePath(tartHome string) string {
	return filepath.Join(tartHome, "cache", "OCIs", filepath.FromSlash(i.Repository), i.Digest)
}

// Download is one file fetched by the host and handed to the guest read-only.
type Download struct {
	URL    string
	SHA256 string
}

func (d Download) file() string { return d.URL[strings.LastIndex(d.URL, "/")+1:] }

// defaultImage is Cirrus Labs' macOS 15 image with Xcode 26.4.1, tag 26.4.1.
var defaultImage = Image{
	Repository: "ghcr.io/cirruslabs/macos-sequoia-xcode",
	Digest:     "sha256:31413f28df83c37b94e76f8feea8046fb1950b3ed42195523408477189a3f76d",
	XcodeApp:   "/Applications/Xcode_26.4.1.app",
	Simulator:  "iPhone 17 Pro",
}

// The pinned runner. GitHub stops giving jobs to a runner 30 days after a newer
// release (ADR 0041), so an operator may name a newer version and its SHA-256.
const (
	DefaultRunnerVersion = "2.339.1"
	DefaultRunnerSHA256  = "7858ee3f0b31047857e4d2a5ab1858ac57dc585152033cc3c806434376826962"
)

func runnerDownload(version, sum string) Download {
	return Download{
		URL: "https://github.com/actions/runner/releases/download/v" + version +
			"/actions-runner-osx-arm64-" + version + ".tar.gz",
		SHA256: sum,
	}
}

// fetch downloads into directory unless a verified copy is already there. The file
// gets its name only after its checksum matched.
func fetch(ctx context.Context, client *http.Client, download Download, directory string) error {
	destination := filepath.Join(directory, download.file())
	if sum, err := fileSHA256(destination); err == nil && sum == download.SHA256 {
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, download.URL, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", download.URL, response.Status)
	}
	partial := destination + ".partial"
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- fixed name in the build's own directory.
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, hash), response.Body)
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("download %s: %w", download.URL, err)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != download.SHA256 {
		_ = os.Remove(partial)
		return fmt.Errorf("%s: %w: expected %s, got %s", download.URL, ErrChecksum, download.SHA256, got)
	}
	return os.Rename(partial, destination)
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path) // #nosec G304 -- path inside the build's own directory or Tart's cache.
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// fileLayers are the parts of an image that Tart stores as they are.
var fileLayers = map[string]string{
	"application/vnd.cirruslabs.tart.config.v1": "config.json",
	"application/vnd.cirruslabs.tart.nvram.v1":  "nvram.bin",
}

const (
	diskLayerType         = "application/vnd.cirruslabs.tart.disk.v2"
	layerSizeAnnotation   = "org.cirruslabs.tart.uncompressed-size"
	layerDigestAnnotation = "org.cirruslabs.tart.uncompressed-content-digest"
)

// verifyImage proves that the image Tart pulled is the pinned one. Tart checks no
// digest of a freshly downloaded layer, so this follows the chain itself: the pinned
// digest covers the manifest, and the manifest states the SHA-256 of the VM's
// configuration, its NVRAM and every consecutive piece of the uncompressed disk.
func verifyImage(ctx context.Context, directory, digest string) error {
	body, err := os.ReadFile(filepath.Join(directory, "manifest.json")) // #nosec G304 -- Tart's own cache.
	if err != nil {
		return fmt.Errorf("read image manifest: %w", err)
	}
	if sum := sha256.Sum256(body); "sha256:"+hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("image manifest: %w", ErrChecksum)
	}
	var manifest struct {
		Layers []struct {
			MediaType   string            `json:"mediaType"`
			Digest      string            `json:"digest"`
			Annotations map[string]string `json:"annotations"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return fmt.Errorf("read image manifest: %w", err)
	}
	disk, err := os.Open(filepath.Join(directory, "disk.img")) // #nosec G304 -- Tart's own cache.
	if err != nil {
		return fmt.Errorf("read image disk: %w", err)
	}
	defer func() { _ = disk.Close() }()

	var offset int64
	for _, layer := range manifest.Layers {
		if name, ok := fileLayers[layer.MediaType]; ok {
			if sum, err := fileSHA256(filepath.Join(directory, name)); err != nil || "sha256:"+sum != layer.Digest {
				return fmt.Errorf("image %s: %w", name, errors.Join(err, ErrChecksum))
			}
		}
		if layer.MediaType != diskLayerType {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		size, err := strconv.ParseInt(layer.Annotations[layerSizeAnnotation], 10, 64)
		if err != nil {
			return fmt.Errorf("image manifest states no size for the disk at byte %d: %w", offset, err)
		}
		hash := sha256.New()
		if _, err := io.CopyN(hash, disk, size); err != nil ||
			"sha256:"+hex.EncodeToString(hash.Sum(nil)) != layer.Annotations[layerDigestAnnotation] {
			return fmt.Errorf("image disk at byte %d: %w", offset, errors.Join(err, ErrChecksum))
		}
		offset += size
	}
	if info, err := disk.Stat(); err != nil || info.Size() != offset || offset == 0 {
		return fmt.Errorf("image disk size: %w", errors.Join(err, ErrChecksum))
	}
	return nil
}
