// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k8s

import (
	"testing"
	"time"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api"
)

// TestHelmChartConfig_Getters covers the namespace/values accessors on the
// embedded HelmChartConfig, including the nil-pointer cases.
func TestHelmChartConfig_Getters(t *testing.T) {
	RegisterTestingT(t)

	t.Run("populated values are returned by accessors", func(t *testing.T) {
		RegisterTestingT(t)
		ns := "db"
		opNs := "db-operator"
		cfg := &HelmChartConfig{
			NamespaceName:         &ns,
			OperatorNamespaceName: &opNs,
			ValuesMap:             HelmValues{"key": "value", "nested": map[string]any{"a": 1}},
		}

		Expect(cfg.Namespace()).ToNot(BeNil())
		Expect(*cfg.Namespace()).To(Equal("db"))
		Expect(cfg.OperatorNamespace()).ToNot(BeNil())
		Expect(*cfg.OperatorNamespace()).To(Equal("db-operator"))
		Expect(cfg.Values()).To(HaveKey("key"))
		Expect(cfg.Values()["key"]).To(Equal("value"))
	})

	t.Run("zero-value accessors return nil", func(t *testing.T) {
		RegisterTestingT(t)
		cfg := &HelmChartConfig{}

		Expect(cfg.Namespace()).To(BeNil())
		Expect(cfg.OperatorNamespace()).To(BeNil())
		Expect(cfg.Values()).To(BeNil())
	})
}

// TestHelmOperatorChart_InterfaceConformance pins that HelmChartConfig (embedded
// by every operator type) satisfies the HelmOperatorChart interface and that
// the interface dispatches to the right values.
func TestHelmOperatorChart_InterfaceConformance(t *testing.T) {
	RegisterTestingT(t)

	opNs := "operators"
	var chart HelmOperatorChart = &HelmChartConfig{
		OperatorNamespaceName: &opNs,
		ValuesMap:             HelmValues{"replicaCount": 3},
	}

	Expect(chart.OperatorNamespace()).ToNot(BeNil())
	Expect(*chart.OperatorNamespace()).To(Equal("operators"))
	Expect(chart.Values()).To(HaveKey("replicaCount"))
}

func TestReadHelmPostgresOperatorConfig(t *testing.T) {
	RegisterTestingT(t)

	in := &api.Config{Config: map[string]any{
		"kubeconfig":        kubeconfigYAML,
		"namespace":         "pg",
		"operatorNamespace": "pg-operator",
		"volumeSize":        "10Gi",
		"numberOfInstances": 3,
		"version":           "15",
		"pg_hba":            []string{"host all all 0.0.0.0/0 md5"},
		"initSQL":           "CREATE EXTENSION pgcrypto;",
		"initImage":         "cr.example/postgres:18-alpine",
		"values":            map[string]any{"foo": "bar"},
	}}

	out, err := ReadHelmPostgresOperatorConfig(in)

	Expect(err).ToNot(HaveOccurred())
	pg, ok := out.Config.(*HelmPostgresOperator)
	Expect(ok).To(BeTrue())
	Expect(pg.KubernetesConfig).ToNot(BeNil())
	Expect(pg.KubernetesConfig.Kubeconfig).To(Equal(kubeconfigYAML))
	Expect(pg.Namespace()).ToNot(BeNil())
	Expect(*pg.Namespace()).To(Equal("pg"))
	Expect(pg.OperatorNamespace()).ToNot(BeNil())
	Expect(*pg.OperatorNamespace()).To(Equal("pg-operator"))
	Expect(pg.VolumeSize).ToNot(BeNil())
	Expect(*pg.VolumeSize).To(Equal("10Gi"))
	Expect(pg.NumberOfInstances).ToNot(BeNil())
	Expect(*pg.NumberOfInstances).To(Equal(3))
	Expect(pg.Version).ToNot(BeNil())
	Expect(*pg.Version).To(Equal("15"))
	Expect(pg.PgHbaEntries).To(ConsistOf("host all all 0.0.0.0/0 md5"))
	Expect(pg.InitSQL).ToNot(BeNil())
	Expect(*pg.InitSQL).To(Equal("CREATE EXTENSION pgcrypto;"))
	Expect(pg.InitImage).ToNot(BeNil())
	Expect(*pg.InitImage).To(Equal("cr.example/postgres:18-alpine"))
	Expect(pg.Values()).To(HaveKey("foo"))
}

func TestReadHelmRedisOperatorConfig(t *testing.T) {
	RegisterTestingT(t)

	in := &api.Config{Config: map[string]any{
		"kubeconfig": kubeconfigYAML,
		"namespace":  "redis",
		"values":     map[string]any{"auth": map[string]any{"enabled": true}},
	}}

	out, err := ReadHelmRedisOperatorConfig(in)

	Expect(err).ToNot(HaveOccurred())
	r, ok := out.Config.(*HelmRedisOperator)
	Expect(ok).To(BeTrue())
	Expect(r.KubernetesConfig).ToNot(BeNil())
	Expect(*r.Namespace()).To(Equal("redis"))
	Expect(r.Values()).To(HaveKey("auth"))
}

func TestReadHelmRabbitmqOperatorConfig(t *testing.T) {
	RegisterTestingT(t)

	in := &api.Config{Config: map[string]any{
		"kubeconfig": kubeconfigYAML,
		"namespace":  "rabbit",
		"replicas":   5,
	}}

	out, err := ReadHelmRabbitmqOperatorConfig(in)

	Expect(err).ToNot(HaveOccurred())
	rmq, ok := out.Config.(*HelmRabbitmqOperator)
	Expect(ok).To(BeTrue())
	Expect(*rmq.Namespace()).To(Equal("rabbit"))
	Expect(rmq.Replicas).ToNot(BeNil())
	Expect(*rmq.Replicas).To(Equal(5))
}

func TestReadHelmMongodbOperatorConfig(t *testing.T) {
	RegisterTestingT(t)

	in := &api.Config{Config: map[string]any{
		"kubeconfig": kubeconfigYAML,
		"namespace":  "mongo",
		"version":    "6.0",
		"replicas":   2,
	}}

	out, err := ReadHelmMongodbOperatorConfig(in)

	Expect(err).ToNot(HaveOccurred())
	mdb, ok := out.Config.(*HelmMongodbOperator)
	Expect(ok).To(BeTrue())
	Expect(*mdb.Namespace()).To(Equal("mongo"))
	Expect(mdb.Version).ToNot(BeNil())
	Expect(*mdb.Version).To(Equal("6.0"))
	Expect(mdb.Replicas).ToNot(BeNil())
	Expect(*mdb.Replicas).To(Equal(2))
}

// TestHelmPostgresOperator_InstallOperator pins that the operator chart is
// installed unless installOperator is explicitly false, and that the field is read
// from a client config.
func TestHelmPostgresOperator_InstallOperator(t *testing.T) {
	RegisterTestingT(t)

	t.Run("absent means install", func(t *testing.T) {
		RegisterTestingT(t)
		cfg, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: map[string]any{"namespace": "db"}})
		Expect(err).ToNot(HaveOccurred())
		Expect(cfg.Config.(*HelmPostgresOperator).ShouldInstallOperator()).To(BeTrue())
	})

	t.Run("false skips the chart", func(t *testing.T) {
		RegisterTestingT(t)
		cfg, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: map[string]any{"installOperator": false}})
		Expect(err).ToNot(HaveOccurred())
		Expect(cfg.Config.(*HelmPostgresOperator).ShouldInstallOperator()).To(BeFalse())
	})

	t.Run("true installs", func(t *testing.T) {
		RegisterTestingT(t)
		cfg, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: map[string]any{"installOperator": true}})
		Expect(err).ToNot(HaveOccurred())
		Expect(cfg.Config.(*HelmPostgresOperator).ShouldInstallOperator()).To(BeTrue())
	})
}

// TestHelmPostgresOperator_ChartVersionOrDefault pins the default chart version
// and that an explicit override is honoured.
func TestHelmPostgresOperator_ChartVersionOrDefault(t *testing.T) {
	RegisterTestingT(t)

	t.Run("nil returns default", func(t *testing.T) {
		RegisterTestingT(t)
		cfg := &HelmPostgresOperator{}
		Expect(cfg.ChartVersionOrDefault()).To(Equal("2.0.3"))
	})

	t.Run("explicit override", func(t *testing.T) {
		RegisterTestingT(t)
		v := "1.12.0"
		cfg := &HelmPostgresOperator{ChartVersion: &v}
		Expect(cfg.ChartVersionOrDefault()).To(Equal("1.12.0"))
	})

	t.Run("empty string returns default", func(t *testing.T) {
		RegisterTestingT(t)
		v := ""
		cfg := &HelmPostgresOperator{ChartVersion: &v}
		Expect(cfg.ChartVersionOrDefault()).To(Equal("2.0.3"))
	})

	t.Run("parsed from config", func(t *testing.T) {
		RegisterTestingT(t)
		cfg, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: map[string]any{"chartVersion": "2.1.0"}})
		Expect(err).ToNot(HaveOccurred())
		Expect(cfg.Config.(*HelmPostgresOperator).ChartVersionOrDefault()).To(Equal("2.1.0"))
	})
}

// TestHelmPostgresOperator_SecretWaitTimeoutOrDefault pins the default timeout
// and that a valid duration string is parsed.
func TestHelmPostgresOperator_SecretWaitTimeoutOrDefault(t *testing.T) {
	RegisterTestingT(t)

	t.Run("nil returns 120s", func(t *testing.T) {
		RegisterTestingT(t)
		cfg := &HelmPostgresOperator{}
		Expect(cfg.SecretWaitTimeoutOrDefault()).To(Equal(120 * time.Second))
	})

	t.Run("valid duration", func(t *testing.T) {
		RegisterTestingT(t)
		d := "5m"
		cfg := &HelmPostgresOperator{SecretWaitTimeout: &d}
		Expect(cfg.SecretWaitTimeoutOrDefault()).To(Equal(5 * time.Minute))
	})

	t.Run("invalid duration falls back to default", func(t *testing.T) {
		RegisterTestingT(t)
		d := "not-a-duration"
		cfg := &HelmPostgresOperator{SecretWaitTimeout: &d}
		Expect(cfg.SecretWaitTimeoutOrDefault()).To(Equal(120 * time.Second))
	})

	t.Run("negative duration falls back to default", func(t *testing.T) {
		RegisterTestingT(t)
		d := "-10s"
		cfg := &HelmPostgresOperator{SecretWaitTimeout: &d}
		Expect(cfg.SecretWaitTimeoutOrDefault()).To(Equal(120 * time.Second))
	})

	t.Run("parsed from config", func(t *testing.T) {
		RegisterTestingT(t)
		cfg, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: map[string]any{"secretWaitTimeout": "3m"}})
		Expect(err).ToNot(HaveOccurred())
		Expect(cfg.Config.(*HelmPostgresOperator).SecretWaitTimeoutOrDefault()).To(Equal(3 * time.Minute))
	})
}

// TestHelmPostgresOperator_Backup pins that the backup block is read, validated at
// parse time, and that a `${resource:...}` reference in it orders the postgres
// resource after the bucket it names (and still after the kubeconfig's cluster).
func TestHelmPostgresOperator_Backup(t *testing.T) {
	RegisterTestingT(t)

	valid := func() map[string]any {
		return map[string]any{
			"kubeconfig": "${resource:bunker-cluster.kubeconfig}",
			"backup": map[string]any{
				"bucket":          "${resource:bunker-pg-backups.bucket-name}",
				"endpoint":        "${resource:bunker-pg-backups.bucket-endpoint}",
				"accessKeyId":     "${resource:bunker-pg-backups.access-key-name}",
				"secretAccessKey": "${resource:bunker-pg-backups.access-key-secret}",
				"retain":          7,
			},
		}
	}

	t.Run("absent adds no dependency", func(t *testing.T) {
		RegisterTestingT(t)
		cfg, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: map[string]any{
			"kubeconfig": "${resource:bunker-cluster.kubeconfig}",
		}})
		Expect(err).ToNot(HaveOccurred())
		pg := cfg.Config.(*HelmPostgresOperator)
		Expect(pg.Backup).To(BeNil())
		Expect(pg.DependsOnResources()).To(ConsistOf(api.ParentResourceDependency{Name: "bunker-cluster"}))
	})

	t.Run("references order after the cluster and the bucket", func(t *testing.T) {
		RegisterTestingT(t)
		cfg, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: valid()})
		Expect(err).ToNot(HaveOccurred())
		pg := cfg.Config.(*HelmPostgresOperator)
		Expect(*pg.Backup.Retain).To(Equal(7))
		Expect(pg.DependsOnResources()).To(ConsistOf(
			api.ParentResourceDependency{Name: "bunker-cluster"},
			api.ParentResourceDependency{Name: "bunker-pg-backups"},
		))
	})

	t.Run("literal kubeconfig and backup literals", func(t *testing.T) {
		RegisterTestingT(t)
		cfg, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: map[string]any{
			"backup": map[string]any{"bucket": "b", "accessKeyId": "k", "secretAccessKey": "s"},
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(cfg.Config.(*HelmPostgresOperator).DependsOnResources()).To(BeEmpty())
	})

	t.Run("incomplete block is refused", func(t *testing.T) {
		RegisterTestingT(t)
		_, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: map[string]any{
			"backup": map[string]any{"bucket": "b"},
		}})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("accessKeyId"))
	})

	t.Run("malformed reference is refused", func(t *testing.T) {
		RegisterTestingT(t)
		in := valid()
		in["backup"].(map[string]any)["bucket"] = "${resource:nodot}"
		_, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: in})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("backup.bucket"))
	})

	t.Run("retain below one is refused", func(t *testing.T) {
		RegisterTestingT(t)
		in := valid()
		in["backup"].(map[string]any)["retain"] = 0
		_, err := ReadHelmPostgresOperatorConfig(&api.Config{Config: in})
		Expect(err).To(HaveOccurred())
	})
}

func TestPostgresBackup_PrefixOrDefault(t *testing.T) {
	RegisterTestingT(t)
	Expect((&PostgresBackup{}).PrefixOrDefault("pg--staging")).To(Equal("pg--staging"))
	Expect((&PostgresBackup{Prefix: "/custom/"}).PrefixOrDefault("pg--staging")).To(Equal("custom"))
}
