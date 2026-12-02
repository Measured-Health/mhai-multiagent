-- Live progress while a clinician waits for an answer
-- (docs/specs/2026-12-01-analysis-progress-design.md).
--
-- 1. The pipeline's progress, as a closed set and integers only. Three
--    columns on clinical_queries, written by the worker (mhai_worker) while
--    its claim owns the row:
--      progress_step   one of six step names (the CHECK below), or null
--      progress_done   claims checked so far (checking_claims only)
--      progress_total  claims to check (1 to 200)
--    No free text can be stored, so nothing of the draft answer can reach
--    the clinician before the checks finish. Core checks the same set again
--    on the way out (queries.statusOut). The worker's existing column grant
--    gains the three columns; nobody else can write them.
--    A trigger clears them whenever the status or attempts change (a claim,
--    a re-claim, a completion, a failure, a platform retry), so a step of an
--    earlier attempt is never shown for a new one.
--
-- 2. The queue position: mhai_queue_ahead(query id), SECURITY DEFINER,
--    owned by mhai_queue_reader (a role of its own, as 00015's
--    mhai_health_reader), executable by mhai_gateway only. For a question of
--    the transaction's own hospital (mhai.hospital_id) that is still queued,
--    it counts the questions ahead of it in the one pipeline queue (every
--    hospital's: the worker is shared): running ones, and queued ones made
--    before it that are not past their deadline. It stops counting at 3, so
--    it returns 0, 1, 2 or 3 ("3 or more"), and null for anything else
--    (another hospital's id, no such id, not queued). Never an id, a
--    hospital, a user or a time. mhai_queue_reader holds SELECT on five
--    columns of clinical_queries (no question, no patient data), and one
--    policy shows it the rows in flight only.
--
-- A partial index keeps the count to the rows in flight.

-- +goose Up

ALTER TABLE clinical_queries
    ADD COLUMN progress_step  text,
    ADD COLUMN progress_done  smallint,
    ADD COLUMN progress_total smallint,
    ADD CONSTRAINT clinical_queries_progress_step_check
        CHECK (progress_step IS NULL OR progress_step IN
               ('preparing', 'finding_passages', 'writing', 'checking_claims', 'rewriting_claim', 'finishing')),
    ADD CONSTRAINT clinical_queries_progress_counts_check
        CHECK ((progress_done IS NULL AND progress_total IS NULL)
               OR (progress_step = 'checking_claims'
                   AND progress_total BETWEEN 1 AND 200
                   AND progress_done BETWEEN 0 AND progress_total));

GRANT UPDATE (progress_step, progress_done, progress_total) ON clinical_queries TO mhai_worker;

-- +goose StatementBegin
CREATE FUNCTION mhai_query_progress_reset() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    NEW.progress_step := NULL;
    NEW.progress_done := NULL;
    NEW.progress_total := NULL;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_query_progress_reset() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_query_progress_reset() FROM PUBLIC;
CREATE TRIGGER clinical_queries_progress_reset BEFORE UPDATE ON clinical_queries
    FOR EACH ROW
    WHEN (NEW.status IS DISTINCT FROM OLD.status OR NEW.attempts IS DISTINCT FROM OLD.attempts)
    EXECUTE FUNCTION mhai_query_progress_reset();

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mhai_queue_reader') THEN
        CREATE ROLE mhai_queue_reader NOLOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
    END IF;
    ALTER ROLE mhai_queue_reader NOLOGIN NOINHERIT NOCREATEDB NOCREATEROLE;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mhai_queue_reader'
               AND (rolsuper OR rolbypassrls OR rolreplication)) THEN
        ALTER ROLE mhai_queue_reader NOSUPERUSER NOBYPASSRLS NOREPLICATION;
    END IF;
    -- Nobody may already act as it: its policy opens every hospital's rows in flight.
    IF EXISTS (SELECT 1 FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid
               WHERE r.rolname = 'mhai_queue_reader') THEN
        RAISE EXCEPTION USING ERRCODE = 'object_in_use',
            MESSAGE = '00068: mhai_queue_reader already has members; remove them first';
    END IF;
    IF NOT pg_has_role(current_user, 'mhai_queue_reader', 'MEMBER') THEN
        EXECUTE format('GRANT mhai_queue_reader TO %I', current_user);
        PERFORM set_config('mhai.queue_reader_granted', 'yes', false);
    END IF;
END
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA public TO mhai_queue_reader;
GRANT SELECT (id, hospital_id, status, created_at, deadline_at) ON clinical_queries TO mhai_queue_reader;
CREATE POLICY queue_read ON clinical_queries FOR SELECT TO mhai_queue_reader
    USING (status IN ('queued', 'running'));

CREATE INDEX clinical_queries_in_flight_idx ON clinical_queries (created_at, id)
    WHERE status IN ('queued', 'running');

-- +goose StatementBegin
CREATE FUNCTION mhai_queue_ahead(p_query uuid)
    RETURNS smallint
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
DECLARE
    v_hospital uuid;
    v_created timestamptz;
    v_ahead smallint;
BEGIN
    v_hospital := NULLIF(pg_catalog.current_setting('mhai.hospital_id', true), '')::uuid;
    IF p_query IS NULL OR v_hospital IS NULL THEN
        RETURN NULL;
    END IF;
    SELECT q.created_at INTO v_created
    FROM public.clinical_queries q
    WHERE q.id = p_query AND q.hospital_id = v_hospital AND q.status = 'queued';
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    SELECT count(*)::smallint INTO v_ahead FROM (
        SELECT 1
        FROM public.clinical_queries c
        WHERE c.status IN ('queued', 'running')
          AND c.id <> p_query
          AND COALESCE(c.deadline_at, c.created_at + interval '10 minutes') > now()
          AND (c.status = 'running'
               OR c.created_at < v_created
               OR (c.created_at = v_created AND c.id < p_query))
        LIMIT 3
    ) s;
    RETURN v_ahead;
END
$$;
-- +goose StatementEnd

ALTER FUNCTION mhai_queue_ahead(uuid) OWNER TO mhai_queue_reader;
REVOKE ALL ON FUNCTION mhai_queue_ahead(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_queue_ahead(uuid) TO mhai_gateway;

-- +goose StatementBegin
DO $$
BEGIN
    IF current_setting('mhai.queue_reader_granted', true) = 'yes' THEN
        EXECUTE format('REVOKE mhai_queue_reader FROM %I', current_user);
        PERFORM set_config('mhai.queue_reader_granted', '', false);
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT pg_has_role(current_user, 'mhai_queue_reader', 'MEMBER') THEN
        EXECUTE format('GRANT mhai_queue_reader TO %I', current_user);
        PERFORM set_config('mhai.queue_reader_granted', 'yes', false);
    END IF;
END
$$;
-- +goose StatementEnd
DROP FUNCTION mhai_queue_ahead(uuid);
DROP INDEX clinical_queries_in_flight_idx;
DROP POLICY queue_read ON clinical_queries;
REVOKE ALL ON clinical_queries FROM mhai_queue_reader;
REVOKE USAGE ON SCHEMA public FROM mhai_queue_reader;
-- +goose StatementBegin
DO $$
BEGIN
    IF current_setting('mhai.queue_reader_granted', true) = 'yes' THEN
        EXECUTE format('REVOKE mhai_queue_reader FROM %I', current_user);
        PERFORM set_config('mhai.queue_reader_granted', '', false);
    END IF;
END
$$;
-- +goose StatementEnd

DROP TRIGGER clinical_queries_progress_reset ON clinical_queries;
DROP FUNCTION mhai_query_progress_reset();
REVOKE UPDATE (progress_step, progress_done, progress_total) ON clinical_queries FROM mhai_worker;
ALTER TABLE clinical_queries
    DROP CONSTRAINT clinical_queries_progress_counts_check,
    DROP CONSTRAINT clinical_queries_progress_step_check,
    DROP COLUMN progress_total,
    DROP COLUMN progress_done,
    DROP COLUMN progress_step;
