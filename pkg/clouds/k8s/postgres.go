// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k8s

import (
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

	// StorageClass is the storage class of the data volumes. Empty means the cluster default.
	StorageClass *string `json:"storageClass,omitempty" yaml:"storageClass,omitempty"`
	// Resources are the cpu/memory requests and limits of every database pod. Without
	// requests the pods are BestEffort and the first to be evicted under memory pressure.
	Resources *PostgresResources `json:"resources,omitempty" yaml:"resources,omitempty"`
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
	return api.ConvertConfig(config, &HelmPostgresOperator{})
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
