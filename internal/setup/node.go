package setup

import (
	"bytes"
	"encoding/json"
	"maps"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/config"
)

// profile is a shape as this node's configuration states it.
func (r record) profile(p shape) map[string]any {
	return map[string]any{"id": r.own(p.label), "label": p.label, "cpu": p.cpu, "memoryMb": p.memoryGB * 1024, "maxActive": p.n}
}

// nodeConfig is the whole configuration of a machine that serves one GitHub scope.
func nodeConfig(p platform, s size, r record, installation int64, repositories []repository, keyPath string) (config.Config, error) {
	type object = map[string]any
	kind, name := config.ScopeRepository, "github"
	if r.organization() {
		kind = config.ScopeOrganization
	}
	var targets, scaleSets []object
	var slugs []string
	for _, repository := range repositories {
		targets = append(targets, object{"type": "repo", "slug": repository.FullName, "maxActive": s.guests})
		slugs = append(slugs, repository.FullName)
	}
	for _, shape := range s.shapes {
		scaleSets = append(scaleSets, object{"profile": r.own(shape.label), "name": r.scaleSet(shape.label), "maxCapacity": shape.n,
			"labels": []string{"self-hosted", shape.label}})
	}
	node := object{
		"vmPrefix": "gha-linux", "pollSeconds": 20, "linuxReservationAgeSeconds": 300,
		// The three settings named after Linux bound macOS guests too (ADR 0012).
		"maxLinuxWhenMacosIdle": s.guests, "maxLinuxCpu": s.cpu, "maxLinuxMemoryMb": s.memoryGB * 1024,
		"hostBudget":    object{"cpu": s.cpu, "memoryMb": s.memoryGB * 1024},
		"minFreeDiskGb": s.freeDiskGB, "maxLoadAverage": s.loadAverage, "targets": targets,
		"github": object{
			"sessionOwner": r.Node, "canonicalJobInventory": true,
			"app":           object{"clientId": r.ClientID, "privateKeyFile": keyPath},
			"installations": []object{{"name": name, "installationId": installation}},
			"scopes": []object{{"name": name, "kind": kind, "configUrl": "https://github.com/" + r.Scope,
				"installation": name, "targets": slugs, "scaleSets": scaleSets}},
		},
	}
	if len(s.shapes) > 0 {
		maps.Copy(node, p.config(s, r))
	}
	body, _ := json.Marshal(node) // strings and numbers always encode
	cfg, err := config.Decode(bytes.NewReader(body))
	if err != nil {
		return config.Config{}, err
	}
	return cfg, cfg.ValidateAuthority()
}
