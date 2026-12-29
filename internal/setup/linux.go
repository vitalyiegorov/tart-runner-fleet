package setup

import (
	"fmt"
	"strings"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
)

const (
	smallLabel = "linux-2x4"
	largeLabel = "linux-4x8"
	linuxImage = imagebuild.DefaultLinuxName
	// maxContainers is the most a configuration accepts on any machine.
	maxContainers = 16
)

// linux is an x86-64 Linux machine with systemd and rootless Podman. Its image is not a
// container, so it has a command of its own.
var linux = platform{
	guest: "container", fresh: "container with Ubuntu 24.04", image: linuxImage, labels: []string{largeLabel, smallLabel},
	services: []string{autoupdate.SystemdUnitName("authority"), autoupdate.SystemdUnitName("observe"), autoupdate.SystemdUnitName("shadow"),
		autoupdate.SystemdUnitName("canary"), "tart-runner-fleet-updater.timer", "tart-runner-fleet-updater.service"},
	log: "fleet.stderr.log", awake: "this machine is on",
	building: "The runner image comes first: a download of about 500 MB and a few minutes.", imageGB: 10,
	remove: func(name string) []string {
		if strings.HasPrefix(name, linuxImage) {
			return []string{"podman", "image", "rm", "--no-prune", imagebuild.LinuxReference(name)}
		}
		return []string{"podman", "rm", name}
	},
	stop:     "podman stop",
	workflow: "linux", example: smallLabel, try: "cat /etc/os-release",
	advice: "The service starts with this machine and installs new releases by itself.",
	fit:    fitLinux, config: linuxConfig,
}

// fitLinux leaves an eighth of the machine to the system, at least one core and 2 GB, and
// gives the rest to as many jobs as fit. A machine with two cores shares both. A label says
// what a job gets, so a machine that cannot run the larger shape does not offer it.
func fitLinux(m Machine) (size, error) {
	// A machine sold with 8 GB reports 7.
	if m.CPU < 2 || m.MemoryGB < 6 {
		return size{}, fmt.Errorf("a machine with at least 2 cores and 6 GB of memory is required; this one has %d and %d GB", m.CPU, m.MemoryGB)
	}
	s := size{cpu: max(2, m.CPU-max(1, m.CPU/8)), memoryGB: m.MemoryGB - max(2, m.MemoryGB/8), freeDiskGB: min(20, max(10, m.DiskGB/10)),
		loadAverage: 2 * m.CPU}
	small := s.shape(smallLabel, 2, 4, maxContainers)
	if large := s.shape(largeLabel, 4, 8, maxContainers); large.n > 0 {
		s.shapes = append(s.shapes, large)
	}
	s.shapes, s.guests = append(s.shapes, small), small.n
	return s, nil
}

func linuxConfig(s size, r record) map[string]any {
	profiles := make([]map[string]any, 0, len(s.shapes))
	for _, shape := range s.shapes {
		profile := r.profile(shape)
		// A container has no disk of its own. Authority wants the number stated.
		profile["diskGb"] = s.freeDiskGB
		profiles = append(profiles, profile)
	}
	return map[string]any{
		"guestArch": "amd64", "linuxProfiles": profiles, "baseVm": r.own(linuxImage), "baseImageRunnerVersion": r.ImageRunner,
		"executor":   map[string]any{"backend": config.ExecutorPodman, "image": imagebuild.LinuxReference(r.own(linuxImage)), "yieldMemory": true},
		"macosBurst": map[string]any{"enabled": false},
	}
}
