-- Runs once at Postgres init (superuser bootstrap). Creates the vector
-- extension and pre-creates the app/system roles for the production model,
-- where the migrating owner is a non-superuser without CREATEROLE.
CREATE EXTENSION IF NOT EXISTS vector;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_app') THEN
        CREATE ROLE oryn_desk_app NOLOGIN NOSUPERUSER NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_system') THEN
        CREATE ROLE oryn_desk_system NOLOGIN NOSUPERUSER BYPASSRLS;
    END IF;
END
$$;
