// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// componentMergeKubernetesCloudrun is the merge func for SC Components dispatched
// onto a `kubernetes-cloudrun` template. The pass-through default hands KubeRun the
// template's own *k8s.CloudrunTemplate, but KubeRun casts to *k8s.KubeRunInput — the
// template plus the DeploymentConfig naming the containers to run.
func componentMergeKubernetesCloudrun(template api.StackDescriptor, componentResourceName string, cfg *api.ComponentConfig) (*api.ResourceDescriptor, error) {
	tplCfg, ok := template.Config.Config.(*k8s.CloudrunTemplate)
	if !ok {
		return nil, errors.Errorf("component merge: template (type %q) has config %T, want *k8s.CloudrunTemplate", template.Type, template.Config.Config)
	}
	deployment, err := k8s.ComponentDeployment(componentResourceName, cfg)
	if err != nil {
		return nil, err
	}
	return &api.ResourceDescriptor{
		Type: template.Type,
		Name: componentResourceName,
		Config: api.Config{Config: &k8s.KubeRunInput{
			CloudrunTemplate: *tplCfg,
			Deployment:       deployment,
		}},
		Inherit: template.Inherit,
	}, nil
}

func init() {
	pApi.RegisterComponentTemplateMergeFunc(k8s.TemplateTypeKubernetesCloudrun, componentMergeKubernetesCloudrun)
}
