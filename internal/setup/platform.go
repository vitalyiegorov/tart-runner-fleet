package setup

import (
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
)

// platform is what differs between a Mac with Tart and a Linux machine with Podman.
type platform struct {
	// guest is what a job runs in, and fresh introduces it to the operator.
	guest, fresh string
	// image names the base image, before the end of the node's name.
	image string
	// labels are all shapes a job can ask for. The names and what they mean are the same on
	// every machine, so a workflow does not change when the machine does.
	labels []string
	// services are the files of which an installed fleet has one.
	services []string
	// log is where the service writes its errors, and awake says when it works.
	log, awake string
	// building says what the image build is like, and imageGB is the free space that setup
	// must find for it above the floor. Zero is a build that measures the disk itself.
	building string
	imageGB  int
	// remove is the command that deletes a stopped guest or the image, and stop the one with
	// which an operator ends a guest.
	remove func(name string) []string
	stop   string
	// browser is the command that opens a page, or nothing on a machine without a screen.
	browser []string
	// workflow, example and try are the first workflow, and advice what the operator should
	// know about the machine.
	workflow, example, try, advice string
	fit                            func(Machine) (size, error)
	config                         func(size, record) map[string]any
}

// Machine is what the size of a node depends on.
type Machine struct{ CPU, MemoryGB, DiskGB, FreeGB int }

// shape is one kind of runner and how many of it run at once.
type shape struct {
	label            string
	cpu, memoryGB, n int
}

// size is how much of a machine its runners get. No guest starts below freeDiskGB.
type size struct {
	cpu, memoryGB, freeDiskGB int
	// loadAverage is the load above which no guest starts, and guests how many run at once.
	loadAverage, guests int
	shapes              []shape
}

// shape makes the shape that runs as often as it fits, and at most `most` times.
func (s size) shape(label string, cpu, memoryGB, most int) shape {
	return shape{label: label, cpu: cpu, memoryGB: memoryGB, n: min(most, s.cpu/cpu, s.memoryGB/memoryGB)}
}

// systemdServices are the units of which a Linux fleet has at least one.
var systemdServices = []string{autoupdate.SystemdUnitName("authority"), autoupdate.SystemdUnitName("observe"),
	autoupdate.SystemdUnitName("shadow"), autoupdate.SystemdUnitName("canary"), "tart-runner-fleet-updater.timer", "tart-runner-fleet-updater.service"}
