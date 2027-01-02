// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

//go:build integration

package pulumi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	scfs "github.com/simple-container-com/api/pkg/clouds/fs"
)

const testKeyURLType = "test-key-url"

// testKeyURL is a secrets provider that names an existing key, like a cloud KMS key.
type testKeyURL struct{ url string }

func (testKeyURL) CredentialsValue() string { return "n/a" }
func (testKeyURL) ProjectIdValue() string   { return "n/a" }
func (testKeyURL) ProviderType() string     { return testKeyURLType }
func (testKeyURL) IsProvisionEnabled() bool { return false }
func (k testKeyURL) KeyUrl() string         { return k.url }

const (
	testKeyA = "hashivault://key-a"
	testKeyB = "hashivault://key-b"
)

// startKeyService serves the two calls the engine makes to a Vault transit
// key. A ciphertext names the key it was made with, and only that key opens it.
func startKeyService(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		action, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/transit/"), "/")
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		prefix := "vault:v1:" + key + ":"
		data := map[string]string{}
		switch {
		case action == "encrypt":
			data["ciphertext"] = prefix + body["plaintext"]
		case action == "decrypt" && strings.HasPrefix(body["ciphertext"], prefix):
			data["plaintext"] = strings.TrimPrefix(body["ciphertext"], prefix)
		default:
			http.Error(w, `{"errors":["not made with this key"]}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	for _, name := range []string{"VAULT_SERVER_URL", "VAULT_ADDR"} {
		t.Setenv(name, srv.URL)
	}
	for _, name := range []string{"VAULT_SERVER_TOKEN", "VAULT_TOKEN"} {
		t.Setenv(name, "test")
	}
}

// stateFiles maps every file of a file backend to the hash of its content.
// Locks are left out: they come and go with each run.
func stateFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	Expect(filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || strings.Contains(rel, "locks"+string(filepath.Separator)) {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		files[rel] = hex.EncodeToString(sum[:])
		return nil
	})).To(Succeed())
	return files
}

type readKeepsStateEnv struct {
	ctx   context.Context
	state string
	cfg   *api.ConfigFile
}

func newReadKeepsStateEnv(t *testing.T) readKeepsStateEnv {
	t.Helper()
	if _, err := exec.LookPath("pulumi"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("needs the pulumi CLI")
		}
		t.Skip("needs the pulumi CLI")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	state := t.TempDir()
	t.Setenv("PULUMI_HOME", t.TempDir())
	t.Setenv("PULUMI_BACKEND_URL", "file://"+state)
	t.Setenv("PULUMI_SKIP_UPDATE_CHECK", "true")
	// The provisioner sets the passphrase itself. Registered here so that the
	// value is restored when the test ends.
	t.Setenv("PULUMI_CONFIG_PASSPHRASE", "")
	Expect(os.Unsetenv("PULUMI_CONFIG_PASSPHRASE")).To(Succeed())
	startKeyService(t)
	return readKeepsStateEnv{ctx: ctx, state: state, cfg: &api.ConfigFile{ProjectName: "proj"}}
}

func (e readKeepsStateEnv) stack(secrets api.SecretsProviderConfig) api.Stack {
	return api.Stack{Name: "app", Server: api.ServerDescriptor{Provisioner: api.ProvisionerDescriptor{
		Type: ProvisionerTypePulumi,
		Config: api.Config{Config: &ProvisionerConfig{
			StateStorage:    StateStorageConfig{Type: scfs.StateStorageTypeFileSystem, Config: api.Config{Config: &scfs.FileSystemStateStorage{Path: e.state}}},
			SecretsProvider: SecretsProviderConfig{Type: secrets.ProviderType(), Config: api.Config{Config: secrets}},
		}},
	}}}
}

// open is what every sc command does first: a new provisioner logs in and
// finds the stack, creating it when it does not exist.
func (e readKeepsStateEnv) open(secrets api.SecretsProviderConfig) *pulumi {
	p := testProvisioner()
	Expect(p.createStackIfNotExists(e.ctx, e.cfg, e.stack(secrets))).To(Succeed())
	return p
}

func secretOutputProgram(pctx *sdk.Context) error {
	pctx.Export("token", sdk.ToSecret(sdk.String("s3cret")))
	return nil
}

func (e readKeepsStateEnv) deploy(secrets api.SecretsProviderConfig) {
	p := e.open(secrets)
	src, err := p.prepareStackForOperations(e.ctx, p.stackRef, e.cfg, secretOutputProgram)
	Expect(err).NotTo(HaveOccurred())
	_, err = src.Up(e.ctx)
	Expect(err).NotTo(HaveOccurred())
}

func (e readKeepsStateEnv) preview(secrets api.SecretsProviderConfig) {
	p := e.open(secrets)
	src, err := p.prepareStackForReading(e.ctx, p.stackRef, e.cfg, secretOutputProgram)
	Expect(err).NotTo(HaveOccurred())
	_, err = src.Preview(e.ctx)
	Expect(err).NotTo(HaveOccurred())
}

func (e readKeepsStateEnv) token(secrets api.SecretsProviderConfig) any {
	p := e.open(secrets)
	src, err := p.prepareStackForReading(e.ctx, p.stackRef, e.cfg, nil)
	Expect(err).NotTo(HaveOccurred())
	out, err := src.Outputs(e.ctx)
	Expect(err).NotTo(HaveOccurred())
	Expect(out["token"].Secret).To(BeTrue())
	return out["token"].Value
}

// A preview and a read of the outputs decrypt the state with the provider it
// was saved with and leave every file of the backend as it was. The writing
// path saves the state again on every run, which is why reads must not use it.
func TestEngineReadsKeepTheState(t *testing.T) {
	for name, secrets := range map[string]api.SecretsProviderConfig{
		"passphrase":  &scfs.PassphraseSecretsProvider{PassPhrase: "correct horse"},
		"key service": testKeyURL{url: testKeyA},
	} {
		t.Run(name, func(t *testing.T) {
			RegisterTestingT(t)
			e := newReadKeepsStateEnv(t)
			e.deploy(secrets)
			before := stateFiles(t, e.state)
			Expect(before).NotTo(BeEmpty())

			e.preview(secrets)
			Expect(stateFiles(t, e.state)).To(Equal(before), "the preview changed the state")

			Expect(e.token(secrets)).To(Equal("s3cret"))
			Expect(stateFiles(t, e.state)).To(Equal(before), "reading the outputs changed the state")

			p := e.open(secrets)
			_, err := p.prepareStackForOperations(e.ctx, p.stackRef, e.cfg, secretOutputProgram)
			Expect(err).NotTo(HaveOccurred())
			Expect(stateFiles(t, e.state)).NotTo(Equal(before), "the writing path no longer saves the state, so this test no longer tells the two apart")
		})
	}
}

// When the configuration names another key than the state is encrypted with,
// a read still works and still changes nothing: it uses the key of the state.
// The next deploy moves the stack to the configured key.
func TestEngineReadUsesTheKeyOfTheStateWhenTheConfigurationDiffers(t *testing.T) {
	RegisterTestingT(t)
	e := newReadKeepsStateEnv(t)
	e.deploy(testKeyURL{url: testKeyA})
	before := stateFiles(t, e.state)

	e.preview(testKeyURL{url: testKeyB})
	Expect(e.token(testKeyURL{url: testKeyB})).To(Equal("s3cret"))
	Expect(stateFiles(t, e.state)).To(Equal(before))

	e.deploy(testKeyURL{url: testKeyB})
	checkpoint, err := os.ReadFile(filepath.Join(e.state, ".pulumi", "stacks", "proj", "app.json"))
	Expect(err).NotTo(HaveOccurred())
	Expect(string(checkpoint)).To(ContainSubstring(testKeyB))
	Expect(string(checkpoint)).NotTo(ContainSubstring(testKeyA))
	Expect(e.token(testKeyURL{url: testKeyB})).To(Equal("s3cret"))
}

// A stack that was created but never deployed has no secrets provider in its
// state. A preview of it works with the configured one and saves nothing.
func TestEnginePreviewOfANewStackSavesNothing(t *testing.T) {
	for name, secrets := range map[string]api.SecretsProviderConfig{
		"passphrase":  &scfs.PassphraseSecretsProvider{PassPhrase: "correct horse"},
		"key service": testKeyURL{url: testKeyA},
	} {
		t.Run(name, func(t *testing.T) {
			RegisterTestingT(t)
			e := newReadKeepsStateEnv(t)
			e.open(secrets)
			before := stateFiles(t, e.state)
			Expect(before).NotTo(BeEmpty())

			e.preview(secrets)
			Expect(stateFiles(t, e.state)).To(Equal(before))
		})
	}
}
