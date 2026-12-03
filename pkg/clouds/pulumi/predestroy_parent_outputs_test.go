// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/pulumi/pulumi/pkg/v3/backend/diy"
	"github.com/pulumi/pulumi/pkg/v3/secrets/passphrase"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"
	"github.com/pulumi/pulumi/sdk/v3/go/common/util/cmdutil"
	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// A child destroy runs logged in to the client's project, while the parent
// stack lives in the server's project. The parent outputs must still resolve.
func TestReadStackOutputs_ParentInAnotherProject(t *testing.T) {
	RegisterTestingT(t)
	ctx := context.Background()
	const phrase = "test-pass-phrase"
	t.Setenv(pApi.ConfigPassphraseEnvVar, phrase)
	url := "file://" + t.TempDir()

	server, err := diy.Login(ctx, cmdutil.Diag(), url, &workspace.Project{Name: "infra-proj"})
	Expect(err).ToNot(HaveOccurred())
	ref, err := server.ParseStackReference("organization/infra-proj/infra")
	Expect(err).ToNot(HaveOccurred())
	parent, err := server.CreateStack(ctx, ref, "", nil, nil)
	Expect(err).ToNot(HaveOccurred())

	_, sm, err := passphrase.NewPassphraseSecretsManager(phrase)
	Expect(err).ToNot(HaveOccurred())
	ct, err := sm.Encrypter().EncryptValue(ctx, `"tenant-key"`)
	Expect(err).ToNot(HaveOccurred())
	deployment, err := json.Marshal(map[string]any{
		"manifest":          map[string]any{"time": "2026-01-01T00:00:00Z", "magic": "", "version": ""},
		"secrets_providers": map[string]any{"type": passphrase.Type, "state": sm.State()},
		"resources": []any{map[string]any{
			"urn":    "urn:pulumi:infra::infra-proj::pulumi:pulumi:Stack::infra-proj-infra",
			"custom": false,
			"type":   "pulumi:pulumi:Stack",
			"outputs": map[string]any{
				"my-comp-service-url": "https://comp.example",
				"my-comp-signing-key": map[string]any{
					"4dabf18193072939515e22adb298388d": "1b47061264138c4ac30d75fd1eb44270",
					"ciphertext":                       ct,
				},
			},
		}},
	})
	Expect(err).ToNot(HaveOccurred())
	Expect(server.ImportDeployment(ctx, parent, &apitype.UntypedDeployment{Version: 3, Deployment: deployment})).To(Succeed())

	client, err := diy.Login(ctx, cmdutil.Diag(), url, &workspace.Project{Name: "client-proj"})
	Expect(err).ToNot(HaveOccurred())
	p := &pulumi{
		logger:                    logger.New(),
		backend:                   client,
		provisionerCfg:            &ProvisionerConfig{Organization: "organization"},
		configFile:                &api.ConfigFile{ProjectName: "client-proj"},
		secretsProviderPassphrase: phrase,
	}

	var gotRef string
	pApi.RegisterPluginType(pdCompType)
	t.Cleanup(func() { delete(pApi.PluginResourceTypes, pdCompType) })
	stack := pdConsumerStack()
	desc := stack.Client.Stacks["staging"]
	desc.ParentStack = "infra-proj/infra"
	stack.Client.Stacks["staging"] = desc
	pdc := p.childPreDestroyContext(ctx, stack,
		api.DestroyParams{StackParams: api.StackParams{StackName: "app", Environment: "staging"}}, false,
		func(fullRef string) (auto.OutputMap, error) {
			gotRef = fullRef
			return p.readStackOutputs(ctx, fullRef)
		})

	Expect(gotRef).To(Equal("organization/infra-proj/infra"), "the parent's own project, not the client's")
	Expect(pdc.UsedResources).To(HaveLen(1))
	outs := pdc.UsedResources[0].ParentOutputs
	Expect(outs).To(HaveKeyWithValue("my-comp-service-url", auto.OutputValue{Value: "https://comp.example"}))
	Expect(outs).To(HaveKeyWithValue("my-comp-signing-key", auto.OutputValue{Value: "tenant-key", Secret: true}))
}

func TestReadStackOutputs_MissingStackErrors(t *testing.T) {
	RegisterTestingT(t)
	ctx := context.Background()
	b, err := diy.Login(ctx, cmdutil.Diag(), "file://"+t.TempDir(), &workspace.Project{Name: "client-proj"})
	Expect(err).ToNot(HaveOccurred())
	_, err = (&pulumi{backend: b}).readStackOutputs(ctx, "organization/infra-proj/infra")
	Expect(err).To(MatchError(ContainSubstring("has no state")))
}
