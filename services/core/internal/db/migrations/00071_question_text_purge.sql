-- Question and answer text deleted after 24 hours (owner decision, 10 Dec
-- 2026; docs/designs/2026-12-10-question-text-24h.md).
-- NUMBERED 00071: 00070 is the notes input switch.
--
-- The text of a clinical question and its answer is overwritten 24 hours
-- (CORE_QUESTION_TEXT_TTL, at most 24 h) after the answer; the rows stay as
-- the six-year record (time, user, hospital, outcome, decision, scores,
-- guard reason codes, cited source ids). Nothing is deleted here.
--
--   clinical_queries    clinical_question := '' (NOT NULL), patient_data_json
--                       := NULL (the case, a clarification turn's answers);
--                       text_purged_at (new) records when.
--   clinical_decisions  diagnosis, response_text, masked_question,
--                       masked_patient_json := NULL; guardrail_report_json
--                       rebuilt from an allow-list of code and count keys
--                       (mhai_report_without_text), each citation check
--                       without its claim_text.
--   feedback_events     reason, corrected_diagnosis, rejection_note := NULL
--                       on a correction no longer pending; text_purged_at.
--
-- A turn is due when it is finished and the latest of created_at,
-- completed_at, failed_at and its decision's created_at is older than the
-- age core passes. It is kept while:
--   - its hospital has an open legal hold (emr_hold_check, the hold lock
--     shared first, as every deleting definer);
--   - a turn of its consultation is queued or running (a follow-up keeps
--     its context until it finishes);
--   - a correction on it, or on a later turn of its consultation, is
--     pending_review, or was approved or rejected less than the age ago.
-- The first turn of each consultation is locked FOR UPDATE SKIP LOCKED
-- before any of its turns is purged: core's POST /queries/{id}/turns takes
-- the same lock, so no turn is added between the check and the purge.
--
-- The platform clean-up pause (platform_retention_pause) does not apply:
-- this is a promise to the hospital, separate from the six-year sweep and
-- its H5 gate (00063). A legal hold is how a hospital's text is kept.
--
-- Roles:
--   mhai_retention  EXECUTE on mhai_question_text_purge; its audit append
--                   (platform.question_text_purged, its hospital, no
--                   actor). Still no table grant.
--   mhai_jobs       SELECT (text_purged_at) on clinical_queries: retry
--                   skips a purged question.
--
-- Backstops: a purged question stays finished (CHECK), has no text (CHECK)
-- and is never un-purged (trigger); a purged correction is final (the
-- transition check) and a purge-shaped update of feedback_events changes
-- nothing but its text and text_purged_at.

-- +goose Up

ALTER TABLE clinical_queries
    ADD COLUMN text_purged_at timestamptz,
    ADD CONSTRAINT clinical_queries_purged_finished
        CHECK (text_purged_at IS NULL OR status IN ('completed', 'failed', 'cancelled')),
    ADD CONSTRAINT clinical_queries_purged_no_text
        CHECK (text_purged_at IS NULL OR (clinical_question = '' AND patient_data_json IS NULL));
GRANT SELECT (text_purged_at) ON clinical_queries TO mhai_jobs;
-- What the purge looks for: the few rows not yet purged.
CREATE INDEX clinical_queries_text_unpurged ON clinical_queries (hospital_id, thread_id)
    WHERE text_purged_at IS NULL;

ALTER TABLE feedback_events
    ADD COLUMN text_purged_at timestamptz,
    ADD CONSTRAINT feedback_events_purged_no_text
        CHECK (text_purged_at IS NULL
               OR (reason IS NULL AND corrected_diagnosis IS NULL AND rejection_note IS NULL
                   AND status <> 'pending_review'));

-- A purged question is never un-purged.
-- +goose StatementBegin
CREATE FUNCTION mhai_query_purge_final() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    RAISE EXCEPTION USING ERRCODE = 'check_violation',
        MESSAGE = 'clinical_queries: purged text stays purged';
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_query_purge_final() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_query_purge_final() FROM PUBLIC;
CREATE TRIGGER clinical_queries_purge_final BEFORE UPDATE OF text_purged_at ON clinical_queries
    FOR EACH ROW WHEN (OLD.text_purged_at IS NOT NULL AND NEW.text_purged_at IS DISTINCT FROM OLD.text_purged_at)
    EXECUTE FUNCTION mhai_query_purge_final();

-- feedback_events: the transition check (00011, last replaced in 00064)
-- runs for every insert and update but a purge; a purge-shaped update
-- (text_purged_at set for the first time) runs this check instead.
-- +goose StatementBegin
CREATE FUNCTION mhai_feedback_purge_check() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    IF current_setting('mhai.text_purge', true) IS DISTINCT FROM 'on'
       OR OLD.status = 'pending_review'
       OR NEW.reason IS NOT NULL OR NEW.corrected_diagnosis IS NOT NULL OR NEW.rejection_note IS NOT NULL
       OR NEW.id IS DISTINCT FROM OLD.id
       OR NEW.hospital_id IS DISTINCT FROM OLD.hospital_id
       OR NEW.query_id IS DISTINCT FROM OLD.query_id
       OR NEW.submitted_by IS DISTINCT FROM OLD.submitted_by
       OR NEW.action IS DISTINCT FROM OLD.action
       OR NEW.status IS DISTINCT FROM OLD.status
       OR NEW.decided_by IS DISTINCT FROM OLD.decided_by
       OR NEW.decided_at IS DISTINCT FROM OLD.decided_at
       OR NEW.rejection_code IS DISTINCT FROM OLD.rejection_code
       OR NEW.client_created_at IS DISTINCT FROM OLD.client_created_at
       OR NEW.request_id IS DISTINCT FROM OLD.request_id
       OR NEW.assigned_to IS DISTINCT FROM OLD.assigned_to
       OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: a purge only removes the text of a decided correction';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_feedback_purge_check() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_feedback_purge_check() FROM PUBLIC;

-- The update trigger keeps the name feedback_transition_check.
DROP TRIGGER feedback_transition_check ON feedback_events;
CREATE TRIGGER feedback_transition_check_insert BEFORE INSERT ON feedback_events
    FOR EACH ROW EXECUTE FUNCTION mhai_feedback_transition_check();
CREATE TRIGGER feedback_transition_check BEFORE UPDATE ON feedback_events
    FOR EACH ROW WHEN (NOT (OLD.text_purged_at IS NULL AND NEW.text_purged_at IS NOT NULL))
    EXECUTE FUNCTION mhai_feedback_transition_check();
CREATE TRIGGER feedback_purge_check BEFORE UPDATE ON feedback_events
    FOR EACH ROW WHEN (OLD.text_purged_at IS NULL AND NEW.text_purged_at IS NOT NULL)
    EXECUTE FUNCTION mhai_feedback_purge_check();

------------------------------------------------------------------------
-- The report without text: an allow-list of code and count keys; each
-- citation check keeps six code fields (never claim_text). Anything else,
-- a key added later included, is dropped.
------------------------------------------------------------------------
-- +goose StatementBegin
CREATE FUNCTION mhai_report_without_text(r jsonb) RETURNS jsonb
    LANGUAGE sql IMMUTABLE
    SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT CASE WHEN r IS NULL OR jsonb_typeof(r) <> 'object' THEN NULL ELSE
        (SELECT coalesce(jsonb_object_agg(e.k, e.v), '{}'::jsonb)
         FROM jsonb_each(r) AS e(k, v)
         WHERE e.k IN ('failed_agents', 'model_used', 'guard_reasons', 'guard_rules', 'support_gate',
                       'cloud_outcome', 'tokens_in', 'tokens_out', 'shadow_clarify', 'thread_turns_dropped',
                       'changed_from_earlier'))
        || CASE WHEN jsonb_typeof(r -> 'flags') = 'array' THEN jsonb_build_object('flags',
               (SELECT coalesce(jsonb_agg(f.v ORDER BY f.o), '[]'::jsonb)
                FROM jsonb_array_elements(r -> 'flags') WITH ORDINALITY AS f(v, o)
                WHERE jsonb_typeof(f.v) = 'array'
                  AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(f.v) AS x(s)
                                  WHERE jsonb_typeof(x.s) <> 'string' OR x.s #>> '{}' !~ '^[a-z0-9_]{1,32}$')))
           ELSE '{}'::jsonb END
        || CASE WHEN jsonb_typeof(r -> 'citation_checks') = 'array' THEN jsonb_build_object('citation_checks',
               (SELECT coalesce(jsonb_agg(
                        (SELECT coalesce(jsonb_object_agg(x.k, x.v), '{}'::jsonb) FROM jsonb_each(c.v) AS x(k, v)
                         WHERE x.k IN ('chunk_id', 'claim_index', 'nli_label', 'nli_confidence', 'action', 'reason'))
                        ORDER BY c.o), '[]'::jsonb)
                FROM jsonb_array_elements(r -> 'citation_checks') WITH ORDINALITY AS c(v, o)
                WHERE jsonb_typeof(c.v) = 'object'))
           ELSE '{}'::jsonb END
    END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_report_without_text(jsonb) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_report_without_text(jsonb) FROM PUBLIC;

------------------------------------------------------------------------
-- The owner's reads and updates, bound to the hospital the definer runs
-- for and to the definer's own setting (mhai.text_purge, set only by its
-- SET clause), as 00063's are to mhai.retention.
------------------------------------------------------------------------
CREATE POLICY text_purge_read ON clinical_queries FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on');
CREATE POLICY text_purge_update ON clinical_queries FOR UPDATE TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on')
    WITH CHECK (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on');
CREATE POLICY text_purge_read ON clinical_decisions FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on');
CREATE POLICY text_purge_update ON clinical_decisions FOR UPDATE TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on')
    WITH CHECK (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on');
CREATE POLICY text_purge_read ON feedback_events FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on');
CREATE POLICY text_purge_update ON feedback_events FOR UPDATE TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on'
           AND status <> 'pending_review')
    WITH CHECK (hospital_id = mhai_current_hospital() AND current_setting('mhai.text_purge', true) = 'on');

------------------------------------------------------------------------
-- The definer. One pass for the caller's hospital (mhai.hospital_id):
-- purges at most p_cap turns whose text is older than p_age_seconds
-- (1800 to 86400), oldest first. Returns counts only:
--   held, past (finished, unpurged, older than the age), purged,
--   corrections_purged, kept_pending_review, kept_in_flight,
--   kept_for_holds, more (this pass hit the cap).
------------------------------------------------------------------------
-- +goose StatementBegin
CREATE FUNCTION mhai_question_text_purge(p_age_seconds integer, p_cap integer)
    RETURNS jsonb
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.text_purge = 'on'
    AS $$
DECLARE
    hid       uuid := public.mhai_current_hospital();
    cutoff    timestamptz;
    held      boolean;
    n_past    bigint := 0;
    n_live    bigint := 0;
    n_pending bigint := 0;
    n_purged  bigint := 0;
    n_fb      bigint := 0;
    roots     uuid[];
    qids      uuid[];
BEGIN
    IF hid IS NULL THEN
        RAISE EXCEPTION USING ERRCODE = 'no_data_found', MESSAGE = 'mhai_question_text_purge: no hospital';
    END IF;
    IF p_age_seconds IS NULL OR p_age_seconds < 1800 OR p_age_seconds > 86400
       OR p_cap IS NULL OR p_cap < 1 OR p_cap > 10000 THEN
        RAISE EXCEPTION USING ERRCODE = 'invalid_parameter_value', MESSAGE = 'mhai_question_text_purge: bad age or cap';
    END IF;
    cutoff := now() - make_interval(secs => p_age_seconds);
    -- The hold lock, shared, before the hold is read.
    held := public.emr_hold_check(hid);

    -- Every finished turn past the age, and what keeps it.
    SELECT count(*),
           count(*) FILTER (WHERE x.live),
           count(*) FILTER (WHERE NOT x.live AND x.pending)
    INTO n_past, n_live, n_pending
    FROM (SELECT
              EXISTS (SELECT 1 FROM public.clinical_queries t
                      WHERE t.hospital_id = hid AND t.thread_id = q.thread_id
                        AND t.status IN ('queued', 'running')) AS live,
              EXISTS (SELECT 1 FROM public.feedback_events f
                      JOIN public.clinical_queries t ON t.id = f.query_id AND t.hospital_id = f.hospital_id
                      WHERE f.hospital_id = hid AND t.thread_id = q.thread_id AND t.turn_no >= q.turn_no
                        AND f.action = 'correct'
                        AND (f.status = 'pending_review'
                             OR (f.status IN ('approved', 'rejected') AND f.decided_at >= cutoff))) AS pending
          FROM public.clinical_queries q
          LEFT JOIN public.clinical_decisions d ON d.query_id = q.id AND d.hospital_id = q.hospital_id
          WHERE q.hospital_id = hid AND q.text_purged_at IS NULL
            AND q.status IN ('completed', 'failed', 'cancelled')
            AND greatest(q.created_at, q.completed_at, q.failed_at, d.created_at) < cutoff) x;

    IF held THEN
        RETURN jsonb_build_object('held', true, 'past', n_past, 'purged', 0, 'corrections_purged', 0,
                                  'kept_pending_review', 0, 'kept_in_flight', 0, 'kept_for_holds', n_past,
                                  'more', false);
    END IF;

    IF n_past - n_live - n_pending > 0 THEN
        -- The consultations of the oldest due turns nothing keeps (a kept
        -- turn never fills the batch and starves the rest); their first
        -- turns locked as adding a turn locks them (one being added:
        -- skipped until the next pass).
        SELECT coalesce(array_agg(s.id), '{}') INTO roots
        FROM (SELECT r.id FROM public.clinical_queries r
              WHERE r.hospital_id = hid AND r.turn_no = 0
                AND r.id IN (SELECT q.thread_id
                             FROM public.clinical_queries q
                             LEFT JOIN public.clinical_decisions d ON d.query_id = q.id AND d.hospital_id = q.hospital_id
                             WHERE q.hospital_id = hid AND q.text_purged_at IS NULL
                               AND q.status IN ('completed', 'failed', 'cancelled')
                               AND greatest(q.created_at, q.completed_at, q.failed_at, d.created_at) < cutoff
                               AND NOT EXISTS (SELECT 1 FROM public.clinical_queries t
                                               WHERE t.hospital_id = hid AND t.thread_id = q.thread_id
                                                 AND t.status IN ('queued', 'running'))
                               AND NOT EXISTS (SELECT 1 FROM public.feedback_events f
                                               JOIN public.clinical_queries t ON t.id = f.query_id AND t.hospital_id = f.hospital_id
                                               WHERE f.hospital_id = hid AND t.thread_id = q.thread_id AND t.turn_no >= q.turn_no
                                                 AND f.action = 'correct'
                                                 AND (f.status = 'pending_review'
                                                      OR (f.status IN ('approved', 'rejected') AND f.decided_at >= cutoff)))
                             ORDER BY greatest(q.created_at, q.completed_at, q.failed_at, d.created_at), q.id
                             LIMIT p_cap)
              ORDER BY r.id
              FOR UPDATE SKIP LOCKED) s;

        -- Checked again after the locks (a statement of its own: it sees
        -- a turn committed while it waited).
        SELECT coalesce(array_agg(y.id), '{}') INTO qids
        FROM (SELECT q.id
              FROM public.clinical_queries q
              LEFT JOIN public.clinical_decisions d ON d.query_id = q.id AND d.hospital_id = q.hospital_id
              WHERE q.hospital_id = hid AND q.thread_id = ANY (roots) AND q.text_purged_at IS NULL
                AND q.status IN ('completed', 'failed', 'cancelled')
                AND greatest(q.created_at, q.completed_at, q.failed_at, d.created_at) < cutoff
                AND NOT EXISTS (SELECT 1 FROM public.clinical_queries t
                                WHERE t.hospital_id = hid AND t.thread_id = q.thread_id
                                  AND t.status IN ('queued', 'running'))
                AND NOT EXISTS (SELECT 1 FROM public.feedback_events f
                                JOIN public.clinical_queries t ON t.id = f.query_id AND t.hospital_id = f.hospital_id
                                WHERE f.hospital_id = hid AND t.thread_id = q.thread_id AND t.turn_no >= q.turn_no
                                  AND f.action = 'correct'
                                  AND (f.status = 'pending_review'
                                       OR (f.status IN ('approved', 'rejected') AND f.decided_at >= cutoff)))
              ORDER BY greatest(q.created_at, q.completed_at, q.failed_at, d.created_at), q.id
              LIMIT p_cap) y;

        IF cardinality(qids) > 0 THEN
            UPDATE public.clinical_decisions d
            SET diagnosis = NULL, response_text = NULL, masked_question = NULL, masked_patient_json = NULL,
                guardrail_report_json = public.mhai_report_without_text(d.guardrail_report_json)
            WHERE d.hospital_id = hid AND d.query_id = ANY (qids);
            UPDATE public.clinical_queries q
            SET clinical_question = '', patient_data_json = NULL, text_purged_at = now()
            WHERE q.hospital_id = hid AND q.id = ANY (qids);
            GET DIAGNOSTICS n_purged = ROW_COUNT;
            UPDATE public.feedback_events f
            SET reason = NULL, corrected_diagnosis = NULL, rejection_note = NULL, text_purged_at = now()
            WHERE f.hospital_id = hid AND f.query_id = ANY (qids) AND f.action = 'correct'
              AND f.status <> 'pending_review' AND f.text_purged_at IS NULL;
            GET DIAGNOSTICS n_fb = ROW_COUNT;
        END IF;
    END IF;

    RETURN jsonb_build_object('held', false, 'past', n_past, 'purged', n_purged, 'corrections_purged', n_fb,
                              'kept_pending_review', n_pending, 'kept_in_flight', n_live, 'kept_for_holds', 0,
                              'more', n_purged >= p_cap);
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_question_text_purge(integer, integer) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_question_text_purge(integer, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_question_text_purge(integer, integer) TO mhai_retention;

-- The audit append: its hospital, no actor, its one action.
CREATE POLICY retention_text_purge_append ON audit_log FOR INSERT TO mhai_retention
    WITH CHECK (hospital_id = mhai_current_hospital() AND actor_id IS NULL
                AND action = 'platform.question_text_purged');

-- +goose Down
DROP POLICY retention_text_purge_append ON audit_log;
DROP FUNCTION mhai_question_text_purge(integer, integer);
DROP POLICY text_purge_update ON feedback_events;
DROP POLICY text_purge_read ON feedback_events;
DROP POLICY text_purge_update ON clinical_decisions;
DROP POLICY text_purge_read ON clinical_decisions;
DROP POLICY text_purge_update ON clinical_queries;
DROP POLICY text_purge_read ON clinical_queries;
DROP FUNCTION mhai_report_without_text(jsonb);
DROP TRIGGER feedback_purge_check ON feedback_events;
DROP TRIGGER feedback_transition_check ON feedback_events;
DROP TRIGGER feedback_transition_check_insert ON feedback_events;
CREATE TRIGGER feedback_transition_check BEFORE INSERT OR UPDATE ON feedback_events
    FOR EACH ROW EXECUTE FUNCTION mhai_feedback_transition_check();
DROP FUNCTION mhai_feedback_purge_check();
DROP TRIGGER clinical_queries_purge_final ON clinical_queries;
DROP FUNCTION mhai_query_purge_final();
ALTER TABLE feedback_events DROP CONSTRAINT feedback_events_purged_no_text, DROP COLUMN text_purged_at;
DROP INDEX clinical_queries_text_unpurged;
REVOKE SELECT (text_purged_at) ON clinical_queries FROM mhai_jobs;
ALTER TABLE clinical_queries
    DROP CONSTRAINT clinical_queries_purged_no_text,
    DROP CONSTRAINT clinical_queries_purged_finished,
    DROP COLUMN text_purged_at;
