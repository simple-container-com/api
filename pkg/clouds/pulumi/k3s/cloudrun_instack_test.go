// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k3s

import (
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	cfgK3s "github.com/simple-container-com/api/pkg/clouds/k3s"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	pulumiKubernetes "github.com/simple-container-com/api/pkg/clouds/pulumi/kubernetes"
)

func inStackInput(caddy, domain string) *cfgK3s.K3sCloudrunInput {
	in := &cfgK3s.K3sCloudrunInput{K3sClusterResource: "cluster"}
	if caddy != "" {
		in.CaddyResource = lo.ToPtr(caddy)
	}
	in.Deployment.StackConfig = &api.StackConfigCompose{Domain: domain}
	return in
}

func runInStackOpts(in *cfgK3s.K3sCloudrunInput, outs pApi.ResourcesOutputs) (pulumiKubernetes.KubeRunOpts, error) {
	var opts pulumiKubernetes.KubeRunOpts
	var optsErr error
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		opts, optsErr = inStackKubeRunOpts(ctx, api.ResourceInput{
			Descriptor:  &api.ResourceDescriptor{Name: "observatory"},
			StackParams: &api.StackParams{StackName: "infra", Environment: "staging"},
		}, pApi.ProvisionParams{Log: logger.New(), ResourceOutputs: outs}, in, sdk.String("apiVersion: v1\n").ToStringOutput())
		return nil
	}, sdk.WithMocks("project", "stack", &clusterMocks{}))
	Expect(err).ToNot(HaveOccurred())
	return opts, optsErr
}

// The chain a Component with a `domain` on a Caddy edge depends on, end to end
// through the real producers: the cluster publishes its node addresses, the Caddy
// its config, and the Component reads both off its siblings because it has no
// parent stack to read the exports of.
func TestInStackKubeRunOpts_ReadsCaddyAndFleetFromSiblings(t *testing.T) {
	RegisterTestingT(t)

	caddyJson, err := json.Marshal(&k8s.CaddyConfig{DeploymentName: lo.ToPtr("caddy-staging"), Namespace: lo.ToPtr("caddy")})
	Expect(err).ToNot(HaveOccurred())
	outs := pApi.ResourcesOutputs{
		"cluster": {Ref: &K3sOutput{IngressIPs: sdk.String("203.0.113.10,203.0.113.11,203.0.113.12").ToStringOutput()}},
		"edge":    {Ref: &pulumiKubernetes.CaddyOutput{Config: sdk.String(string(caddyJson)).ToStringOutput()}},
	}

	opts, err := runInStackOpts(inStackInput("edge", "monitor.example.com"), outs)
	Expect(err).ToNot(HaveOccurred())
	Expect(opts.InStackIngressAddresses).To(Equal([]string{"203.0.113.10", "203.0.113.11", "203.0.113.12"}))
	Expect(opts.InStackCaddyConfig).ToNot(BeNil())
	Expect(lo.FromPtr(opts.InStackCaddyConfig.DeploymentName)).To(Equal("caddy-staging"))
	Expect(opts.InStackKubeconfig).ToNot(BeNil(), "the Caddy patch has no other kubeconfig on this path")
}

// A Component with neither reads neither: it must not start failing because a
// sibling it never names publishes nothing.
func TestInStackKubeRunOpts_ReadsNothingItDoesNotNeed(t *testing.T) {
	RegisterTestingT(t)

	opts, err := runInStackOpts(inStackInput("", ""), pApi.ResourcesOutputs{})
	Expect(err).ToNot(HaveOccurred())
	Expect(opts.InStackCaddyConfig).To(BeNil())
	Expect(opts.InStackIngressAddresses).To(BeEmpty())
}

// A Caddy that is not a resource of this stack is refused with its name, rather than
// deploying a domain no edge serves.
func TestInStackKubeRunOpts_RefusesAnAbsentCaddy(t *testing.T) {
	RegisterTestingT(t)

	_, err := runInStackOpts(inStackInput("edge", ""), pApi.ResourcesOutputs{
		"cluster": {Ref: &K3sOutput{}},
	})
	Expect(err).To(MatchError(ContainSubstring(`caddy config of "edge" for component "observatory"`)))
}
