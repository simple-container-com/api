// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k3s

import (
	"errors"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api"
	pulumiKubernetes "github.com/simple-container-com/api/pkg/clouds/pulumi/kubernetes"
)

// fakeParent serves outputs by name, the way GetValueFromStack does: an output that
// does not exist reads as "" with no error. It records which reads were marked secret.
func fakeParent(outputs map[string]string, secretReads map[string]bool) func(string, bool) (string, error) {
	return func(name string, secret bool) (string, error) {
		secretReads[name] = secret
		return outputs[name], nil
	}
}

func TestReadRegistryFromParentFull(t *testing.T) {
	RegisterTestingT(t)

	const reg = "ru-registry--prod"
	secretReads := map[string]bool{}
	creds, err := readRegistryFromParent(reg, fakeParent(map[string]string{
		pulumiKubernetes.ToRegistryUrlExport(reg):          "cr.example.ru/abc",
		pulumiKubernetes.ToRegistryUsernameExport(reg):     "json_key",
		pulumiKubernetes.ToRegistryPasswordExport(reg):     "push-secret",
		pulumiKubernetes.ToRegistryPullUsernameExport(reg): "json_key",
		pulumiKubernetes.ToRegistryPullPasswordExport(reg): "pull-secret",
	}, secretReads))
	Expect(err).ToNot(HaveOccurred())

	Expect(*creds.DockerRegistryURL).To(Equal("cr.example.ru/abc"))
	Expect(*creds.DockerRegistryUsername).To(Equal("json_key"))
	Expect(*creds.DockerRegistryPassword).To(Equal("push-secret"))
	Expect(*creds.DockerRegistryPullPassword).To(Equal("pull-secret"))

	// Passwords must be read as secrets; usernames and the URL need not be.
	Expect(secretReads[pulumiKubernetes.ToRegistryPasswordExport(reg)]).To(BeTrue())
	Expect(secretReads[pulumiKubernetes.ToRegistryPullPasswordExport(reg)]).To(BeTrue())
	Expect(secretReads[pulumiKubernetes.ToRegistryUrlExport(reg)]).To(BeFalse())
}

func TestReadRegistryFromParentURLOnly(t *testing.T) {
	RegisterTestingT(t)

	const reg = "open-registry"
	creds, err := readRegistryFromParent(reg, fakeParent(map[string]string{
		pulumiKubernetes.ToRegistryUrlExport(reg): "registry.example.ru/forge",
	}, map[string]bool{}))
	Expect(err).ToNot(HaveOccurred())
	Expect(*creds.DockerRegistryURL).To(Equal("registry.example.ru/forge"))
	Expect(creds.RegistryRequiresAuth()).To(BeFalse())
	Expect(creds.DockerRegistryPullUsername).To(BeNil())
}

func TestReadRegistryFromParentMissingURLIsAnError(t *testing.T) {
	RegisterTestingT(t)

	_, err := readRegistryFromParent("ghost", fakeParent(map[string]string{}, map[string]bool{}))
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).To(ContainSubstring(pulumiKubernetes.ToRegistryUrlExport("ghost")))
}

func TestReadRegistryFromParentHalfAPairIsAnError(t *testing.T) {
	RegisterTestingT(t)

	const reg = "half"
	_, err := readRegistryFromParent(reg, fakeParent(map[string]string{
		pulumiKubernetes.ToRegistryUrlExport(reg):      "r.example.ru",
		pulumiKubernetes.ToRegistryUsernameExport(reg): "robot",
	}, map[string]bool{}))
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).To(ContainSubstring("exported together"))

	_, err = readRegistryFromParent(reg, fakeParent(map[string]string{
		pulumiKubernetes.ToRegistryUrlExport(reg):          "r.example.ru",
		pulumiKubernetes.ToRegistryPullPasswordExport(reg): "p",
	}, map[string]bool{}))
	Expect(err).To(HaveOccurred())
}

func TestReadRegistryFromParentPropagatesReadErrors(t *testing.T) {
	RegisterTestingT(t)

	_, err := readRegistryFromParent("x", func(string, bool) (string, error) { return "", errors.New("state backend down") })
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).To(ContainSubstring("state backend down"))
}

// The export names are a contract with plugins that live in other repos, so a rename
// here is a breaking change for them. Pin the spelling.
func TestRegistryExportNamesArePinned(t *testing.T) {
	RegisterTestingT(t)

	Expect(pulumiKubernetes.ToRegistryUrlExport("r--prod")).To(Equal("r--prod-registry-url"))
	Expect(pulumiKubernetes.ToRegistryUsernameExport("r--prod")).To(Equal("r--prod-registry-username"))
	Expect(pulumiKubernetes.ToRegistryPasswordExport("r--prod")).To(Equal("r--prod-registry-password"))
	Expect(pulumiKubernetes.ToRegistryPullUsernameExport("r--prod")).To(Equal("r--prod-registry-pull-username"))
	Expect(pulumiKubernetes.ToRegistryPullPasswordExport("r--prod")).To(Equal("r--prod-registry-pull-password"))
}

func siblingRegistry(reg string, outs map[string]api.PluginOutputValue) map[string]*api.ResourceOutput {
	return map[string]*api.ResourceOutput{
		"registry": {Ref: &api.PluginResourceOutput{PluginName: "yandex", Urn: "urn", Outputs: outs}},
	}
}

// A Component's registry is a sibling in the same stack: its login contract is read
// off the resource's published outputs, not off a parent stack.
func TestReadRegistryFromSibling(t *testing.T) {
	RegisterTestingT(t)

	const reg = "registry--staging"
	creds, err := readRegistryFromSibling(reg, "registry", siblingRegistry(reg, map[string]api.PluginOutputValue{
		pulumiKubernetes.ToRegistryUrlExport(reg):          {Value: "cr.yandex/crp1"},
		pulumiKubernetes.ToRegistryUsernameExport(reg):     {Value: "json_key"},
		pulumiKubernetes.ToRegistryPasswordExport(reg):     {Value: "push-doc", Secret: true},
		pulumiKubernetes.ToRegistryPullUsernameExport(reg): {Value: "json_key"},
		pulumiKubernetes.ToRegistryPullPasswordExport(reg): {Value: "pull-doc", Secret: true},
	}))
	Expect(err).ToNot(HaveOccurred())
	Expect(*creds.DockerRegistryURL).To(Equal("cr.yandex/crp1"))
	Expect(*creds.DockerRegistryPassword).To(Equal("push-doc"))
	Expect(*creds.PullCredentials().DockerRegistryPassword).To(Equal("pull-doc"))
}

func TestReadRegistryFromSiblingPublishedNothingIsAnError(t *testing.T) {
	RegisterTestingT(t)

	_, err := readRegistryFromSibling("registry--staging", "registry", siblingRegistry("registry--staging", map[string]api.PluginOutputValue{}))
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).To(ContainSubstring("registry-url"))
}

func TestReadRegistryFromSiblingNotProvisionedIsAnError(t *testing.T) {
	RegisterTestingT(t)

	_, err := readRegistryFromSibling("registry--staging", "registry", map[string]*api.ResourceOutput{})
	Expect(err).To(HaveOccurred())
}
