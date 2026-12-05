// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	scPlugin "github.com/simple-container-com/api/pkg/plugin"
	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

const (
	testComponentType = "test-sc-backup"
	testDatabaseType  = "test-mongodb-cluster"
)

func registerTestComponentType(t *testing.T) {
	pApi.RegisterComponentResourceType(testComponentType, nil)
	t.Cleanup(func() { delete(pApi.ComponentResourceTypes, testComponentType) })
}

func secretsTestBundle() *preEnginePluginBundle {
	return &preEnginePluginBundle{
		log: &recordingLogger{},
		schemas: map[string]*scpluginv1.SchemaResponse{
			"backup":  {ResourceTypes: []string{testComponentType}, ComponentResourceTypes: []string{testComponentType}},
			"mongodb": {ResourceTypes: []string{testDatabaseType}},
		},
		secrets: &scPlugin.SecretGrants{},
		logCtx:  context.Background(),
	}
}

func secretsTestStack() api.Stack {
	return api.Stack{
		Name: "app",
		Secrets: api.SecretsDescriptor{Values: map[string]string{
			"sc-backup-project-key--app": "scoped-value",
			"db-password":                "pw",
			"db-x":                       "dbx",
		}},
		Server: api.ServerDescriptor{Resources: api.PerStackResourcesDescriptor{Resources: map[string]api.PerEnvResourcesDescriptor{
			"staging": {Resources: map[string]api.ResourceDescriptor{
				"sc-backup": {Type: testComponentType, Name: "sc-backup"},
				"db":        {Type: testDatabaseType, Name: "db"},
			}},
		}}},
		Client: api.ClientDescriptor{Stacks: map[string]api.StackClientDescriptor{
			"staging": {Config: api.Config{Config: map[string]any{"uses": []any{"sc-backup", "db"}}}},
		}},
	}
}

func resolveAs(b *preEnginePluginBundle, plugin, ref string) (string, codes.Code) {
	resp, err := b.secrets.ResolverFor(plugin, b.warn).ResolveSecret(context.Background(), &scpluginv1.ResolveSecretRequest{SecretRef: ref})
	return resp.GetValue(), status.Code(err)
}

func TestGrantSecrets_ConsumerDeployGrantsUsedComponentsOnly(t *testing.T) {
	RegisterTestingT(t)
	registerTestComponentType(t)
	b := secretsTestBundle()
	stack := secretsTestStack()
	b.grantSecrets(stack, consumerComponents(stack, "staging"))

	v, code := resolveAs(b, "backup", "sc-backup-project-key--app")
	Expect(code).To(Equal(codes.OK))
	Expect(v).To(Equal("scoped-value"))

	_, code = resolveAs(b, "mongodb", "db-password")
	Expect(code).To(Equal(codes.PermissionDenied), "a used non-component resource is not granted at consumer deploy")
	_, code = resolveAs(b, "backup", "db-password")
	Expect(code).To(Equal(codes.PermissionDenied))

	log := b.log.(*recordingLogger)
	Expect(log.lines).To(HaveLen(2))
	for _, l := range log.lines {
		Expect(l.level).To(Equal("WARN"))
		Expect(l.text).ToNot(ContainSubstring("pw"))
	}
}

func TestGrantSecrets_ProvisionGrantsParentResources(t *testing.T) {
	RegisterTestingT(t)
	registerTestComponentType(t)
	b := secretsTestBundle()
	stack := secretsTestStack()
	b.grantSecrets(stack, parentResources(stack))

	v, code := resolveAs(b, "mongodb", "db-password")
	Expect(code).To(Equal(codes.OK))
	Expect(v).To(Equal("pw"))
	_, code = resolveAs(b, "mongodb", "sc-backup-project-key--app")
	Expect(code).To(Equal(codes.PermissionDenied))
}

func TestAddSecretGrants_ReleasedComponent(t *testing.T) {
	RegisterTestingT(t)
	registerTestComponentType(t)
	b := secretsTestBundle()
	stack := secretsTestStack()
	b.grantSecrets(stack, nil)
	_, code := resolveAs(b, "backup", "sc-backup-project-key--app")
	Expect(code).To(Equal(codes.PermissionDenied))

	b.addSecretGrants([]servedResource{{name: "sc-backup", typ: testComponentType}})
	_, code = resolveAs(b, "backup", "sc-backup-project-key--app")
	Expect(code).To(Equal(codes.OK))
}

func TestWarnSecretComponentOutputs(t *testing.T) {
	RegisterTestingT(t)
	registerTestComponentType(t)
	outs := map[string]api.PluginOutputValue{
		"sc-backup-url":         {Value: "https://x"},
		"sc-backup-signing-key": {Value: "k3y", Secret: true},
		"sc-backup-token":       {Value: "t0k", Secret: true},
	}

	log := &recordingLogger{}
	warnSecretComponentOutputs(context.Background(), log, "backup", &api.ResourceDescriptor{Name: "sc-backup", Type: testComponentType}, outs)
	Expect(log.lines).To(HaveLen(2))
	Expect(log.lines[0].level).To(Equal("WARN"))
	Expect(log.lines[0].text).To(ContainSubstring(`"sc-backup-signing-key"`))
	Expect(log.lines[1].text).To(ContainSubstring(`"sc-backup-token"`))
	for _, l := range log.lines {
		Expect(l.text).To(ContainSubstring(`"backup"`))
		Expect(l.text).ToNot(ContainSubstring("k3y"))
		Expect(l.text).ToNot(ContainSubstring("t0k"))
	}

	other := &recordingLogger{}
	warnSecretComponentOutputs(context.Background(), other, "mongodb", &api.ResourceDescriptor{Name: "db", Type: testDatabaseType}, outs)
	Expect(other.lines).To(BeEmpty(), "only Components are warned about")
}
