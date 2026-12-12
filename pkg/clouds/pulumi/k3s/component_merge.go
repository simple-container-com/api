// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k3s

import (
	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
	cfgK3s "github.com/simple-container-com/api/pkg/clouds/k3s"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// componentMergeK3sCloudrun is the merge func for SC Components dispatched onto a
// `k3s-cloudrun` template. It builds what ToK3sCloudrunConfig builds for a client
// stack — a *K3sCloudrunInput — from the component's config instead of a compose
// file. The kubeconfig stays empty: K3sCloudrun reads it from the parent stack.
func componentMergeK3sCloudrun(template api.StackDescriptor, componentResourceName string, cfg *api.ComponentConfig) (*api.ResourceDescriptor, error) {
	tplCfg, ok := template.Config.Config.(*cfgK3s.K3sCloudrunTemplate)
	if !ok {
		return nil, errors.Errorf("component merge: template (type %q) has config %T, want *k3s.K3sCloudrunTemplate", template.Type, template.Config.Config)
	}
	deployment, err := k8s.ComponentDeployment(componentResourceName, cfg)
	if err != nil {
		return nil, err
	}
	return &api.ResourceDescriptor{
		Type: template.Type,
		Name: componentResourceName,
		Config: api.Config{Config: &cfgK3s.K3sCloudrunInput{
			KubeRunInput: k8s.KubeRunInput{
				CloudrunTemplate: k8s.CloudrunTemplate{
					RegistryCredentials: tplCfg.RegistryCredentials,
					CaddyResource:       tplCfg.CaddyResource,
					TlsConfig:           tplCfg.TlsConfig,
				},
				Deployment: deployment,
			},
			K3sClusterResource: tplCfg.K3sClusterResource,
			RegistryResource:   tplCfg.RegistryResource,
		}},
		Inherit: template.Inherit,
	}, nil
}

func init() {
	pApi.RegisterComponentTemplateMergeFunc(cfgK3s.TemplateTypeK3sCloudrun, componentMergeK3sCloudrun)
}
