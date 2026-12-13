// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package db

// DefaultInitImage runs the init Job when the postgres resource sets no `initImage`. It has no
// psql, so the script installs it with apk at run time, which needs a route to the Alpine mirror.
const DefaultInitImage = "alpine:latest"

// PSQL_DB_INIT_SH installs psql only when the image lacks it, so an `initImage` that ships
// psql (e.g. a postgres:*-alpine mirror in the project's own registry) needs no internet.
const PSQL_DB_INIT_SH = `
set -e;
command -v psql >/dev/null 2>&1 || apk add --no-cache postgresql-client;
psql -tc "SELECT 1 FROM pg_database WHERE datname = '$DB_NAME'" | grep -q 1 || psql -c "CREATE DATABASE \"$DB_NAME\"";
psql -c "DO
\$\$
BEGIN
  IF NOT EXISTS (SELECT * FROM pg_user WHERE usename = '$DB_USER') THEN
	CREATE ROLE \"$DB_USER\" WITH LOGIN PASSWORD '$DB_PASSWORD'; 
	GRANT ALL PRIVILEGES ON DATABASE \"$DB_NAME\" TO \"$DB_USER\";
	ALTER DATABASE \"$DB_NAME\" OWNER TO \"$DB_USER\";
  ELSE
	ALTER ROLE \"$DB_USER\" WITH PASSWORD '$DB_PASSWORD';
  END IF;
END
\$\$
;";
if [ -n "$INIT_SQL" ]; then
  echo "$INIT_SQL" | PGDATABASE="$DB_NAME" psql;
fi
`
