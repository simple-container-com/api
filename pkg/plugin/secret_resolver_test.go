// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"context"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	. "github.com/onsi/gomega"
	"github.com/pkg/errors"

	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

const testSecretValue = "v4lue-never-logged"

func testGrants() *SecretGrants {
	values := map[string]string{
		"sc-backup-project-key--app": testSecretValue,
		"sc-monitor-token":           "other",
		"TOP_SECRET":                 "other",
	}
	g := &SecretGrants{}
	g.Set(func(name string) (string, bool) {
		v, ok := values[name]
		return v, ok
	}, map[string][]string{"backup": {"sc-backup"}, "monitor": {"sc-monitor"}})
	return g
}

type warnings []string

func (w *warnings) warn(format string, args ...any) { *w = append(*w, fmt.Sprintf(format, args...)) }

func resolveRef(r SecretResolver, ref string) (*scpluginv1.ResolveSecretResponse, error) {
	return r.ResolveSecret(context.Background(), &scpluginv1.ResolveSecretRequest{SecretRef: ref})
}

func TestResolveSecret_AllowedName(t *testing.T) {
	RegisterTestingT(t)
	var w warnings
	resp, err := resolveRef(testGrants().ResolverFor("backup", w.warn), "sc-backup-project-key--app")
	Expect(err).ToNot(HaveOccurred())
	Expect(resp.GetValue()).To(Equal(testSecretValue))
	Expect(w).To(BeEmpty())
}

func TestResolveSecret_DeniedOutsideOwnPrefix(t *testing.T) {
	RegisterTestingT(t)
	for _, ref := range []string{"sc-monitor-token", "TOP_SECRET", "sc-backup", "sc-backupx-key"} {
		var w warnings
		resp, err := resolveRef(testGrants().ResolverFor("backup", w.warn), ref)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied), ref)
		Expect(resp).To(BeNil(), ref)
		Expect(w).To(HaveLen(1), ref)
		Expect(w[0]).To(ContainSubstring(`"backup"`))
		Expect(w[0]).To(ContainSubstring(ref))
		Expect(w[0]).ToNot(ContainSubstring("other"))
	}
}

func TestResolveSecret_IdentityIsTheBoundPlugin(t *testing.T) {
	RegisterTestingT(t)
	_, err := resolveRef(testGrants().ResolverFor("monitor", nil), "sc-backup-project-key--app")
	Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
}

func TestResolveSecret_MissingAllowedNameIsNotFound(t *testing.T) {
	RegisterTestingT(t)
	_, err := resolveRef(testGrants().ResolverFor("backup", nil), "sc-backup-project-key--other")
	Expect(status.Code(err)).To(Equal(codes.NotFound))
}

func TestResolveSecret_DeniedBeforeGrants(t *testing.T) {
	RegisterTestingT(t)
	_, err := resolveRef((&SecretGrants{}).ResolverFor("backup", nil), "sc-backup-project-key--app")
	Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
}

type legacyResolver struct{}

func (legacyResolver) ResolveSecret(context.Context, *scpluginv1.ResolveSecretRequest) (*scpluginv1.ResolveSecretResponse, error) {
	return nil, errors.New("ResolveSecret is not wired on this SC core, as older cores answered")
}

// The plugin-side helper over a real SCCore listener.
func TestResolveSecretHelper_OverSCCore(t *testing.T) {
	RegisterTestingT(t)
	serve := func(secret SecretResolver) *scpluginv1.RequestHeader {
		addr, stop, err := startSCCoreListener(NewCallbackServer(nil, secret))
		Expect(err).ToNot(HaveOccurred())
		t.Cleanup(stop)
		return &scpluginv1.RequestHeader{SccoreAddress: addr}
	}
	ctx := context.Background()
	h := serve(testGrants().ResolverFor("backup", nil))

	v, found, err := ResolveSecret(ctx, h, "sc-backup-project-key--app")
	Expect(err).ToNot(HaveOccurred())
	Expect(found).To(BeTrue())
	Expect(v).To(Equal(testSecretValue))

	_, found, err = ResolveSecret(ctx, h, "sc-backup-project-key--other")
	Expect(err).ToNot(HaveOccurred())
	Expect(found).To(BeFalse())

	_, found, err = ResolveSecret(ctx, h, "TOP_SECRET")
	Expect(status.Code(errors.Cause(err))).To(Equal(codes.PermissionDenied))
	Expect(found).To(BeFalse())

	for name, hdr := range map[string]*scpluginv1.RequestHeader{
		"unwired":     serve(nil),
		"legacy core": serve(legacyResolver{}),
		"no SCCore":   {},
	} {
		_, found, err = ResolveSecret(ctx, hdr, "sc-backup-project-key--app")
		Expect(err).ToNot(HaveOccurred(), name)
		Expect(found).To(BeFalse(), name)
	}
}

func TestHostPluginSet_CarriesSecretResolver(t *testing.T) {
	RegisterTestingT(t)
	r := testGrants().ResolverFor("backup", nil)
	p, ok := hostPluginSet(nil, r)[PluginName].(*scCloudPlugin)
	Expect(ok).To(BeTrue())
	Expect(p.Secret).To(BeIdenticalTo(r))
}
