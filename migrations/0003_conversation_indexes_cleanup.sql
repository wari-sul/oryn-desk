-- 0003_conversation_indexes_cleanup: inbox conversation indexes and the
-- cross-tenant cleanup definer used by the worker retention sweep.

-- +goose Up

-- Inbox lookups are per (tenant, conversation) ordered by recency.
CREATE INDEX messages_tenant_conversation_created_idx
    ON messages (tenant_id, conversation_id, created_at DESC, id DESC);
CREATE INDEX drafts_tenant_conversation_created_idx
    ON drafts (tenant_id, conversation_id, created_at DESC, id DESC);
CREATE INDEX action_items_tenant_conversation_created_idx
    ON action_items (tenant_id, conversation_id, created_at DESC, id DESC);

-- Retention sweep (Review 16): expired sessions and done jobs older than
-- the retention window. Dead jobs are kept: their dedupe keys still guard
-- re-enqueues and RequeueDead.
-- +goose StatementBegin
CREATE FUNCTION public.desk_cleanup_expired(p_done_job_retention interval)
RETURNS TABLE (sessions_deleted bigint, jobs_deleted bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    v_sessions bigint;
    v_jobs bigint;
BEGIN
    DELETE FROM public.sessions WHERE expires_at <= now();
    GET DIAGNOSTICS v_sessions = ROW_COUNT;
    DELETE FROM public.jobs
    WHERE status = 'done'
      AND created_at <= now() - coalesce(p_done_job_retention, interval '30 days');
    GET DIAGNOSTICS v_jobs = ROW_COUNT;
    RETURN QUERY SELECT v_sessions, v_jobs;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION public.desk_cleanup_expired(interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_cleanup_expired(interval) TO oryn_desk_app;
ALTER FUNCTION public.desk_cleanup_expired(interval) OWNER TO oryn_desk_system;
-- The definer runs as oryn_desk_system, which needs DELETE on these two
-- tables (the app role already has it; the system role did not).
GRANT DELETE ON sessions, jobs TO oryn_desk_system;

-- +goose Down
REVOKE DELETE ON sessions, jobs FROM oryn_desk_system;
REVOKE ALL ON FUNCTION public.desk_cleanup_expired(interval) FROM oryn_desk_app;
DROP FUNCTION public.desk_cleanup_expired(interval);
DROP INDEX action_items_tenant_conversation_created_idx;
DROP INDEX drafts_tenant_conversation_created_idx;
DROP INDEX messages_tenant_conversation_created_idx;
