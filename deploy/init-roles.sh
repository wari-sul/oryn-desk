#!/bin/sh
# Runs once at Postgres init (superuser bootstrap, docker-entrypoint-initdb.d).
# Creates the vector extension and the app/owner/runtime roles. Passwords come
# from the environment; change the placeholder defaults before production.
set -eu

OWNER_PW="${ORYN_DESK_OWNER_PASSWORD:-change-me-owner-password}"
RUNTIME_PW="${ORYN_DESK_RUNTIME_PASSWORD:-change-me-runtime-password}"

psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" \
  -v owner_pw="$OWNER_PW" -v runtime_pw="$RUNTIME_PW" <<'EOSQL'
CREATE EXTENSION IF NOT EXISTS vector;

SELECT 'CREATE ROLE oryn_desk_app NOLOGIN NOSUPERUSER NOBYPASSRLS'
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_app') \gexec

SELECT 'CREATE ROLE oryn_desk_system NOLOGIN NOSUPERUSER BYPASSRLS'
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_system') \gexec

SELECT 'CREATE ROLE oryn_desk_owner LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEROLE NOCREATEDB PASSWORD '
  || quote_literal(:'owner_pw')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_owner') \gexec

SELECT 'CREATE ROLE oryn_desk_runtime LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEROLE NOCREATEDB PASSWORD '
  || quote_literal(:'runtime_pw')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_runtime') \gexec

GRANT oryn_desk_app TO oryn_desk_owner;
GRANT oryn_desk_system TO oryn_desk_owner;
GRANT oryn_desk_app TO oryn_desk_runtime;

-- The migrating owner must own the database and public schema to create
-- objects in them (bootstrap superuser owns both by default).
GRANT ALL ON SCHEMA public TO oryn_desk_owner;
ALTER SCHEMA public OWNER TO oryn_desk_owner;
EOSQL

psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d postgres -c \
  "ALTER DATABASE \"$POSTGRES_DB\" OWNER TO oryn_desk_owner"
