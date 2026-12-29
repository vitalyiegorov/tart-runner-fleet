package setup

import (
	"fmt"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
)

const (
	builderLabel = "macos-builder"
	compactLabel = "macos-maestro"
	macImage     = imagebuild.DefaultName
	// maxGuests is Apple's limit of running macOS VMs per Mac.
	maxGuests = 2
)

// mac is an Apple silicon Mac with Tart.
var mac = platform{
	guest: "VM", fresh: "macOS VM", image: macImage, labels: []string{builderLabel, compactLabel},
	services: []string{autoupdate.CanonicalPlist}, log: "fleet-authority.stderr.log", awake: "you are logged in",
	building: "The macOS image comes first: a 65 GB download, then about ten minutes.\nKeep this Mac from sleeping until then.",
	remove:   func(name string) []string { return []string{"tart", "delete", name} },
	stop:     "tart stop", browser: []string{"open"},
	workflow: "mac", example: builderLabel, try: "sw_vers && xcodebuild -version",
	advice: "The service starts when you log in, so turn on automatic login, and keep the Mac from sleeping\n" +
		"(System Settings > Energy). It installs new releases by itself.",
	fit: fitMac, config: macConfig,
}

// fitMac leaves two cores and at least 7 GB to macOS, 1 GB of which is the reserve
// without which the daemon starts no VM. The builder takes what one Xcode build can use
// of the rest, but no more than 60% of the memory: a VM starts only while its memory is
// free, and a Mac someone is logged in to rarely has more. The compact shape is the
// smallest that runs a simulator well, so that two fit on a larger Mac. The image build
// asks for 130 GB and leaves 50.
func fitMac(m Machine) (size, error) {
	if m.CPU < 8 || m.MemoryGB < 16 {
		return size{}, fmt.Errorf("a Mac with at least 8 cores and 16 GB of memory is required; this one has %d and %d GB", m.CPU, m.MemoryGB)
	}
	s := size{cpu: m.CPU - 2, memoryGB: m.MemoryGB - max(7, m.MemoryGB/8), freeDiskGB: min(40, max(30, m.DiskGB/10)),
		loadAverage: m.CPU, guests: maxGuests}
	cpu := min(10, s.cpu)
	compactGB := 7
	if s.memoryGB >= 16 {
		compactGB = 8
	}
	s.shapes = []shape{s.shape(builderLabel, cpu, min(2*cpu, s.memoryGB, m.MemoryGB*6/10), maxGuests),
		s.shape(compactLabel, 4, compactGB, maxGuests)}
	return s, nil
}

func macConfig(s size, r record) map[string]any {
	return map[string]any{
		// The other measure takes the file cache for memory in use.
		"pressureMemoryAccounting": true,
		"macosBurst": map[string]any{
			"enabled": true, "admissionPolicy": config.MacOSAdmissionShared, "baseVm": r.own(macImage), "vmPrefix": "gha-macos",
			"rootDiskOptions": "sync=none", "baseImageRunnerVersion": r.ImageRunner,
			"baseImageCapabilities": imagebuild.Capabilities, "builder": r.profile(s.shapes[0]), "compact": r.profile(s.shapes[1]),
		},
	}
}
