// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"

	sdkK8s "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// edgeResources is a parent stack whose edge lives in staging. production reuses it
// through placeholders, and also declares a Caddy and a cluster of its own.
func edgeResources() api.PerStackResourcesDescriptor {
	return api.PerStackResourcesDescriptor{Resources: map[string]api.PerEnvResourcesDescriptor{
		"staging": {Resources: map[string]api.ResourceDescriptor{
			"edge":    {Type: "kubernetes-caddy"},
			"cluster": {Type: "k3s-cluster"},
			"renamed": {Type: "kubernetes-caddy", Name: "edge-ru"},
		}},
		"production": {Resources: map[string]api.ResourceDescriptor{
			"edge":        {Inherit: api.Inherit{Inherit: "staging"}},
			"cluster":     {Inherit: api.Inherit{Inherit: "staging"}},
			"renamed":     {Inherit: api.Inherit{Inherit: "staging"}},
			"own-edge":    {Type: "kubernetes-caddy"},
			"own-cluster": {Type: "k3s-cluster"},
		}},
	}}
}

func edgeInput(caddy, cluster string) *k8s.KubeRunInput {
	in := &k8s.KubeRunInput{}
	if caddy != "" {
		in.CaddyResource = lo.ToPtr(caddy)
	}
	in.IngressClusterResource = cluster
	return in
}

func TestResolveParentEdge(t *testing.T) {
	RegisterTestingT(t)

	for name, tc := range map[string]struct {
		stackEnv, parentEnv string
		caddy, cluster      string
		want                KubeRunOpts
	}{
		"inherited caddy and cluster": {"production", "production", "edge", "cluster", KubeRunOpts{
			CaddyCluster: "edge--staging", CaddyOwnerEnv: "staging",
			IngressIPExport: "cluster--staging-ingress-ip", IngressIPsExport: "cluster--staging-ingress-ips",
		}},
		"directly declared caddy and cluster": {"production", "production", "own-edge", "own-cluster", KubeRunOpts{
			CaddyCluster: "own-edge--production", CaddyOwnerEnv: "production",
			IngressIPExport: "own-cluster--production-ingress-ip", IngressIPsExport: "own-cluster--production-ingress-ips",
		}},
		"caddy without a cluster leaves the address lookup alone": {"production", "production", "own-edge", "", KubeRunOpts{
			CaddyCluster: "own-edge--production", CaddyOwnerEnv: "production",
		}},
		"custom stack": {"preview", "staging", "edge", "cluster", KubeRunOpts{
			CaddyCluster: "edge--staging", CaddyOwnerEnv: "staging",
			IngressIPExport: "cluster--staging-ingress-ip", IngressIPsExport: "cluster--staging-ingress-ips",
		}},
		"custom stack of an env that inherits": {"preview", "production", "edge", "", KubeRunOpts{
			CaddyCluster: "edge--staging", CaddyOwnerEnv: "staging",
		}},
		"no parent env falls back to the stack's own": {"staging", "", "edge", "", KubeRunOpts{
			CaddyCluster: "edge--staging", CaddyOwnerEnv: "staging",
		}},
		"resource with its own name, by key": {"production", "production", "renamed", "", KubeRunOpts{
			CaddyCluster: "edge-ru--staging", CaddyOwnerEnv: "staging",
		}},
		"resource with its own name, by that name": {"staging", "staging", "edge-ru", "", KubeRunOpts{
			CaddyCluster: "edge-ru--staging", CaddyOwnerEnv: "staging",
		}},
		"neither named": {"production", "production", "", "", KubeRunOpts{}},
	} {
		t.Run(name, func(t *testing.T) {
			RegisterTestingT(t)
			opts, err := resolveParentEdge(edgeResources(),
				api.ResourceInput{StackParams: &api.StackParams{Environment: tc.stackEnv}},
				pApi.ProvisionParams{ParentStack: &pApi.ParentInfo{ParentEnv: tc.parentEnv}},
				edgeInput(tc.caddy, tc.cluster))
			Expect(err).ToNot(HaveOccurred())
			Expect(opts).To(Equal(tc.want))
		})
	}
}

func TestResolveParentEdge_RefusesAnUndeclaredResource(t *testing.T) {
	RegisterTestingT(t)

	input := api.ResourceInput{StackParams: &api.StackParams{Environment: "staging"}}
	params := pApi.ProvisionParams{ParentStack: &pApi.ParentInfo{ParentEnv: "staging"}}

	// Declared, but in another env: staging does not get production's by accident.
	_, err := resolveParentEdge(edgeResources(), input, params, edgeInput("own-edge", ""))
	Expect(err).To(MatchError(ContainSubstring("resource \"own-edge\" named by `caddyResource` is not declared in env \"staging\"")))

	_, err = resolveParentEdge(edgeResources(), input, params, edgeInput("edge", "own-cluster"))
	Expect(err).To(MatchError(ContainSubstring("resource \"own-cluster\" named by `ingressClusterResource` is not declared in env \"staging\"")))
}

// A Component of the cluster-owning stack has no parent to resolve against, and must
// not start failing over a name the in-stack path resolves itself.
func TestResolveParentEdge_IsANoOpWithoutAParentStack(t *testing.T) {
	RegisterTestingT(t)

	opts, err := resolveParentEdge(edgeResources(),
		api.ResourceInput{StackParams: &api.StackParams{Environment: "staging"}},
		pApi.ProvisionParams{}, edgeInput("missing", "missing"))
	Expect(err).ToNot(HaveOccurred())
	Expect(opts).To(Equal(KubeRunOpts{}))
}

// parentExportMocks answers a StackReference with the given exports of the parent stack.
type parentExportMocks struct {
	*simpleContainerMocks
	exports map[string]string
}

func (m *parentExportMocks) NewResource(args sdk.MockResourceArgs) (string, resource.PropertyMap, error) {
	if args.TypeToken != "pulumi:pulumi:StackReference" {
		return m.simpleContainerMocks.NewResource(args)
	}
	outs := resource.PropertyMap{}
	for k, v := range m.exports {
		outs[resource.PropertyKey(k)] = resource.NewStringProperty(v)
	}
	return args.Name, resource.PropertyMap{
		"name":    args.Inputs["name"],
		"outputs": resource.NewObjectProperty(outs),
	}, nil
}

// recordingRegistrar keeps the records it was asked for. Only NewRecord is reachable
// from KubeRun; the embedded nil interface makes any other call a loud failure.
type recordingRegistrar struct {
	pApi.Registrar
	records []api.DnsRecord
}

func (r *recordingRegistrar) NewRecord(_ *sdk.Context, rec api.DnsRecord) (*api.ResourceOutput, error) {
	r.records = append(r.records, rec)
	return &api.ResourceOutput{}, nil
}

type kubeRunResult struct {
	records []string
	patched []string
	err     error
}

// runKubeRun deploys one stack through KubeRun against a parent stack with the given
// exports, and reports the A records it asked for and the Deployments it patched.
func runKubeRun(stackEnv, parentEnv, caddy, cluster string, exports map[string]string) kubeRunResult {
	var (
		mu  sync.Mutex
		res kubeRunResult
	)
	kubeApi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			mu.Lock()
			res.patched = append(res.patched, strings.TrimPrefix(r.URL.Path, "/apis/apps/v1/namespaces/"))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"Deployment","apiVersion":"apps/v1"}`))
	}))
	defer kubeApi.Close()

	container := k8s.CloudRunContainer{
		Name:     "app",
		Image:    api.ContainerImage{Name: "registry.example.com/app:1"},
		Ports:    k8s.ContainerPorts(8080),
		MainPort: lo.ToPtr(8080),
	}
	in := edgeInput(caddy, cluster)
	in.DockerRegistryURL = lo.ToPtr("registry.example.com")
	in.Kubeconfig = fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: %q}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
users: [{name: u, user: {token: t}}]
current-context: c
`, kubeApi.URL)
	in.Deployment = k8s.DeploymentConfig{
		StackConfig:      &api.StackConfigCompose{Domain: "app.example.com", DomainProxied: lo.ToPtr(false)},
		Containers:       []k8s.CloudRunContainer{container},
		IngressContainer: &container,
	}

	registrar := &recordingRegistrar{}
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		provider, err := sdkK8s.NewProvider(ctx, "kube", &sdkK8s.ProviderArgs{})
		if err != nil {
			return err
		}
		_, res.err = KubeRun(ctx,
			api.Stack{Name: "app", Server: api.ServerDescriptor{Resources: edgeResources()}},
			api.ResourceInput{
				Descriptor: &api.ResourceDescriptor{
					Type: k8s.TemplateTypeKubernetesCloudrun, Name: "app", Config: api.Config{Config: in},
				},
				StackParams: &api.StackParams{StackName: "app", Environment: stackEnv},
			},
			pApi.ProvisionParams{
				Log: logger.New(), Provider: provider, Registrar: registrar,
				ComputeContext: pApi.NewComputeContextCollector(ctx.Context(), logger.New(), "app", stackEnv),
				ParentStack: &pApi.ParentInfo{
					StackName: "infra", ParentEnv: parentEnv, StackEnv: stackEnv, FullReference: "org/proj/infra",
				},
			})
		return nil
	}, sdk.WithMocks("project", "stack", &parentExportMocks{NewSimpleContainerMocks(), exports}))
	Expect(err).ToNot(HaveOccurred())

	res.records = lo.Map(registrar.records, func(r api.DnsRecord, _ int) string { return r.Value })
	res.patched = lo.Uniq(res.patched)
	return res
}

// The whole path a client stack depends on: the config read from the env that owns the
// Caddy, one A record per node of the cluster that fronts it, and the reload aimed at
// the Deployment that exists.
func TestKubeRun_ParentEdge(t *testing.T) {
	RegisterTestingT(t)

	exports := map[string]string{
		"edge--staging-caddy-config":         `{}`,
		"edge--staging-ingress-ip":           "198.51.100.1",
		"cluster--staging-ingress-ip":        "203.0.113.10",
		"cluster--staging-ingress-ips":       "203.0.113.10,203.0.113.11,203.0.113.12",
		"own-edge--production-caddy-config":  `{}`,
		"own-edge--production-ingress-ip":    "198.51.100.2",
		"own-cluster--production-ingress-ip": "203.0.113.20",
		"edge-ru--staging-caddy-config":      `{"deploymentName":"edge-ru-staging","namespace":"caddy-ru"}`,
		"edge-ru--staging-ingress-ip":        "198.51.100.3",
	}
	fleet := []string{"203.0.113.10", "203.0.113.11", "203.0.113.12"}

	for name, tc := range map[string]struct {
		stackEnv, parentEnv string
		caddy, cluster      string
		records             []string
		patched             string
	}{
		"inherited caddy and cluster":    {"production", "production", "edge", "cluster", fleet, "caddy/deployments/caddy-staging"},
		"inherited caddy, no cluster":    {"production", "production", "edge", "", []string{"198.51.100.1"}, "caddy/deployments/caddy-staging"},
		"own caddy, no cluster":          {"production", "production", "own-edge", "", []string{"198.51.100.2"}, "caddy/deployments/caddy-production"},
		"own caddy, one-address cluster": {"production", "production", "own-edge", "own-cluster", []string{"203.0.113.20"}, "caddy/deployments/caddy-production"},
		"custom stack":                   {"preview", "staging", "edge", "", []string{"198.51.100.1"}, "caddy/deployments/caddy-staging"},
		"exported deployment name wins":  {"production", "production", "renamed", "", []string{"198.51.100.3"}, "caddy-ru/deployments/edge-ru-staging"},
	} {
		t.Run(name, func(t *testing.T) {
			RegisterTestingT(t)
			res := runKubeRun(tc.stackEnv, tc.parentEnv, tc.caddy, tc.cluster, exports)
			Expect(res.err).ToNot(HaveOccurred())
			Expect(res.records).To(Equal(tc.records))
			Expect(res.patched).To(Equal([]string{tc.patched}))
		})
	}
}

func TestKubeRun_ParentEdgeFailures(t *testing.T) {
	RegisterTestingT(t)

	caddyOnly := map[string]string{"edge--staging-caddy-config": `{}`}

	for name, tc := range map[string]struct {
		caddy, cluster string
		exports        map[string]string
		want           string
	}{
		"undeclared caddy":           {"nope", "", caddyOnly, "resource \"nope\" named by `caddyResource` is not declared"},
		"undeclared cluster":         {"edge", "nope", caddyOnly, "resource \"nope\" named by `ingressClusterResource` is not declared"},
		"caddy not provisioned":      {"edge", "cluster", nil, "edge--staging-caddy-config"},
		"cluster without an address": {"edge", "cluster", caddyOnly, "cluster \"cluster\" named by `ingressClusterResource` has no ingress address"},
	} {
		t.Run(name, func(t *testing.T) {
			RegisterTestingT(t)
			res := runKubeRun("production", "production", tc.caddy, tc.cluster, tc.exports)
			Expect(res.err).To(MatchError(ContainSubstring(tc.want)))
			Expect(res.records).To(BeEmpty(), "a refused deploy must not leave a DNS record behind")
			Expect(res.patched).To(BeEmpty())
		})
	}
}
