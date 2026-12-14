// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k8s

import (
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
)

const (
	ResourceTypeHelmPostgresOperator = "kubernetes-helm-postgres-operator"
	ResourceTypeHelmRedisOperator    = "kubernetes-helm-redis-operator"
	ResourceTypeHelmRabbitmqOperator = "kubernetes-helm-rabbitmq-operator"
	ResourceTypeHelmMongodbOperator  = "kubernetes-helm-mongodb-operator"
)

type HelmValues map[string]any

type HelmChartConfig struct {
	ValuesMap             HelmValues `json:"values,omitempty" yaml:"values,omitempty" `
	OperatorNamespaceName *string    `json:"operatorNamespace,omitempty" yaml:"operatorNamespace,omitempty"`
	NamespaceName         *string    `json:"namespace,omitempty" yaml:"namespace,omitempty"`
}

type HelmOperatorChart interface {
	OperatorNamespace() *string
	Values() HelmValues
}

func (c *HelmChartConfig) Namespace() *string {
	return c.NamespaceName
}

func (c *HelmChartConfig) OperatorNamespace() *string {
	return c.OperatorNamespaceName
}

func (c *HelmChartConfig) Values() HelmValues {
	return c.ValuesMap
}

type HelmRedisOperator struct {
	*KubernetesConfig `json:",inline" yaml:",inline"`
	HelmChartConfig   `json:",inline" yaml:",inline"`
}

type HelmPostgresOperator struct {
	*KubernetesConfig `json:",inline" yaml:",inline"`
	HelmChartConfig   `json:",inline" yaml:",inline"`
	VolumeSize        *string  `json:"volumeSize,omitempty" yaml:"volumeSize,omitempty"`
	NumberOfInstances *int     `json:"numberOfInstances,omitempty" yaml:"numberOfInstances,omitempty"`
	Version           *string  `json:"version,omitempty" yaml:"version,omitempty"`
	PgHbaEntries      []string `json:"pg_hba" yaml:"pg_hba"`
	InitSQL           *string  `json:"initSQL,omitempty" yaml:"initSQL,omitempty"`
	// InitImage is the image of the Job that creates each consumer's database and role. It must
	// contain `sh` and `psql` (e.g. a postgres:*-alpine mirror). Empty means alpine:latest, on
	// which the Job runs `apk add postgresql-client` at deploy time and so needs a working
	// route to the Alpine mirror and Docker Hub from the cluster.
	InitImage *string `json:"initImage,omitempty" yaml:"initImage,omitempty"`

	// StorageClass is the storage class of the data volumes. Empty means the cluster default.
	StorageClass *string `json:"storageClass,omitempty" yaml:"storageClass,omitempty"`
	// Resources are the cpu/memory requests and limits of every database pod. Without
	// requests the pods are BestEffort and the first to be evicted under memory pressure.
	Resources *PostgresResources `json:"resources,omitempty" yaml:"resources,omitempty"`
	// SpreadAcrossNodes keeps the pods of this cluster on different nodes: a
	// topologySpreadConstraint on kubernetes.io/hostname (maxSkew 1, DoNotSchedule) in the
	// postgresql CR. Unlike the operator-wide chart value
	// configKubernetes.enable_pod_antiaffinity, it is per cluster, so it works when the
	// operator is installed by another environment (installOperator: false). With
	// DoNotSchedule a 3-instance cluster needs 3 schedulable nodes.
	SpreadAcrossNodes *bool `json:"spreadAcrossNodes,omitempty" yaml:"spreadAcrossNodes,omitempty"`
	// Parameters are PostgreSQL settings written to postgresql.parameters of the CR
	// (e.g. archive_timeout: "5min" to tighten the RPO of a quiet database). Values are
	// strings, as the operator expects.
	Parameters map[string]string `json:"parameters,omitempty" yaml:"parameters,omitempty"`
	// InstallOperator turns the operator chart off when false: the resource then
	// only creates the `postgresql` custom resource (and reads its root secret) in
	// `namespace`, against an operator that something else installed.
	//
	// It exists for a cluster shared by several environments. The Zalando operator
	// owns cluster-scoped objects (CRDs, the `postgres-pod` ClusterRole), so a second
	// copy in the same cluster collides on them, and a kubeconfig scoped to one
	// namespace cannot create them at all. Install the operator once, in the
	// environment that owns the cluster, and let the others set this to false.
	// Defaults to true.
	InstallOperator *bool `json:"installOperator,omitempty" yaml:"installOperator,omitempty"`

	// ChartVersion pins the postgres-operator Helm chart version.
	// When nil the default is "2.0.3". Set explicitly to upgrade.
	ChartVersion *string `json:"chartVersion,omitempty" yaml:"chartVersion,omitempty"`

	// SecretWaitTimeout is how long to wait for the operator-generated root
	// credentials secret (and the postgresql CR to reach Running) before
	// giving up. Defaults to 120s. Increase on slow clusters.
	SecretWaitTimeout *string `json:"secretWaitTimeout,omitempty" yaml:"secretWaitTimeout,omitempty"`

	// Backup turns on continuous WAL archiving and scheduled base backups (WAL-G,
	// built into the Spilo image) to an S3-compatible bucket. Without it the
	// cluster has replicas but no backup: a dropped table or a lost volume on all
	// three nodes is unrecoverable.
	Backup *PostgresBackup `json:"backup,omitempty" yaml:"backup,omitempty"`
}

// PostgresBackup configures WAL-G backups of one postgres cluster.
//
// Bucket, Endpoint, Region, AccessKeyID and SecretAccessKey may each be a
// `${resource:<name>.<output>}` reference to a sibling bucket resource of the same
// parent stack and environment (e.g. a `yc-bucket`), so the bucket, its service
// account and its key are all created by the same provision that uses them, and the
// credential never passes through secrets.yaml. A `${secret:...}` or a literal works
// too.
type PostgresBackup struct {
	// Bucket is the bucket name (not a URL).
	Bucket string `json:"bucket" yaml:"bucket"`
	// Endpoint is the S3 API endpoint of an S3-compatible store, e.g.
	// https://storage.yandexcloud.net. Empty means AWS S3.
	Endpoint string `json:"endpoint,omitempty" yaml:"endpoint,omitempty"`
	// Region of the bucket.
	Region string `json:"region,omitempty" yaml:"region,omitempty"`
	// Prefix is the key prefix inside the bucket. Defaults to the cluster name, so
	// several clusters can share one bucket without overwriting each other.
	Prefix string `json:"prefix,omitempty" yaml:"prefix,omitempty"`
	// AccessKeyID and SecretAccessKey are the credentials of an identity that may
	// read and write the bucket.
	AccessKeyID     string `json:"accessKeyId" yaml:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey" yaml:"secretAccessKey"`
	// Schedule is the cron expression of the base backup. Defaults to "0 1 * * *"
	// (the Spilo default).
	Schedule string `json:"schedule,omitempty" yaml:"schedule,omitempty"`
	// Retain is how many base backups to keep (older ones and the WAL before them
	// are deleted). Defaults to 5 (the Spilo default).
	Retain *int `json:"retain,omitempty" yaml:"retain,omitempty"`
}

// PrefixOrDefault returns the key prefix, defaulting to the cluster name.
func (b *PostgresBackup) PrefixOrDefault(clusterName string) string {
	if b.Prefix != "" {
		return strings.Trim(b.Prefix, "/")
	}
	return clusterName
}

// Validate refuses a backup block that cannot work, at parse time rather than
// from inside an apply.
func (b *PostgresBackup) Validate() error {
	if b.Bucket == "" {
		return errors.New("backup.bucket is required")
	}
	if b.AccessKeyID == "" || b.SecretAccessKey == "" {
		return errors.New("backup.accessKeyId and backup.secretAccessKey are required")
	}
	if b.Retain != nil && *b.Retain < 1 {
		return errors.New("backup.retain must be at least 1")
	}
	for name, v := range map[string]string{
		"bucket": b.Bucket, "endpoint": b.Endpoint, "region": b.Region,
		"accessKeyId": b.AccessKeyID, "secretAccessKey": b.SecretAccessKey,
	} {
		if _, _, err := api.ParseResourceRef(v); err != nil {
			return errors.Wrapf(err, "backup.%s", name)
		}
	}
	return nil
}

// DependsOnResources orders this resource after the kubeconfig's cluster AND after
// every sibling resource its backup block references. It shadows the one promoted
// from the embedded *KubernetesConfig, so it has to report that dependency too.
func (c *HelmPostgresOperator) DependsOnResources() []api.ParentResourceDependency {
	deps := c.KubernetesConfig.DependsOnResources()
	if c.Backup == nil {
		return deps
	}
	seen := map[string]struct{}{}
	for _, d := range deps {
		seen[d.Name] = struct{}{}
	}
	for _, v := range []string{
		c.Backup.Bucket, c.Backup.Endpoint, c.Backup.Region, c.Backup.AccessKeyID, c.Backup.SecretAccessKey,
	} {
		ref, isRef, err := api.ParseResourceRef(v)
		if err != nil || !isRef {
			continue
		}
		if _, dup := seen[ref.ResourceName]; dup {
			continue
		}
		seen[ref.ResourceName] = struct{}{}
		deps = append(deps, api.ParentResourceDependency{Name: ref.ResourceName})
	}
	return deps
}

// PostgresResources is a Kubernetes-style resource block for the database pods.
type PostgresResources struct {
	Requests *PostgresResourceList `json:"requests,omitempty" yaml:"requests,omitempty"`
	Limits   *PostgresResourceList `json:"limits,omitempty" yaml:"limits,omitempty"`
}

type PostgresResourceList struct {
	CPU    string `json:"cpu,omitempty" yaml:"cpu,omitempty"`
	Memory string `json:"memory,omitempty" yaml:"memory,omitempty"`
}

// ShouldInstallOperator reports whether the operator chart is part of this resource.
func (c *HelmPostgresOperator) ShouldInstallOperator() bool {
	return c.InstallOperator == nil || *c.InstallOperator
}

// ChartVersionOrDefault returns the pinned chart version, defaulting to "2.0.3".
func (c *HelmPostgresOperator) ChartVersionOrDefault() string {
	if c.ChartVersion != nil && *c.ChartVersion != "" {
		return *c.ChartVersion
	}
	return "2.0.3"
}

// SecretWaitTimeoutOrDefault returns the parsed wait timeout, defaulting to 120s.
func (c *HelmPostgresOperator) SecretWaitTimeoutOrDefault() time.Duration {
	if c.SecretWaitTimeout != nil && *c.SecretWaitTimeout != "" {
		if d, err := time.ParseDuration(*c.SecretWaitTimeout); err == nil && d > 0 {
			return d
		}
	}
	return 120 * time.Second
}

type HelmRabbitmqOperator struct {
	*KubernetesConfig `json:",inline" yaml:",inline"`
	HelmChartConfig   `json:",inline" yaml:",inline"`
	Replicas          *int `json:"replicas,omitempty" yaml:"replicas,omitempty"`
}

type HelmMongodbOperator struct {
	*KubernetesConfig `json:",inline" yaml:",inline"`
	HelmChartConfig   `json:",inline" yaml:",inline"`
	Version           *string `json:"version,omitempty" yaml:"version,omitempty"`
	Replicas          *int    `json:"replicas,omitempty" yaml:"replicas,omitempty"`
}

func ReadHelmPostgresOperatorConfig(config *api.Config) (api.Config, error) {
	cfg, err := api.ConvertConfig(config, &HelmPostgresOperator{})
	if err != nil {
		return cfg, err
	}
	if pg, ok := cfg.Config.(*HelmPostgresOperator); ok && pg.Backup != nil {
		if err := pg.Backup.Validate(); err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

func ReadHelmRedisOperatorConfig(config *api.Config) (api.Config, error) {
	return api.ConvertConfig(config, &HelmRedisOperator{})
}

func ReadHelmRabbitmqOperatorConfig(config *api.Config) (api.Config, error) {
	return api.ConvertConfig(config, &HelmRabbitmqOperator{})
}

func ReadHelmMongodbOperatorConfig(config *api.Config) (api.Config, error) {
	return api.ConvertConfig(config, &HelmMongodbOperator{})
}
