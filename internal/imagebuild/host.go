package imagebuild

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
)

const (
	// firstHostMacOSMajor is the oldest host macOS an image was built on.
	firstHostMacOSMajor = 15
	// minimumTartVersion is the release whose commands this build was written against.
	minimumTartVersion = "2.32.1"
	gigabyte           = 1_000_000_000
	// The pulled image takes about 90 GB, and the clone writes the rest.
	freeWithDownload = 130 * gigabyte
	freeWithImage    = 50 * gigabyte
)

// Host answers what this machine is. Each field is one observation.
type Host struct {
	Platform     string // GOOS/GOARCH
	MacOSVersion func() (string, error)
	TartVersion  func(context.Context) (string, error)
	FreeBytes    func() (uint64, error)
}

// missing lists everything that would stop a build on this host, so the operator
// fixes it all at once. An observation that could not be made counts as missing.
func (h Host) missing(ctx context.Context, imagePresent bool) []string {
	if h.Platform != "darwin/arm64" {
		return []string{"an Apple silicon Mac is required; this host is " + h.Platform}
	}
	var missing []string
	if version, err := h.MacOSVersion(); err != nil {
		missing = append(missing, "cannot read the macOS version: "+err.Error())
	} else if major, err := strconv.Atoi(strings.SplitN(version, ".", 2)[0]); err != nil ||
		major < firstHostMacOSMajor || major >= app.FirstUnvalidatedGuestHostMacOSMajor {
		missing = append(missing, fmt.Sprintf("macOS %d to %d is required; this Mac runs %s",
			firstHostMacOSMajor, app.FirstUnvalidatedGuestHostMacOSMajor-1, version))
	}
	if version, err := h.TartVersion(ctx); err != nil {
		missing = append(missing, "Tart is not installed or does not start; install it from https://tart.run: "+err.Error())
	} else if !atLeast(version, minimumTartVersion) {
		missing = append(missing, fmt.Sprintf("Tart %s or later is required; this Mac has %q", minimumTartVersion, version))
	}
	need := uint64(freeWithDownload)
	if imagePresent {
		need = freeWithImage
	}
	if free, err := h.FreeBytes(); err != nil {
		missing = append(missing, "cannot read free disk space: "+err.Error())
	} else if free < need {
		missing = append(missing, fmt.Sprintf("%d GB of free disk space is required; this Mac has %d GB",
			need/gigabyte, free/gigabyte))
	}
	return missing
}

// atLeast compares dotted numeric versions. Anything else is not at least anything.
func atLeast(version, minimum string) bool {
	have, want := strings.Split(version, "."), strings.Split(minimum, ".")
	if len(have) != len(want) {
		return false
	}
	for index := range want {
		left, leftErr := strconv.Atoi(have[index])
		right, rightErr := strconv.Atoi(want[index])
		if leftErr != nil || rightErr != nil {
			return false
		}
		if left != right {
			return left > right
		}
	}
	return true
}
