// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package actions

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/mock"
	"gopkg.in/yaml.v3"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/git"
	"github.com/simple-container-com/api/pkg/api/logger"
	_ "github.com/simple-container-com/api/pkg/clouds/fs"
	_ "github.com/simple-container-com/api/pkg/clouds/pulumi"
	pulumi_mocks "github.com/simple-container-com/api/pkg/clouds/pulumi/mocks"
	"github.com/simple-container-com/api/pkg/provisioner"
)

const cancelParentServer = `schemaVersion: 1.0
provisioner:
  type: pulumi
  config:
    state-storage:
      type: fs
      config:
        path: file:///tmp/unused
    secrets-provider:
      type: passphrase
      config:
        passphrase: unused
`

const cancelClient = `schemaVersion: 1.0
stacks:
  staging:
    type: cloud-compose
    parent: acme/infra
    config: {}
`

// A cancel-stack job starts from a fresh clone of the client repository, where the
// parent stack does not exist yet. The cancel has to fetch it to reach the backend.
func TestCancelStack_ClientWithParentInAnotherRepository(t *testing.T) {
	parent := newParentRepo(t, nil, map[string]string{"server.yaml": cancelParentServer})
	workspace := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = resolved
	}
	// A second client of the same parent: reconciliation covers every stack in the repo.
	for _, stack := range []string{"app", "worker"} {
		mustWrite(t, filepath.Join(workspace, ".sc", "stacks", stack, "client.yaml"), cancelClient)
	}
	if out, err := exec.Command("git", "-C", workspace, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	cfg, err := yaml.Marshal(api.ConfigFile{ProjectName: "myapp", ParentRepository: parent})
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(workspace)
	for name, value := range map[string]string{
		api.ScConfigEnvVariable: string(cfg),
		"GITHUB_ACTIONS":        "",
		"GITHUB_ACTION_TYPE":    "cancel-stack",
		"GITHUB_OUTPUT":         "",
		"STACK_TYPE":            "client",
		"STACK_NAME":            "app",
		"ENVIRONMENT":           "staging",
		"FORCE_CANCEL":          "true",
		"CLEANUP_TIMEOUT":       "60",
	} {
		t.Setenv(name, value)
	}

	backend := &pulumi_mocks.PulumiMock{}
	backend.On("SetPublicKey", mock.Anything).Return()
	backend.On("CancelStack", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	ctx := context.Background()
	repo, err := git.New(git.WithDetectRootDir())
	if err != nil {
		t.Fatal(err)
	}
	prov, err := provisioner.New(provisioner.WithGitRepo(repo), provisioner.WithLogger(logger.New()), provisioner.WithOverrideProvisioner(backend))
	if err != nil {
		t.Fatal(err)
	}
	if err := prov.Init(ctx, api.InitParams{ProjectName: "app", RootDir: workspace, SkipInitialCommit: true, SkipProfileCreation: true, Profile: "staging"}); err != nil {
		t.Fatal(err)
	}

	if err := NewExecutor(prov, logger.New(), repo).CancelStack(ctx); err != nil {
		t.Fatalf("CancelStack: %v", err)
	}
	backend.AssertNumberOfCalls(t, "CancelStack", 1)
	params := backend.Calls[len(backend.Calls)-1].Arguments.Get(3).(api.StackParams)
	if params.StackName != "app" || params.Environment != "staging" {
		t.Errorf("cancelled %s/%s, want app/staging", params.StackName, params.Environment)
	}
}
