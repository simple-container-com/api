// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

//go:build integration
// +build integration

package db

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"
)

// The init Job runs PSQL_DB_INIT_SH on every deploy against a Postgres that
// outlives it, so the interesting behaviour is the second run, not the first.
// This runs the real constant, unmodified, inside a throwaway Postgres
// container (the alpine variant, because the script starts with `apk add`),
// the same way the Job runs it: sh -c with the DB_* env vars set.
//
// Run with: go test -tags integration ./pkg/clouds/pulumi/db/...

// postgresImage is overridable so an offline or rate-limited runner can point
// at a mirror.
func postgresImage() string {
	if img := os.Getenv("SC_TEST_POSTGRES_IMAGE"); img != "" {
		return img
	}
	return "postgres:18-alpine"
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// startPostgres returns the container name once the server accepts connections.
func startPostgres(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not available")
	}
	name := fmt.Sprintf("sc-psql-init-test-%d", time.Now().UnixNano())
	docker(t, "run", "-d", "--rm", "--name", name,
		"-e", "POSTGRES_PASSWORD=rootpass", postgresImage())
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })

	// The image's entrypoint restarts the server once after initdb, so a single
	// pg_isready can succeed against the bootstrap instance. Require the real
	// server to answer a query a few times in a row.
	deadline := time.Now().Add(60 * time.Second)
	ok := 0
	for time.Now().Before(deadline) {
		if err := exec.Command("docker", "exec", name, "psql", "-U", "postgres", "-tc", "SELECT 1").Run(); err == nil {
			if ok++; ok >= 3 {
				return name
			}
		} else {
			ok = 0
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("postgres in %s did not become ready", name)
	return ""
}

// runInit executes PSQL_DB_INIT_SH as the Job does, as the superuser over the
// local socket.
func runInit(t *testing.T, container, dbName, dbUser, dbPassword string) {
	t.Helper()
	docker(t, "exec",
		"-e", "PGUSER=postgres",
		"-e", "PGDATABASE=postgres",
		"-e", "DB_NAME="+dbName,
		"-e", "DB_USER="+dbUser,
		"-e", "DB_PASSWORD="+dbPassword,
		"-e", "INIT_SQL=",
		container, "sh", "-c", PSQL_DB_INIT_SH)
}

// canLogin reports whether the role can authenticate with the password. It
// connects over TCP to the container's own address, because the image trusts
// loopback connections without a password.
func canLogin(container, dbName, dbUser, dbPassword string) bool {
	script := fmt.Sprintf(`psql -h "$(hostname -i)" -U %q -d %q -tc "SELECT 1"`, dbUser, dbName)
	return exec.Command("docker", "exec", "-e", "PGPASSWORD="+dbPassword, container, "sh", "-c", script).Run() == nil
}

func TestPsqlDbInitSh_AppliesRotatedPasswordToExistingRole(t *testing.T) {
	RegisterTestingT(t)
	c := startPostgres(t)

	const (
		dbName = "app_staging"
		dbUser = "app_staging"
		first  = "first-password"
		second = "second-password"
	)

	runInit(t, c, dbName, dbUser, first)
	Expect(canLogin(c, dbName, dbUser, first)).To(BeTrue(), "role is created with the first password")

	// The same Job runs again on the next deploy, after the password secret was rotated.
	runInit(t, c, dbName, dbUser, second)
	Expect(canLogin(c, dbName, dbUser, second)).To(BeTrue(), "rotated password must be applied to the existing role")
	Expect(canLogin(c, dbName, dbUser, first)).To(BeFalse(), "the old password must stop working")
}

func TestPsqlDbInitSh_IsIdempotentWithUnchangedPassword(t *testing.T) {
	RegisterTestingT(t)
	c := startPostgres(t)

	const (
		dbName = "app_prod"
		dbUser = "app_prod"
		pw     = "same-password"
	)

	runInit(t, c, dbName, dbUser, pw)
	runInit(t, c, dbName, dbUser, pw)
	Expect(canLogin(c, dbName, dbUser, pw)).To(BeTrue())
}

// An initImage that already ships psql must not need the network: apk is replaced by a stub that
// fails, so any `apk add` aborts the script.
func TestPsqlDbInitSh_SkipsApkWhenPsqlIsPresent(t *testing.T) {
	RegisterTestingT(t)
	c := startPostgres(t)

	docker(t, "exec", c, "sh", "-c", "printf '#!/bin/sh\\necho apk must not run >&2\\nexit 1\\n' > /usr/local/bin/apk && chmod +x /usr/local/bin/apk")
	runInit(t, c, "app_nonet", "app_nonet", "pw")
	Expect(canLogin(c, "app_nonet", "app_nonet", "pw")).To(BeTrue())
}
