// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"fmt"

	"github.com/pkg/errors"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

const (
	backupSecretKeyAccessKeyID     = "AWS_ACCESS_KEY_ID"
	backupSecretKeySecretAccessKey = "AWS_SECRET_ACCESS_KEY"
)

// resolveBackupValue turns one backup field into a Pulumi output: a
// `${resource:<name>.<key>}` reference is read off the sibling resource's outputs,
// anything else (a literal, or a `${secret:...}` the placeholder engine already
// substituted) is used as is.
//
// A plugin-owned sibling publishes nothing during a preview of a bucket that does not
// exist yet (its outputs are unknown until the apply), so a reference that cannot be
// read in a dry run resolves to a visible placeholder instead of failing the preview.
// An apply never takes this path: there a miss is a refusal.
func resolveBackupValue(ctx *sdk.Context, field, value string, params pApi.ProvisionParams) (sdk.StringOutput, error) {
	ref, isRef, err := api.ParseResourceRef(value)
	if err != nil {
		return sdk.StringOutput{}, errors.Wrapf(err, "backup.%s", field)
	}
	if !isRef {
		return sdk.String(value).ToStringOutput(), nil
	}
	out, err := pApi.ResolveResourceRef(ref, params.ResourceOutputs)
	if err != nil && ctx.DryRun() {
		return sdk.String("<unknown until apply: " + ref.String() + ">").ToStringOutput(), nil
	}
	if err != nil {
		return sdk.StringOutput{}, errors.Wrapf(err, "backup.%s", field)
	}
	return out, nil
}

// postgresBackupSecretName is the Secret that carries the bucket credentials.
func postgresBackupSecretName(instanceName string) string {
	return instanceName + "-backup-s3"
}

// postgresBackup creates the credentials Secret and returns the `env` entries of the
// postgresql CR that switch Spilo's WAL-G on: continuous WAL archiving and a
// scheduled base backup. The credentials reach the pod through secretKeyRef, so they
// are in neither the CR nor the pod spec.
func postgresBackup(
	ctx *sdk.Context,
	cfg *k8s.PostgresBackup,
	instanceName, namespace string,
	params pApi.ProvisionParams,
	opts ...sdk.ResourceOption,
) (envs []any, secret *corev1.Secret, err error) {
	bucket, err := resolveBackupValue(ctx, "bucket", cfg.Bucket, params)
	if err != nil {
		return nil, nil, err
	}
	accessKey, err := resolveBackupValue(ctx, "accessKeyId", cfg.AccessKeyID, params)
	if err != nil {
		return nil, nil, err
	}
	secretKey, err := resolveBackupValue(ctx, "secretAccessKey", cfg.SecretAccessKey, params)
	if err != nil {
		return nil, nil, err
	}

	secretName := postgresBackupSecretName(instanceName)
	secret, err = corev1.NewSecret(ctx, secretName, &corev1.SecretArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Name:      sdk.String(secretName),
			Namespace: sdk.String(namespace),
		},
		StringData: sdk.StringMap{
			backupSecretKeyAccessKeyID:     sdk.ToSecret(accessKey).(sdk.StringOutput),
			backupSecretKeySecretAccessKey: sdk.ToSecret(secretKey).(sdk.StringOutput),
		},
	}, opts...)
	if err != nil {
		return nil, nil, errors.Wrapf(err, "failed to create backup credentials secret %q", secretName)
	}

	prefix := bucket.ApplyT(func(b string) string {
		return fmt.Sprintf("s3://%s/%s", b, cfg.PrefixOrDefault(instanceName))
	}).(sdk.StringOutput)

	envs = []any{
		fields{"name": sdk.String("USE_WALG_BACKUP"), "value": sdk.String("true")},
		fields{"name": sdk.String("USE_WALG_RESTORE"), "value": sdk.String("true")},
		fields{"name": sdk.String("WALG_S3_PREFIX"), "value": prefix},
	}
	if cfg.Endpoint != "" {
		endpoint, err := resolveBackupValue(ctx, "endpoint", cfg.Endpoint, params)
		if err != nil {
			return nil, nil, err
		}
		envs = append(envs, fields{"name": sdk.String("AWS_ENDPOINT"), "value": endpoint})
		// Spilo only defaults this for an unset value, and it is always set (to ""), so
		// it falls back to AES256 server-side encryption, which S3-compatible stores
		// such as Yandex Object Storage reject with `400 InvalidRequest`.
		envs = append(envs, fields{"name": sdk.String("WALG_DISABLE_S3_SSE"), "value": sdk.String("true")})
	}
	if cfg.Region != "" {
		region, err := resolveBackupValue(ctx, "region", cfg.Region, params)
		if err != nil {
			return nil, nil, err
		}
		envs = append(envs, fields{"name": sdk.String("AWS_REGION"), "value": region})
	}
	if cfg.Schedule != "" {
		envs = append(envs, fields{"name": sdk.String("BACKUP_SCHEDULE"), "value": sdk.String(cfg.Schedule)})
	}
	if cfg.Retain != nil {
		envs = append(envs, fields{"name": sdk.String("BACKUP_NUM_TO_RETAIN"), "value": sdk.String(fmt.Sprint(*cfg.Retain))})
	}
	for _, key := range []string{backupSecretKeyAccessKeyID, backupSecretKeySecretAccessKey} {
		envs = append(envs, fields{
			"name": sdk.String(key),
			"valueFrom": fields{"secretKeyRef": fields{
				"name": sdk.String(secretName),
				"key":  sdk.String(key),
			}},
		})
	}
	return envs, secret, nil
}
