// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	hclog "github.com/hashicorp/go-hclog"
	. "github.com/onsi/gomega"

	plugin "github.com/simple-container-com/api/pkg/plugin"
	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

// A spawned plugin's SCCore endpoint serves ResolveSecret with the resolver
// bound to that plugin in ClientConfig.
func TestSpawnedPlugin_ResolveSecretIsWired(t *testing.T) {
	RegisterTestingT(t)
	binPath := filepath.Join(t.TempDir(), "echo-plugin")
	wd, err := os.Getwd()
	Expect(err).ToNot(HaveOccurred())
	build := exec.Command("go", "build", "-buildvcs=false", "-o", binPath, filepath.Join(wd, "testdata", "echo-plugin"))
	build.Env = append(os.Environ(), "GOFLAGS=")
	out, err := build.CombinedOutput()
	Expect(err).ToNot(HaveOccurred(), "build failed: %s", string(out))

	grants := &plugin.SecretGrants{}
	grants.Set(func(name string) (string, bool) {
		return map[string]string{"echo-res-key": "k"}[name], name == "echo-res-key"
	}, map[string][]string{"echo": {"echo-res"}})

	cli, err := plugin.NewClient(plugin.ClientConfig{
		Path:    binPath,
		Managed: true,
		Logger:  hclog.New(&hclog.LoggerOptions{Name: "spawn-test", Level: hclog.Error}),
		Secret:  grants.ResolverFor("echo", nil),
	})
	Expect(err).ToNot(HaveOccurred())
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	header := &scpluginv1.RequestHeader{}
	_, err = cli.Schema(ctx, header)
	Expect(err).ToNot(HaveOccurred())
	Expect(header.GetSccoreAddress()).ToNot(BeEmpty())

	v, found, err := plugin.ResolveSecret(ctx, header, "echo-res-key")
	Expect(err).ToNot(HaveOccurred())
	Expect(found).To(BeTrue())
	Expect(v).To(Equal("k"))

	_, _, err = plugin.ResolveSecret(ctx, header, "other-key")
	Expect(err).To(HaveOccurred())
}
