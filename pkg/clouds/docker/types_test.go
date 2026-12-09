// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package docker

import (
	"encoding/base64"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"
)

func Test_GenerateImagePullSecret(t *testing.T) {
	RegisterTestingT(t)

	tests := []struct {
		name         string
		creds        RegistryCredentials
		expectResult string
		expectError  string
	}{
		{
			name:         "happy-path",
			expectResult: "eyJhdXRocyI6eyJkb2NrZXIuc2ltcGxlLWNvbnRhaW5lci5jb20iOnsiYXV0aCI6ImRYTmxjanB3WVhOemQyOXlaQT09IiwidXNlcm5hbWUiOiJ1c2VyIiwicGFzc3dvcmQiOiJwYXNzd29yZCJ9fX0=", // trufflehog:ignore (nested base64 of fake user:password test fixture)
			creds: RegistryCredentials{
				DockerRegistryURL:      lo.ToPtr("docker.simple-container.com"),
				DockerRegistryUsername: lo.ToPtr("user"),
				DockerRegistryPassword: lo.ToPtr("password"),
			},
		},
		{
			name:        "error on empty",
			creds:       RegistryCredentials{},
			expectError: "must not be empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := tt.creds.ToImagePullSecret()
			if tt.expectError != "" {
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring(tt.expectError))
			}
			Expect(res).To(Equal(tt.expectResult))
		})
	}
}

// RegistryRequiresAuth gates whether an imagePullSecret is generated at all, so
// a partially-configured registry (username without password) must read as
// "no auth" rather than produce a half-formed secret.
func TestRegistryCredentials_RegistryRequiresAuth(t *testing.T) {
	RegisterTestingT(t)

	for _, tc := range []struct {
		name  string
		creds RegistryCredentials
		want  bool
	}{
		{name: "both set", want: true, creds: RegistryCredentials{
			DockerRegistryUsername: lo.ToPtr("user"),
			DockerRegistryPassword: lo.ToPtr("password"),
		}},
		{name: "username only", want: false, creds: RegistryCredentials{
			DockerRegistryUsername: lo.ToPtr("user"),
		}},
		{name: "password only", want: false, creds: RegistryCredentials{
			DockerRegistryPassword: lo.ToPtr("password"),
		}},
		{name: "neither", want: false, creds: RegistryCredentials{}},
		// An empty-but-present pointer is a declared-yet-blank secret. It still
		// counts as "auth requested" so the deploy fails on a bad credential
		// rather than silently pulling anonymously.
		{name: "both present but empty", want: true, creds: RegistryCredentials{
			DockerRegistryUsername: lo.ToPtr(""),
			DockerRegistryPassword: lo.ToPtr(""),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			RegisterTestingT(t)
			Expect(tc.creds.RegistryRequiresAuth()).To(Equal(tc.want))
		})
	}
}

// The cluster's pull secret must never carry the push credential when a pull-only
// pair is configured, and must be unchanged when it is not.
func TestRegistryCredentials_PullCredentials(t *testing.T) {
	RegisterTestingT(t)

	push := RegistryCredentials{
		DockerRegistryURL:      lo.ToPtr("cr.example.com/team"),
		DockerRegistryUsername: lo.ToPtr("pusher"),
		DockerRegistryPassword: lo.ToPtr("push-secret"),
	}

	t.Run("no pull pair falls back to push pair", func(t *testing.T) {
		RegisterTestingT(t)
		Expect(push.PullCredentials()).To(Equal(push))
	})

	t.Run("pull pair replaces the credentials, keeps the url", func(t *testing.T) {
		RegisterTestingT(t)
		c := push
		c.DockerRegistryPullUsername = lo.ToPtr("puller")
		c.DockerRegistryPullPassword = lo.ToPtr("pull-secret")

		got := c.PullCredentials()
		Expect(lo.FromPtr(got.DockerRegistryURL)).To(Equal("cr.example.com/team"))
		Expect(lo.FromPtr(got.DockerRegistryUsername)).To(Equal("puller"))
		Expect(lo.FromPtr(got.DockerRegistryPassword)).To(Equal("pull-secret"))

		secret, err := got.ToImagePullSecret()
		Expect(err).To(BeNil())
		decoded, err := base64.StdEncoding.DecodeString(secret)
		Expect(err).To(BeNil())
		Expect(string(decoded)).NotTo(ContainSubstring("push-secret"))
		Expect(string(decoded)).NotTo(ContainSubstring("pusher"))
	})

	t.Run("half-set pull pair is ignored, never mixed with the push pair", func(t *testing.T) {
		RegisterTestingT(t)
		c := push
		c.DockerRegistryPullUsername = lo.ToPtr("puller")
		Expect(c.PullCredentials()).To(Equal(c))
	})

	t.Run("pull pair works with no push pair configured", func(t *testing.T) {
		RegisterTestingT(t)
		c := RegistryCredentials{
			DockerRegistryURL:          lo.ToPtr("cr.example.com/team"),
			DockerRegistryPullUsername: lo.ToPtr("puller"),
			DockerRegistryPullPassword: lo.ToPtr("pull-secret"),
		}
		Expect(c.PullCredentials().RegistryRequiresAuth()).To(BeTrue())
	})
}
