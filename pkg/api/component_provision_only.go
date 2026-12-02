// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package api

import (
	"sync"

	"github.com/samber/lo"
)

// componentProvisionOnlyFields holds, per resource type, the top-level config
// keys a plugin advertised (SchemaResponse.component_provision_only_fields) as
// read by its Provision only, never by its ComputeProcess.
var (
	componentProvisionOnlyMu     sync.RWMutex
	componentProvisionOnlyFields = map[string]map[string]struct{}{}
)

func RegisterComponentProvisionOnlyFields(resourceType string, fields []string) {
	if resourceType == "" || len(fields) == 0 {
		return
	}
	componentProvisionOnlyMu.Lock()
	defer componentProvisionOnlyMu.Unlock()
	set := componentProvisionOnlyFields[resourceType]
	if set == nil {
		set = map[string]struct{}{}
		componentProvisionOnlyFields[resourceType] = set
	}
	for _, f := range fields {
		if f != "" {
			set[f] = struct{}{}
		}
	}
}

func UnregisterComponentProvisionOnlyFields(resourceType string) {
	componentProvisionOnlyMu.Lock()
	defer componentProvisionOnlyMu.Unlock()
	delete(componentProvisionOnlyFields, resourceType)
}

func ComponentProvisionOnlyFields(resourceType string) []string {
	componentProvisionOnlyMu.RLock()
	defer componentProvisionOnlyMu.RUnlock()
	return lo.Keys(componentProvisionOnlyFields[resourceType])
}

// ConsumerView returns res as a consumer of it sees it: a plugin-owned config
// without the keys its plugin declared provision-only. res itself is untouched.
func ConsumerView(res ResourceDescriptor) ResourceDescriptor {
	cfg, ok := res.Config.Config.(*PluginFieldConfig)
	if !ok || cfg == nil {
		return res
	}
	fields := ComponentProvisionOnlyFields(res.Type)
	if len(fields) == 0 {
		return res
	}
	stripped := *cfg
	stripped.Raw = lo.OmitByKeys(cfg.Raw, fields)
	res.Config.Config = &stripped
	return res
}
