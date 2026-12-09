// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package docker

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/pkg/errors"
	"github.com/samber/lo"
)

type RegistryCredentials struct {
	DockerRegistryURL      *string `json:"dockerRegistryURL,omitempty" yaml:"dockerRegistryURL,omitempty"`
	DockerRegistryUsername *string `json:"dockerRegistryUsername,omitempty" yaml:"dockerRegistryUsername,omitempty"`
	DockerRegistryPassword *string `json:"dockerRegistryPassword,omitempty" yaml:"dockerRegistryPassword,omitempty"`

	// Optional pull-only credentials. The username/password above are what SC
	// pushes images with; without these two they are also what the cluster pulls
	// with, so a pull secret in the cluster can push. Set both to give the cluster
	// a separate, read-only account. See PullCredentials.
	DockerRegistryPullUsername *string `json:"dockerRegistryPullUsername,omitempty" yaml:"dockerRegistryPullUsername,omitempty"`
	DockerRegistryPullPassword *string `json:"dockerRegistryPullPassword,omitempty" yaml:"dockerRegistryPullPassword,omitempty"`
}

type ImagePullSecret struct {
	Auths map[string]ImagePullAuth `json:"auths"`
}

type ImagePullAuth struct {
	Auth     string `json:"auth"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (c RegistryCredentials) RegistryRequiresAuth() bool {
	return c.DockerRegistryUsername != nil && c.DockerRegistryPassword != nil
}

// PullCredentials returns the credentials a cluster should pull with: the pull
// pair when both halves are set, otherwise the push pair, so a config that sets
// neither behaves as before. A half-set pull pair is ignored rather than mixed
// with the push pair, for the same reason RegistryRequiresAuth wants both halves.
func (c RegistryCredentials) PullCredentials() RegistryCredentials {
	if c.DockerRegistryPullUsername == nil || c.DockerRegistryPullPassword == nil {
		return c
	}
	return RegistryCredentials{
		DockerRegistryURL:      c.DockerRegistryURL,
		DockerRegistryUsername: c.DockerRegistryPullUsername,
		DockerRegistryPassword: c.DockerRegistryPullPassword,
	}
}

func (c RegistryCredentials) ToImagePullSecret() (string, error) {
	if c.DockerRegistryUsername == nil || c.DockerRegistryPassword == nil {
		return "", errors.Errorf("docker registry username and password must not be empty")
	}
	auth := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%s", lo.FromPtr(c.DockerRegistryUsername), lo.FromPtr(c.DockerRegistryPassword))))
	auths := map[string]ImagePullAuth{}
	auths[lo.FromPtr(c.DockerRegistryURL)] = ImagePullAuth{
		Auth:     auth,
		Username: lo.FromPtr(c.DockerRegistryUsername),
		Password: lo.FromPtr(c.DockerRegistryPassword),
	}
	resBytes, err := json.Marshal(ImagePullSecret{
		Auths: auths,
	})
	if err != nil {
		return "", errors.Wrapf(err, "failed to generate image pull secret")
	}
	return base64.StdEncoding.EncodeToString(resBytes), nil
}
