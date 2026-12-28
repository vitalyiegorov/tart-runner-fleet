package setup

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
)

const (
	// imageName is what `fleet image build` calls its image. Setup uses one that is there,
	// and gives its own the name of the node.
	imageName = "macos-runner-base"
	// The two shapes a job can ask for. The names are the same on every Mac, so a
	// workflow does not change when the Mac does.
	builderLabel = "macos-builder"
	compactLabel = "macos-maestro"
	// maxGuests is Apple's limit of running macOS VMs per Mac.
	maxGuests = 2
)

// Machine is what the size of a node depends on.
type Machine struct{ CPU, MemoryGB, DiskGB, FreeGB int }

// shape is one kind of runner and how many of it run at once.
type shape struct {
	label            string
	cpu, memoryGB, n int
}

// size is how much of a Mac its runners get. No VM starts below freeDiskGB. The image
// build asks for 130 GB and leaves 50.
type size struct {
	cpu, memoryGB, freeDiskGB int
	builder, compact          shape
}

// fit leaves two cores and at least 7 GB to macOS, 1 GB of which is the reserve
// without which the daemon starts no VM. The builder takes what one Xcode build can use
// of the rest, but no more than 60% of the memory: a VM starts only while its memory is
// free, and a Mac someone is logged in to rarely has more. The compact shape is the
// smallest that runs a simulator well, so that two fit on a larger Mac.
func fit(m Machine) (size, error) {
	if m.CPU < 8 || m.MemoryGB < 16 {
		return size{}, fmt.Errorf("a Mac with at least 8 cores and 16 GB of memory is required; this one has %d and %d GB", m.CPU, m.MemoryGB)
	}
	s := size{cpu: m.CPU - 2, memoryGB: m.MemoryGB - max(7, m.MemoryGB/8), freeDiskGB: min(40, max(30, m.DiskGB/10))}
	cpu := min(10, s.cpu)
	s.builder = s.shape(builderLabel, cpu, min(2*cpu, s.memoryGB, m.MemoryGB*6/10))
	s.compact = s.shape(compactLabel, 4, 7)
	if s.memoryGB >= 16 {
		s.compact = s.shape(compactLabel, 4, 8)
	}
	return s, nil
}

func (s size) shape(label string, cpu, memoryGB int) shape {
	return shape{label: label, cpu: cpu, memoryGB: memoryGB, n: min(maxGuests, s.cpu/cpu, s.memoryGB/memoryGB)}
}

// nodeConfig is the whole configuration of a Mac that serves one GitHub scope.
func nodeConfig(s size, r record, installation int64, repositories []repository, image, keyPath string) (config.Config, error) {
	type object = map[string]any
	kind, name := config.ScopeRepository, "github"
	if r.organization() {
		kind = config.ScopeOrganization
	}
	var targets []object
	var slugs []string
	for _, repository := range repositories {
		targets = append(targets, object{"type": "repo", "slug": repository.FullName, "maxActive": maxGuests})
		slugs = append(slugs, repository.FullName)
	}
	var scaleSets []object
	profile := func(p shape) object {
		scaleSets = append(scaleSets, object{"profile": r.own(p.label), "name": r.scaleSet(p.label), "maxCapacity": p.n,
			"labels": []string{"self-hosted", p.label}})
		return object{"id": r.own(p.label), "label": p.label, "cpu": p.cpu, "memoryMb": p.memoryGB * 1024, "maxActive": p.n}
	}
	burst := object{
		"enabled": true, "admissionPolicy": config.MacOSAdmissionShared, "baseVm": image, "vmPrefix": "gha-macos",
		"rootDiskOptions": "sync=none", "baseImageRunnerVersion": imagebuild.DefaultRunnerVersion,
		"baseImageCapabilities": imagebuild.Capabilities, "builder": profile(s.builder), "compact": profile(s.compact),
	}
	body, _ := json.Marshal(object{
		"vmPrefix": "gha-linux", "pollSeconds": 20, "linuxReservationAgeSeconds": 300,
		// The three settings named after Linux bound macOS guests too (ADR 0012).
		"maxLinuxWhenMacosIdle": maxGuests, "maxLinuxCpu": s.cpu, "maxLinuxMemoryMb": s.memoryGB * 1024,
		"hostBudget": object{"cpu": s.cpu, "memoryMb": s.memoryGB * 1024},
		// The other measure takes the file cache for memory in use.
		"pressureMemoryAccounting": true,
		"minFreeDiskGb":            s.freeDiskGB, "maxLoadAverage": s.cpu + 2, "macosBurst": burst, "targets": targets,
		"github": object{
			"sessionOwner": r.Node, "canonicalJobInventory": true,
			"app":           object{"clientId": r.ClientID, "privateKeyFile": keyPath},
			"installations": []object{{"name": name, "installationId": installation}},
			"scopes": []object{{"name": name, "kind": kind, "configUrl": "https://github.com/" + r.Scope,
				"installation": name, "targets": slugs, "scaleSets": scaleSets}},
		},
	}) // strings and numbers always encode
	cfg, err := config.Decode(bytes.NewReader(body))
	if err != nil {
		return config.Config{}, err
	}
	return cfg, cfg.ValidateAuthority()
}
