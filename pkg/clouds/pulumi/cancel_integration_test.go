// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

//go:build integration

package pulumi

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/fs"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

const testKeyType = "test-key"

// testKey is a secrets provider that has to be provisioned, like a cloud KMS key.
type testKey struct{}

func (testKey) CredentialsValue() string { return "n/a" }
func (testKey) ProjectIdValue() string   { return "n/a" }
func (testKey) ProviderType() string     { return testKeyType }
func (testKey) IsProvisionEnabled() bool { return true }
func (testKey) KeyUrl() string           { return "" }

// A deploy gives every environment the secrets provider of the base stack, so the
// child has none of its own. Cancel must use the same one and release the lock: a
// job that may deploy usually may not create keys.
func TestEngineCancelUsesTheSecretsProviderOfTheBaseStack(t *testing.T) {
	RegisterTestingT(t)
	if _, err := exec.LookPath("pulumi"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("needs the pulumi CLI")
		}
		t.Skip("needs the pulumi CLI")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	state := t.TempDir()
	t.Setenv("PULUMI_HOME", t.TempDir())
	t.Setenv("PULUMI_BACKEND_URL", "file://"+state)
	t.Setenv("PULUMI_SKIP_UPDATE_CHECK", "true")

	var provisioned []string
	oldProvision, oldPlugin := pApi.ProvisionFuncByType, pApi.PluginResourceTypes
	t.Cleanup(func() { pApi.ProvisionFuncByType, pApi.PluginResourceTypes = oldProvision, oldPlugin })
	pApi.PluginResourceTypes = lo.Assign(oldPlugin)
	pApi.PluginResourceTypes[testKeyType] = lo.Empty[struct{}]()
	pApi.ProvisionFuncByType = lo.Assign(oldProvision, map[string]pApi.ProvisionFunc{
		testKeyType: func(pctx *sdk.Context, stack api.Stack, in api.ResourceInput, _ pApi.ProvisionParams) (*api.ResourceOutput, error) {
			if !pctx.DryRun() {
				provisioned = append(provisioned, stack.Name)
			}
			pctx.Export(in.Descriptor.Name, sdk.String("base64key://smGbjm71Nxd1Ig5FS0wj9SlbzAIrnolCz9bQQ6uAhl4="))
			return &api.ResourceOutput{}, nil
		},
	})

	stack := api.Stack{Name: "app", Server: api.ServerDescriptor{Provisioner: api.ProvisionerDescriptor{
		Type: ProvisionerTypePulumi,
		Config: api.Config{Config: &ProvisionerConfig{
			StateStorage:    StateStorageConfig{Type: fs.StateStorageTypeFileSystem, Config: api.Config{Config: &fs.FileSystemStateStorage{Path: state}}},
			SecretsProvider: SecretsProviderConfig{Type: testKeyType, Config: api.Config{Config: testKey{}}},
		}},
	}}}
	cfg := &api.ConfigFile{ProjectName: "proj"}
	params := api.StackParams{StackName: "app", Environment: "staging"}

	_, err := testProvisioner().initChildStackForDeploy(ctx, cfg, stack, api.DeployParams{StackParams: params})
	Expect(err).NotTo(HaveOccurred())
	Expect(provisioned).To(Equal([]string{"app"}), "the deploy side of this test no longer shares the base stack's provider")

	lock := filepath.Join(state, ".pulumi", "locks", "organization", "proj", "app--staging", "11111111-1111-4111-8111-111111111111.json")
	Expect(os.MkdirAll(filepath.Dir(lock), 0o755)).To(Succeed())
	Expect(os.WriteFile(lock, []byte(`{"pid":1,"username":"ci","hostname":"gone","timestamp":"2027-01-01T00:00:00Z"}`), 0o600)).To(Succeed())

	Expect(testProvisioner().CancelStack(ctx, cfg, stack, params)).To(Succeed())
	Expect(provisioned).To(Equal([]string{"app"}), "cancel provisioned a secrets provider")
	Expect(lock).NotTo(BeAnExistingFile())
}
