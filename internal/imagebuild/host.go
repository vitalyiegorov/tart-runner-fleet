package imagebuild

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/app"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
)

const (
	// firstHostMacOSMajor is the oldest host macOS an image was built on.
	firstHostMacOSMajor = 15
	// minimumTartVersion is the release whose commands this build was written against.
	minimumTartVersion = "2.32.1"
	gigabyte           = 1_000_000_000
	// The pulled image takes about 85 GB, and the VM writes the rest.
	downloadBytes = 85 * gigabyte
	neededBytes   = downloadBytes + 45*gigabyte
)

// Host answers what this machine is. Each field is one observation.
type Host struct {
	Platform     string // GOOS/GOARCH
	MacOSVersion func() (string, error)
	TartVersion  func(context.Context) (string, error)
	// FreeBytes counts what a build already downloaded as free, so that a build which
	// had room to start has room to go on.
	FreeBytes func() (uint64, error)
}

// Unsupported lists what keeps this host from running macOS guests at all, so the
// operator fixes it all at once. An observation that could not be made counts.
func (h Host) Unsupported(ctx context.Context) []string {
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
	} else if order, err := autoupdate.CompareVersions(version, minimumTartVersion); err != nil || order < 0 {
		missing = append(missing, fmt.Sprintf("Tart %s or later is required; this Mac has %q", minimumTartVersion, version))
	}
	return missing
}

// Missing adds the disk space a build needs.
func (h Host) Missing(ctx context.Context) []string {
	missing := h.Unsupported(ctx)
	if free, err := h.FreeBytes(); err != nil {
		missing = append(missing, "cannot read free disk space: "+err.Error())
	} else if free < neededBytes {
		missing = append(missing, fmt.Sprintf("%d GB of free disk space is required; this Mac has %d GB",
			neededBytes/gigabyte, free/gigabyte))
	}
	return missing
}
