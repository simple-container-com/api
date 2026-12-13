// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"encoding/base64"
	"fmt"
	"time"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

type fields map[string]any

func HelmPostgresOperator(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, params pApi.ProvisionParams) (*api.ResourceOutput, error) {
	if input.Descriptor.Type != k8s.ResourceTypeHelmPostgresOperator {
		return nil, errors.Errorf("unsupported postgres operator type %q", input.Descriptor.Type)
	}
	opts := []sdk.ResourceOption{sdk.ResourceOption(sdk.Provider(params.Provider))}

	labels, annotations := labelsAnnotations(input, stack)

	cfg, ok := input.Descriptor.Config.Config.(*k8s.HelmPostgresOperator)
	if !ok {
		return nil, errors.Errorf("failed to convert postgres operator config for %q", input.Descriptor.Type)
	}
	if cfg.ShouldInstallOperator() {
		_, operator, err := deployOperatorChart[*k8s.HelmPostgresOperator](ctx, stack, input, params, deployChartCfg{
			name:      "postgres-operator",
			repo:      lo.ToPtr("https://opensource.zalando.com/postgres-operator/charts/postgres-operator"),
			version:   lo.ToPtr(cfg.ChartVersionOrDefault()),
			defaultNS: "operators",
			values: map[string]any{
				"configLoadBalancer": map[string]any{
					"custom_service_annotations": annotations,
				},
				"configKubernetes": map[string]any{
					"custom_pod_annotations": annotations,
				},
				"podLabels":      labels,
				"podAnnotations": annotations,
			},
		})
		if err != nil {
			return nil, errors.Wrapf(err, "failed to deploy postgres operator chart")
		}
		opts = append(opts, sdk.DependsOn([]sdk.Resource{operator}))
	} else {
		params.Log.Info(ctx.Context(), "installOperator is false: not installing the postgres operator chart for %q", input.Descriptor.Name)
	}

	rootUser := "root"
	instanceName := toPostgresInstanceName(input, input.Descriptor.Name)
	namespace := lo.If(cfg.Namespace() != nil, lo.FromPtr(cfg.Namespace())).Else("default")

	instanceSpec := map[string]any{
		"spec": fields{
			"teamId": sdk.String(instanceName),
			"volume": fields{
				"size": sdk.String(lo.If(cfg.VolumeSize != nil, lo.FromPtr(cfg.VolumeSize)).Else("5Gi")),
			},
			"numberOfInstances": sdk.Int(lo.If(cfg.NumberOfInstances != nil, lo.FromPtr(cfg.NumberOfInstances)).Else(1)),
			"users": fields{
				// user: [<roles>,...]
				rootUser: sdk.ToArray([]any{
					"superuser",
					"createdb",
				}),
			},
			"postgresql": fields{
				"version": sdk.String(lo.If(cfg.Version != nil, lo.FromPtr(cfg.Version)).Else("15")),
			},
		},
	}
	if len(cfg.Parameters) > 0 {
		params := fields{}
		for k, v := range cfg.Parameters {
			params[k] = sdk.String(v)
		}
		instanceSpec["spec"].(fields)["postgresql"].(fields)["parameters"] = params
	}
	for k, v := range postgresSchedulingSpec(cfg, instanceName) {
		instanceSpec["spec"].(fields)[k] = v
	}
	if cfg.StorageClass != nil && *cfg.StorageClass != "" {
		instanceSpec["spec"].(fields)["volume"].(fields)["storageClass"] = sdk.String(*cfg.StorageClass)
	}
	if len(cfg.PgHbaEntries) > 0 {
		instanceSpec["patroni"] = fields{
			"pg_hba": cfg.PgHbaEntries,
		}
	}
	if cfg.Backup != nil {
		backupEnv, backupSecret, err := postgresBackup(ctx, cfg.Backup, instanceName, namespace, params, opts...)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to configure backups of postgres %q", instanceName)
		}
		instanceSpec["spec"].(fields)["env"] = backupEnv
		// The pods read the Secret at start: it has to exist before the CR does.
		opts = append(opts, sdk.DependsOn([]sdk.Resource{backupSecret}))
	}
	instance, err := apiextensions.NewCustomResource(ctx, instanceName, &apiextensions.CustomResourceArgs{
		ApiVersion: sdk.String("acid.zalan.do/v1"),
		Kind:       sdk.String("postgresql"),
		Metadata: &metav1.ObjectMetaArgs{
			Name:        sdk.String(instanceName),
			Namespace:   sdk.String(namespace),
			Annotations: sdk.ToStringMap(annotations),
			Labels:      sdk.ToStringMap(labels),
		},
		OtherFields: instanceSpec,
	}, opts...)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to create postgres instance %q", instanceName)
	}

	if !ctx.DryRun() {
		rootPassExport := toPostgresRootPasswordExport(instanceName)
		ctx.Export(toPostgresRootUsernameExport(instanceName), sdk.String(rootUser).ToStringOutput())
		secretName := fmt.Sprintf("%s/%s.%s.credentials.postgresql.acid.zalan.do", namespace, rootUser, instanceName)
		opts = append(opts, sdk.DependsOn([]sdk.Resource{instance}))
		waitTimeout := cfg.SecretWaitTimeoutOrDefault()
		rootPassOut, err := waitForPostgresReady(ctx, params, waitForPostgresCfg{
			instanceName: instanceName,
			namespace:    namespace,
			secretName:   secretName,
			timeout:      waitTimeout,
			instance:     instance,
		}, func(secret *corev1.Secret) (sdk.Output, error) {
			params.Log.Info(ctx.Context(), "Exporting postgres %q root user's (%q) password as %q...", instanceName, rootUser, rootPassExport)
			return secret.Data.ApplyT(func(data map[string]string) (string, error) {
				password, err := base64.StdEncoding.DecodeString(data["password"])
				return string(password), err
			}), nil
		}, opts...)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to wait for postgres %q to become ready", instanceName)
		}
		ctx.Export(rootPassExport, rootPassOut)
		ctx.Export(toPostgresRootURLExport(instanceName), rootPassOut.ApplyT(func(rootPass string) string {
			rootURL := fmt.Sprintf("postgresql://%s:%s@%s.%s.svc.cluster.local:%d", rootUser, rootPass, instanceName, namespace, 5432)
			params.Log.Info(ctx.Context(), "Exporting postgres %q root url...", instanceName)
			return rootURL
		}))
		ctx.Export(toPostgresInitSQLExport(instanceName), sdk.ToSecret(sdk.String(lo.FromPtr(cfg.InitSQL))))
		ctx.Export(toPostgresInitImageExport(instanceName), sdk.String(lo.FromPtr(cfg.InitImage)))
	}

	return &api.ResourceOutput{
		Ref: instance,
	}, nil
}

// postgresSchedulingSpec returns the postgresql CR spec keys that set the resources of the
// database pods and how they spread over nodes. Pod anti-affinity itself is an
// operator-wide setting (chart values configKubernetes.enable_pod_antiaffinity); the
// per-cluster equivalent is spreadAcrossNodes, a topologySpreadConstraint.
func postgresSchedulingSpec(cfg *k8s.HelmPostgresOperator, clusterName string) map[string]any {
	spec := map[string]any{}
	if cfg.SpreadAcrossNodes != nil && *cfg.SpreadAcrossNodes {
		spec["topologySpreadConstraints"] = []any{map[string]any{
			"maxSkew":           1,
			"topologyKey":       "kubernetes.io/hostname",
			"whenUnsatisfiable": "DoNotSchedule",
			"labelSelector": map[string]any{
				"matchLabels": map[string]any{"cluster-name": clusterName, "application": "spilo"},
			},
		}}
	}
	if r := cfg.Resources; r != nil {
		res := map[string]any{}
		for key, list := range map[string]*k8s.PostgresResourceList{"requests": r.Requests, "limits": r.Limits} {
			if list == nil {
				continue
			}
			vals := map[string]any{}
			if list.CPU != "" {
				vals["cpu"] = list.CPU
			}
			if list.Memory != "" {
				vals["memory"] = list.Memory
			}
			if len(vals) > 0 {
				res[key] = vals
			}
		}
		if len(res) > 0 {
			spec["resources"] = res
		}
	}
	return spec
}

func toPostgresInstanceName(input api.ResourceInput, resName string) string {
	return input.ToResName(resName)
}

func toPostgresRootUsernameExport(resName string) string {
	return fmt.Sprintf("%s-pg-root-username", resName)
}

func toPostgresRootPasswordExport(resName string) string {
	return fmt.Sprintf("%s-pg-root-password", resName)
}

func toPostgresRootURLExport(resName string) string {
	return fmt.Sprintf("%s-pg-root-url", resName)
}

func toPostgresInitSQLExport(resName string) string {
	return fmt.Sprintf("%s-pg-init-sql", resName)
}

func toPostgresInitImageExport(resName string) string {
	return fmt.Sprintf("%s-pg-init-image", resName)
}

// waitForPostgresCfg configures the Postgres readiness wait loop.
type waitForPostgresCfg struct {
	instanceName string
	namespace    string
	secretName   string
	timeout      time.Duration
	instance     *apiextensions.CustomResource
}

// waitForPostgresReady polls the postgresql CR status and the root-credentials
// secret until the cluster is Running (or fails fast on CreateFailed). It
// surfaces the operator's own failure status instead of only a generic secret
// timeout, which is the difference between "slow to start" and "will never
// start" (e.g. unsatisfiable anti-affinity, bad storage class).
func waitForPostgresReady(
	ctx *sdk.Context,
	params pApi.ProvisionParams,
	cfg waitForPostgresCfg,
	callback func(secret *corev1.Secret) (sdk.Output, error),
	opts ...sdk.ResourceOption,
) (sdk.Output, error) {
	deadline := time.Now().Add(cfg.timeout)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	idx := 0
	for {
		select {
		case <-ctx.Context().Done():
			return nil, errors.Errorf("context cancelled while waiting for postgres %q", cfg.instanceName)
		case <-ticker.C:
			if time.Now().After(deadline) {
				return nil, errors.Errorf(
					"timeout (%s) waiting for postgres %q: secret %q not found and cluster did not reach Running",
					cfg.timeout, cfg.instanceName, cfg.secretName,
				)
			}

			// Check the postgresql CR status for a terminal failure.
			if status := postgresClusterStatus(ctx, cfg, idx, opts...); status == "CreateFailed" {
				return nil, errors.Errorf(
					"postgres %q reports CreateFailed: the operator cannot create the cluster "+
						"(check storage class, anti-affinity, resource quotas, and operator logs)",
					cfg.instanceName,
				)
			}

			params.Log.Info(ctx.Context(), "waiting for postgres secret %q to exist", cfg.secretName)
			secret, err := corev1.GetSecret(ctx, fmt.Sprintf("%s-get-%d", cfg.secretName, idx), sdk.ID(cfg.secretName), nil, opts...)
			idx++
			if err != nil {
				continue
			}
			// Secret found — give it a moment to populate, then export.
			time.Sleep(5 * time.Second)
			return callback(secret)
		}
	}
}

// postgresClusterStatus reads the postgresql CR status.PostgresClusterStatus.
// Returns "" when the status cannot be determined (e.g. CR not yet populated).
func postgresClusterStatus(ctx *sdk.Context, cfg waitForPostgresCfg, idx int, opts ...sdk.ResourceOption) string {
	cr, err := apiextensions.GetCustomResource(ctx,
		fmt.Sprintf("%s-status-%d", cfg.instanceName, idx),
		sdk.ID(fmt.Sprintf("%s/%s", cfg.namespace, cfg.instanceName)),
		&apiextensions.CustomResourceState{
			ApiVersion: sdk.String("acid.zalan.do/v1"),
			Kind:       sdk.String("postgresql"),
			// Without the namespace here the provider reads from "default" whatever
			// the id says, which a namespaced ServiceAccount is not allowed to do.
			Metadata: &metav1.ObjectMetaArgs{
				Name:      sdk.String(cfg.instanceName),
				Namespace: sdk.String(cfg.namespace),
			},
		},
		opts...,
	)
	if err != nil {
		return ""
	}
	// OtherFields is a MapOutput; we cannot synchronously resolve it during
	// apply. Instead, use ApplyT to inspect the status and log CreateFailed.
	// The synchronous fast-path check happens via the returned channel.
	statusCh := make(chan string, 1)
	cr.OtherFields.ApplyT(func(fields map[string]interface{}) string {
		if status, ok := fields["status"].(map[string]interface{}); ok {
			if pcs, ok := status["PostgresClusterStatus"].(string); ok {
				select {
				case statusCh <- pcs:
				default:
				}
				return pcs
			}
		}
		select {
		case statusCh <- "":
		default:
		}
		return ""
	})
	// Non-blocking read: if the output hasn't resolved yet we get "".
	select {
	case s := <-statusCh:
		return s
	default:
		return ""
	}
}
