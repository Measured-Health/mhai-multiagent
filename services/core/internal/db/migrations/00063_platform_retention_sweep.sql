-- The platform retention sweep (platform operations design §9; 00062's
-- periods; docs/designs/2026-11-28-platform-retention-sweep.md).
-- NUMBERED 00063: 00062 is the platform settings.
--
-- Nothing here runs by itself. Core's retention loop (internal/retention)
-- calls mhai_retention_sweep once a day, only with CORE_RETENTION_SWEEP set
-- to report or delete (off by default), as mhai_retention with one
-- hospital set per transaction. What each type covers, past its period:
--
--   records              a consultation: clinical_decisions by created_at,
--                        with its question (clinical_queries), its
--                        hga_evaluations and (ON DELETE CASCADE) its
--                        cancellation. Kept while anything references it:
--                        a correction or feedback on it (feedback_events,
--                        any status) or an audit fact not yet drained
--                        (intelligence_audit_outbox).
--   pending_corrections  feedback_events still pending_review, by
--                        created_at. Kept while the learning-data buffer, a
--                        message or a live job names it.
--   documents            counted only, never deleted here: the documents
--                        service's own sweep deletes the stored objects and
--                        keys (documents design §6.3,
--                        DOCUMENTS_RETENTION_SWEEP).
--   audit_log            counted only (this hospital's rows), never
--                        deleted: the chain is verified from its first row
--                        (no signed checkpoints yet), so removing old rows
--                        would break every later check.
--
-- A hospital with an open legal hold (whole hospital: holds have no scope
-- yet) deletes nothing: the sweep takes the hold lock shared
-- (emr_hold_check, as every deleting definer does), so a hold placed while
-- it runs waits for its batch to commit, and the next batch sees it. The
-- clean-up pause (platform_retention_pause) stops every deletion. No
-- hospital-level retention override exists (hospital_settings has none).
--
-- Deletion is refused by the database unless the caller names the privacy
-- sign-off's reference and the period that was signed off, and the type's
-- period is still at least that long (a period shortened after the
-- sign-off deletes nothing until it is confirmed again). It deletes at
-- most p_cap rows a call, oldest first; a repeat finds only what is left,
-- so a crashed run resumes where it stopped.
--
-- Roles:
--   mhai_retention  NOLOGIN, new: core's loop (core's login reaches it by
--                   SET ROLE only). EXECUTE on the two definers below, its
--                   run rows, the periods' days, and its audit append
--                   (platform.retention_swept, its hospital, no actor).
--                   Nothing else: no clinical table.
--   mhai_platform   SELECT on the run rows, for the settings reply's
--                   last_run.
--
-- platform_retention_runs: one row per type and run (counts, the mode, the
-- period and the sign-off reference used; never a row id or patient data).

-- +goose Up

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mhai_retention') THEN
        CREATE ROLE mhai_retention NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION;
    END IF;
END
$$;
-- +goose StatementEnd
GRANT mhai_retention TO mhai_app WITH INHERIT FALSE;

------------------------------------------------------------------------
-- Runs.
------------------------------------------------------------------------
CREATE TABLE platform_retention_runs (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    type            text NOT NULL REFERENCES platform_retention (type),
    mode            text NOT NULL CHECK (mode IN ('report', 'delete')),
    days            integer NOT NULL CHECK (days BETWEEN 1 AND 36500),
    -- The privacy sign-off's document reference (delete only), never a name.
    signoff         text CHECK (signoff ~ '^[A-Z]{2,8}-[0-9]{4}-[0-9]{2,8}$'),
    started_at      timestamptz NOT NULL DEFAULT now(),
    finished_at     timestamptz,
    ok              boolean,
    paused          boolean NOT NULL DEFAULT false,
    due             bigint NOT NULL DEFAULT 0 CHECK (due >= 0),
    deleted         bigint NOT NULL DEFAULT 0 CHECK (deleted >= 0),
    kept_for_holds  bigint NOT NULL DEFAULT 0 CHECK (kept_for_holds >= 0),
    kept_referenced bigint NOT NULL DEFAULT 0 CHECK (kept_referenced >= 0),
    CONSTRAINT platform_retention_runs_signoff CHECK ((mode = 'delete') = (signoff IS NOT NULL)),
    CONSTRAINT platform_retention_runs_report CHECK (mode = 'delete' OR deleted = 0),
    CONSTRAINT platform_retention_runs_finished CHECK ((finished_at IS NULL) = (ok IS NULL)
                                                      AND (finished_at IS NULL OR finished_at >= started_at))
);
CREATE INDEX platform_retention_runs_latest ON platform_retention_runs (type, started_at DESC);
ALTER TABLE platform_retention_runs OWNER TO mhai_migrate;
ALTER TABLE platform_retention_runs ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
GRANT SELECT, INSERT (type, mode, days, signoff),
    UPDATE (finished_at, ok, paused, due, deleted, kept_for_holds, kept_referenced) ON platform_retention_runs TO mhai_retention;
CREATE POLICY retention_all ON platform_retention_runs TO mhai_retention USING (true) WITH CHECK (true);
-- A finished run never changes again.
CREATE POLICY retention_open_only ON platform_retention_runs AS RESTRICTIVE FOR UPDATE TO mhai_retention
    USING (finished_at IS NULL) WITH CHECK (true);
GRANT SELECT ON platform_retention_runs TO mhai_platform;
CREATE POLICY platform_read ON platform_retention_runs FOR SELECT TO mhai_platform USING (true);

-- The loop reads the periods it checks the sign-off against.
GRANT SELECT (type, days) ON platform_retention TO mhai_retention;
CREATE POLICY retention_read ON platform_retention FOR SELECT TO mhai_retention USING (true);

------------------------------------------------------------------------
-- The owner's reads and deletes, bound to the hospital the definer runs
-- for (mhai.hospital_id) and to the sweep definer itself: its SET clause
-- sets mhai.retention to 'sweep' for its own run only, so no other
-- definer owned by mhai_migrate gains a row by these policies.
------------------------------------------------------------------------
CREATE POLICY retention_owner_read ON platform_retention FOR SELECT TO mhai_migrate USING (true);
CREATE POLICY retention_owner_read ON platform_retention_pause FOR SELECT TO mhai_migrate USING (true);
CREATE POLICY retention_read ON clinical_queries FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_delete ON clinical_queries FOR DELETE TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
-- (clinical_decisions' and feedback_events' reads are 00062's
-- retention_preview_read, bound the same way.)
CREATE POLICY retention_delete ON clinical_decisions FOR DELETE TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_read ON hga_evaluations FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_delete ON hga_evaluations FOR DELETE TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_delete ON feedback_events FOR DELETE TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND status = 'pending_review'
           AND current_setting('mhai.retention', true) = 'sweep');
-- What keeps a row (read only, for the NOT EXISTS checks).
CREATE POLICY retention_read ON intelligence_audit_outbox FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_read ON feedback_buffer FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_read ON message_outbox FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_read ON jobs FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_read ON documents FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');

------------------------------------------------------------------------
-- The definers.
------------------------------------------------------------------------

-- Every hospital: the loop visits each in a transaction of its own.
-- +goose StatementBegin
CREATE FUNCTION mhai_retention_hospitals() RETURNS SETOF uuid
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT h.id FROM public.hospitals h ORDER BY h.id
$$;
-- +goose StatementEnd

-- One pass of type p_type for the caller's hospital (mhai.hospital_id).
-- p_mode 'report' counts; 'delete' also deletes at most p_cap (1 to
-- 10000) of the rows due, oldest first, and only with p_signoff (the
-- privacy sign-off's reference) and p_confirmed_days (the period it signed
-- off) no longer than the type's period now. Returns counts only:
--   days, held, paused, excluded (a type this sweep never deletes),
--   due (past the period and nothing keeps it; under a hold, 0),
--   kept_for_holds (past the period, in a hospital on hold),
--   kept_referenced (past the period, kept because something names it),
--   deleted, more (this pass hit the cap).
-- +goose StatementBegin
CREATE FUNCTION mhai_retention_sweep(p_type text, p_mode text, p_cap integer, p_signoff text, p_confirmed_days integer)
    RETURNS jsonb
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.retention = 'sweep'
    AS $$
DECLARE
    hid      uuid := public.mhai_current_hospital();
    d        integer;
    before   timestamptz;
    held     boolean;
    paused   boolean := false;
    excluded boolean := p_type IN ('documents', 'audit_log');
    n_due    bigint := 0;
    n_past   bigint := 0;
    n_del    bigint := 0;
    lim      integer;
    dids     uuid[];
    qids     uuid[];
BEGIN
    IF hid IS NULL THEN
        RAISE EXCEPTION USING ERRCODE = 'no_data_found', MESSAGE = 'mhai_retention_sweep: no hospital';
    END IF;
    IF p_type IS NULL OR p_type NOT IN ('records', 'documents', 'pending_corrections', 'audit_log')
       OR p_mode IS NULL OR p_mode NOT IN ('report', 'delete')
       OR p_cap IS NULL OR p_cap < 1 OR p_cap > 10000 THEN
        RAISE EXCEPTION USING ERRCODE = 'invalid_parameter_value', MESSAGE = 'mhai_retention_sweep: bad type, mode or cap';
    END IF;
    lim := p_cap;
    SELECT r.days INTO d FROM public.platform_retention r WHERE r.type = p_type;
    IF d IS NULL THEN
        RAISE EXCEPTION USING ERRCODE = 'no_data_found', MESSAGE = 'mhai_retention_sweep: no period';
    END IF;
    IF p_mode = 'delete' AND (p_signoff IS NULL OR p_signoff !~ '^[A-Z]{2,8}-[0-9]{4}-[0-9]{2,8}$'
                              OR p_confirmed_days IS NULL OR d < p_confirmed_days) THEN
        RAISE EXCEPTION USING ERRCODE = 'insufficient_privilege',
            MESSAGE = 'mhai_retention_sweep: deletion needs the privacy sign-off of this period';
    END IF;
    before := now() - make_interval(days => d);
    -- The hold lock, shared, before the hold is read (as every deleting
    -- definer): a hold placed meanwhile waits for this transaction.
    held := public.emr_hold_check(hid);
    SELECT p.paused INTO paused FROM public.platform_retention_pause p;
    paused := coalesce(paused, false);

    -- Everything past the period, then what nothing keeps.
    IF p_type = 'records' THEN
        SELECT count(*) INTO n_past FROM public.clinical_decisions c WHERE c.hospital_id = hid AND c.created_at < before;
        SELECT count(*) INTO n_due FROM public.clinical_decisions c
        WHERE c.hospital_id = hid AND c.created_at < before
          AND NOT EXISTS (SELECT 1 FROM public.feedback_events f WHERE f.hospital_id = hid AND f.query_id = c.query_id)
          AND NOT EXISTS (SELECT 1 FROM public.intelligence_audit_outbox o WHERE o.hospital_id = hid AND o.query_id = c.query_id);
    ELSIF p_type = 'pending_corrections' THEN
        SELECT count(*) INTO n_past FROM public.feedback_events f
        WHERE f.hospital_id = hid AND f.status = 'pending_review' AND f.created_at < before;
        SELECT count(*) INTO n_due FROM public.feedback_events f
        WHERE f.hospital_id = hid AND f.status = 'pending_review' AND f.created_at < before
          AND NOT EXISTS (SELECT 1 FROM public.feedback_buffer b WHERE b.hospital_id = hid AND b.correction_id = f.id)
          AND NOT EXISTS (SELECT 1 FROM public.message_outbox m WHERE m.hospital_id = hid AND m.subject_id = f.id)
          AND NOT EXISTS (SELECT 1 FROM public.jobs j WHERE j.hospital_id = hid AND j.subject_id = f.id
                                                      AND j.status IN ('queued', 'running'));
    ELSIF p_type = 'documents' THEN
        SELECT count(*) INTO n_past FROM public.documents x
        WHERE x.hospital_id = hid AND x.status <> 'purged' AND x.received_at < before;
        n_due := n_past;
    ELSE
        SELECT count(*) INTO n_past FROM public.audit_log a WHERE a.hospital_id = hid AND a.ts < before;
        n_due := n_past;
    END IF;

    IF held THEN
        RETURN jsonb_build_object('days', d, 'held', true, 'paused', paused, 'excluded', excluded, 'due', 0,
                                  'kept_for_holds', n_past, 'kept_referenced', 0, 'deleted', 0, 'more', false);
    END IF;

    IF p_mode = 'delete' AND NOT paused AND NOT excluded AND n_due > 0 THEN
        IF p_type = 'records' THEN
            SELECT coalesce(array_agg(x.id), '{}'), coalesce(array_agg(x.query_id) FILTER (WHERE x.query_id IS NOT NULL), '{}')
            INTO dids, qids
            FROM (SELECT c.id, c.query_id FROM public.clinical_decisions c
                  WHERE c.hospital_id = hid AND c.created_at < before
                    AND NOT EXISTS (SELECT 1 FROM public.feedback_events f WHERE f.hospital_id = hid AND f.query_id = c.query_id)
                    AND NOT EXISTS (SELECT 1 FROM public.intelligence_audit_outbox o
                                    WHERE o.hospital_id = hid AND o.query_id = c.query_id)
                  ORDER BY c.created_at, c.id LIMIT lim) x;
            DELETE FROM public.hga_evaluations g WHERE g.hospital_id = hid AND g.query_id = ANY (qids);
            DELETE FROM public.clinical_decisions c WHERE c.hospital_id = hid AND c.id = ANY (dids);
            GET DIAGNOSTICS n_del = ROW_COUNT;
            -- The question goes with its answer (its cancellation by CASCADE).
            DELETE FROM public.clinical_queries q WHERE q.hospital_id = hid AND q.id = ANY (qids);
        ELSE
            WITH f AS (
                DELETE FROM public.feedback_events f
                WHERE f.hospital_id = hid AND f.id IN (
                    SELECT x.id FROM public.feedback_events x
                    WHERE x.hospital_id = hid AND x.status = 'pending_review' AND x.created_at < before
                      AND NOT EXISTS (SELECT 1 FROM public.feedback_buffer b WHERE b.hospital_id = hid AND b.correction_id = x.id)
                      AND NOT EXISTS (SELECT 1 FROM public.message_outbox m WHERE m.hospital_id = hid AND m.subject_id = x.id)
                      AND NOT EXISTS (SELECT 1 FROM public.jobs j WHERE j.hospital_id = hid AND j.subject_id = x.id
                                                                  AND j.status IN ('queued', 'running'))
                    ORDER BY x.created_at, x.id LIMIT lim)
                RETURNING f.id
            )
            SELECT count(*) INTO n_del FROM f;
        END IF;
    END IF;

    RETURN jsonb_build_object('days', d, 'held', false, 'paused', paused, 'excluded', excluded, 'due', n_due,
                              'kept_for_holds', 0, 'kept_referenced', n_past - n_due, 'deleted', n_del,
                              'more', n_del >= lim);
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE
    f text;
BEGIN
    FOREACH f IN ARRAY ARRAY['mhai_retention_hospitals()', 'mhai_retention_sweep(text, text, integer, text, integer)'] LOOP
        EXECUTE format('ALTER FUNCTION public.%s OWNER TO mhai_migrate', f);
        EXECUTE format('REVOKE ALL ON FUNCTION public.%s FROM PUBLIC', f);
        EXECUTE format('GRANT EXECUTE ON FUNCTION public.%s TO mhai_retention', f);
    END LOOP;
END
$$;
-- +goose StatementEnd

------------------------------------------------------------------------
-- The audit append: its hospital, no actor, its one action.
------------------------------------------------------------------------
GRANT INSERT ON audit_log TO mhai_retention;
GRANT USAGE ON SEQUENCE audit_log_id_seq TO mhai_retention;
GRANT EXECUTE ON FUNCTION audit_chain_head() TO mhai_retention;
CREATE POLICY retention_append ON audit_log FOR INSERT TO mhai_retention
    WITH CHECK (hospital_id = mhai_current_hospital() AND actor_id IS NULL AND action = 'platform.retention_swept');

-- +goose Down
DROP POLICY retention_append ON audit_log;
REVOKE EXECUTE ON FUNCTION audit_chain_head() FROM mhai_retention;
REVOKE USAGE ON SEQUENCE audit_log_id_seq FROM mhai_retention;
REVOKE INSERT ON audit_log FROM mhai_retention;
DROP FUNCTION mhai_retention_sweep(text, text, integer, text, integer);
DROP FUNCTION mhai_retention_hospitals();
DROP POLICY retention_read ON documents;
DROP POLICY retention_read ON jobs;
DROP POLICY retention_read ON message_outbox;
DROP POLICY retention_read ON feedback_buffer;
DROP POLICY retention_read ON intelligence_audit_outbox;
DROP POLICY retention_delete ON feedback_events;
DROP POLICY retention_delete ON hga_evaluations;
DROP POLICY retention_read ON hga_evaluations;
DROP POLICY retention_delete ON clinical_decisions;
DROP POLICY retention_delete ON clinical_queries;
DROP POLICY retention_read ON clinical_queries;
DROP POLICY retention_owner_read ON platform_retention_pause;
DROP POLICY retention_owner_read ON platform_retention;
DROP POLICY retention_read ON platform_retention;
REVOKE SELECT (type, days) ON platform_retention FROM mhai_retention;
DROP TABLE platform_retention_runs;
REVOKE mhai_retention FROM mhai_app;
