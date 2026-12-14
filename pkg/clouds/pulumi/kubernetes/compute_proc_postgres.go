// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"fmt"
	"net/url"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	"github.com/simple-container-com/api/pkg/util"
)

func HelmPostgresOperatorComputeProcessor(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, collector pApi.ComputeContextCollector, params pApi.ProvisionParams) (*api.ResourceOutput, error) {
	if params.ParentStack == nil {
		return nil, errors.Errorf("parent stack must not be nil for compute processor for %q", stack.Name)
	}

	postgresName := toPostgresInstanceName(input, input.Descriptor.Name)
	fullParentReference := params.ParentStack.FullReference
	suffix := lo.If(params.ParentStack.DependsOnResource != nil, "--"+lo.FromPtr(params.ParentStack.DependsOnResource).Name).Else("")
	params.Log.Info(ctx.Context(), "Getting postgres root password for %q from parent stack %q (%q)", stack.Name, fullParentReference, suffix)
	rootPasswordExport := toPostgresRootPasswordExport(postgresName)
	rootPassword, err := pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s%s-cproc-rootpass", postgresName, suffix), fullParentReference, rootPasswordExport, true)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get root password from parent stack for %q", postgresName)
	} else if rootPassword == "" {
		return nil, errors.Errorf("failed to get root password (empty) from parent stack for %q", postgresName)
	}
	rootUserExport := toPostgresRootUsernameExport(postgresName)
	rootUser, err := pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s%s-cproc-rootuser", postgresName, suffix), fullParentReference, rootUserExport, false)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get root user from parent stack for %q", postgresName)
	} else if rootUser == "" {
		return nil, errors.Errorf("failed to get root user (empty) from parent stack for %q", postgresName)
	}
	pgURLExport := toPostgresRootURLExport(postgresName)
	pgURL, err := pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s%s-cproc-pg-url", postgresName, suffix), fullParentReference, pgURLExport, true)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get postgres URL from parent stack for %q", postgresName)
	} else if pgURL == "" {
		return nil, errors.Errorf("failed to get postgres URL (empty) from parent stack for %q", postgresName)
	}
	initSQLExport := toPostgresInitSQLExport(postgresName)
	initSQL, err := pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s%s-cproc-pg-init-sql", postgresName, suffix), fullParentReference, initSQLExport, true)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get postgres initSQL from parent stack for %q", postgresName)
	}

	// Absent on a parent provisioned before `initImage` existed: an empty value means the default.
	initImage, err := pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s%s-cproc-pg-init-image", postgresName, suffix), fullParentReference, toPostgresInitImageExport(postgresName), false)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get postgres init image from parent stack for %q", postgresName)
	}

	appendContextParams := postgresAppendParams{
		stack:           stack,
		collector:       collector,
		input:           input,
		rootUser:        rootUser,
		rootPassword:    rootPassword,
		postgresName:    postgresName,
		pgURL:           pgURL,
		provisionParams: params,
		suffix:          suffix,
		initSQL:         initSQL,
		initImage:       initImage,
	}
	if params.ParentStack.UsesResource {
		if err := appendUsesPostgresResourceContext(ctx, appendContextParams); err != nil {
			return nil, errors.Wrapf(err, "failed to append consumes resource context")
		}
	} else if params.ParentStack.DependsOnResource != nil {
		appendContextParams.dependency = *params.ParentStack.DependsOnResource
		if err := appendDependsOnPostgresResourceContext(ctx, appendContextParams); err != nil {
			return nil, err
		}
	} else {
		params.Log.Warn(ctx.Context(), "postgres %q only supports `uses` or `dependency`, but neither was explicitly declared as being used", postgresName)
		return nil, errors.Errorf("postgres %q only supports `uses`, but it wasn't explicitly declared as being used", postgresName)
	}

	return &api.ResourceOutput{
		Ref: nil,
	}, nil
}

type postgresAppendParams struct {
	stack           api.Stack
	collector       pApi.ComputeContextCollector
	input           api.ResourceInput
	provisionParams pApi.ProvisionParams
	dependency      api.StackConfigDependencyResource
	rootUser        string
	rootPassword    string
	postgresName    string
	pgURL           string
	suffix          string
	initSQL         string
	initImage       string
}

func appendUsesPostgresResourceContext(ctx *sdk.Context, params postgresAppendParams) error {
	// set both dbname and username to stack name
	dbName := params.stack.Name
	userName := params.stack.Name

	password, err := createPostgresUserForDatabase(ctx, userName, dbName, params)
	if err != nil {
		return errors.Wrapf(err, "failed to init user %q for database %q", userName, dbName)
	}
	parsedPgURL, err := url.Parse(params.pgURL)
	if err != nil {
		return errors.Wrapf(err, "failed to parse postgres url for database %q", dbName)
	}

	params.collector.AddOutput(ctx, sdk.All(password.Result, dbName).ApplyT(func(args []any) (any, error) {
		userPassword := args[0].(string)

		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName("POSTGRES_USERNAME"), userName,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName("POSTGRES_DATABASE"), dbName,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName("POSTGRES_HOST"), parsedPgURL.Hostname(),
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName("POSTGRES_PORT"), parsedPgURL.Port(),
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddSecretEnvVariableIfNotExist(util.ToEnvVariableName("POSTGRES_PASSWORD"), userPassword,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddSecretEnvVariableIfNotExist(util.ToEnvVariableName("PGSSLMODE"), "require",
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)

		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName("PGHOST"), parsedPgURL.Hostname(),
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName("PGPORT"), parsedPgURL.Port(),
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName("PGDATABASE"), dbName,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName("PGUSER"), userName,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddSecretEnvVariableIfNotExist(util.ToEnvVariableName("PGPASSWORD"), userPassword,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)

		params.collector.AddResourceTplExtension(params.input.Descriptor.Name, map[string]string{
			"password": userPassword,
			"user":     userName,
			"database": dbName,
			"host":     parsedPgURL.Hostname(),
			"port":     parsedPgURL.Port(),
		})

		return nil, nil
	}))

	return nil
}

func appendDependsOnPostgresResourceContext(ctx *sdk.Context, params postgresAppendParams) error {
	ownerStackName := pApi.CollapseStackReference(params.dependency.Owner)
	userName := fmt.Sprintf("%s--%s", params.stack.Name, params.dependency.Name)
	dbName := pApi.StackNameInEnv(ownerStackName, params.input.StackParams.Environment)

	password, err := createPostgresUserForDatabase(ctx, userName, dbName, params)
	if err != nil {
		return errors.Wrapf(err, "failed to init user %q for database %q", userName, dbName)
	}
	parsedPgURL, err := url.Parse(params.pgURL)
	if err != nil {
		return errors.Wrapf(err, "failed to parse postgres url for database %q", dbName)
	}

	params.collector.AddOutput(ctx, sdk.All(password.Result).ApplyT(func(args []any) (any, error) {
		userPassword := args[0].(string)

		params.collector.AddSecretEnvVariableIfNotExist(util.ToEnvVariableName(fmt.Sprintf("POSTGRES_DEP_%s_PASSWORD", ownerStackName)), userPassword,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName(fmt.Sprintf("POSTGRES_DEP_%s_USERNAME", ownerStackName)), userName,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName(fmt.Sprintf("POSTGRES_DEP_%s_DATABASE", dbName)), userName,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName(fmt.Sprintf("POSTGRES_DEP_%s_HOST", parsedPgURL.Hostname())), userName,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)
		params.collector.AddEnvVariableIfNotExist(util.ToEnvVariableName(fmt.Sprintf("POSTGRES_DEP_%s_PORT", parsedPgURL.Port())), userName,
			params.input.Descriptor.Type, params.input.Descriptor.Name, params.provisionParams.ParentStack.StackName)

		params.collector.AddDependencyTplExtension(params.dependency.Name, params.input.Descriptor.Name, map[string]string{
			"password": userPassword,
			"user":     userName,
			"database": dbName,
			"host":     parsedPgURL.Hostname(),
			"port":     parsedPgURL.Port(),
		})

		return nil, nil
	}))

	return nil
}

func createPostgresUserForDatabase(ctx *sdk.Context, userName, dbName string, params postgresAppendParams) (*random.RandomPassword, error) {
	ctx.Export(fmt.Sprintf("%s-%s%s-username", userName, params.postgresName, params.suffix), sdk.String(userName))
	passwordName := fmt.Sprintf("%s-%s%s-password", userName, params.postgresName, params.suffix)
	password, err := random.NewRandomPassword(ctx, passwordName, &random.RandomPasswordArgs{
		Length:  sdk.Int(20),
		Special: sdk.Bool(false),
	})
	if err != nil {
		return nil, errors.Wrapf(err, "failed to generate random password for postgres for user %q", userName)
	}
	ctx.Export(passwordName, password.Result)

	parsedPgURL, err := url.Parse(params.pgURL)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to parse postgres url for database %q", dbName)
	}

	// The init job must run in the same namespace as the consuming pod so it can be
	// observed and cleaned up alongside the workload. Use the live Namespace.Metadata.Name()
	// Output threaded through SimpleContainerArgs.NamespaceNameOutput (set by NewSimpleContainer
	// after the Namespace is created, before this PreProcessor fires) — recomputing via
	// GenerateNamespaceName would drift from the actual k8s name on migrated stacks where #255's
	// IgnoreChanges("metadata.name") keeps the Namespace parent-shared.
	params.collector.AddPreProcessor(&SimpleContainerArgs{}, func(c any) error {
		kubeArgs, ok := c.(*SimpleContainerArgs)
		if !ok {
			return errors.Errorf("arg is not *SimpleContainerArgs")
		}
		_, err = NewPostgresInitDbUserJob(ctx, userName, InitDbUserJobArgs{
			Namespace: kubeArgs.NamespaceNameOutput,
			User: DatabaseUser{
				Database: dbName,
				Username: userName,
				Password: password.Result,
			},
			InitSQL:      params.initSQL,
			InitImage:    params.initImage,
			RootUser:     params.rootUser,
			RootPassword: params.rootPassword,
			Host:         parsedPgURL.Hostname(),
			Port:         parsedPgURL.Port(),
			KubeProvider: params.provisionParams.Provider,
			InstanceName: params.postgresName,
		})
		if err != nil {
			return errors.Wrapf(err, "failed to init user %q for database %q", userName, dbName)
		}
		return nil
	})

	return password, nil
}
