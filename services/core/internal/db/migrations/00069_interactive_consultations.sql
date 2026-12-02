-- Interactive consultations, PR 2: the schema
-- (docs/specs/2026-12-01-interactive-consultations-design.md §5, §19).
-- NUMBERED 00069: 00068 is the query progress.
--
-- 1. A turn is a clinical_queries row (D1). New columns:
--      thread_id    the root's id (a root has thread_id = id); filled by
--                   the lineage trigger for a root, so core's insert of a
--                   single question is unchanged. Existing rows are
--                   backfilled (thread_id = id) and the column is NOT NULL.
--      turn_no      0 for the root; UNIQUE (thread_id, turn_no); 0 to 20 (the
--                   largest choices make 14: 1 + 10 follow-ups + 3 answers).
--      parent_id    the previous turn; null exactly for the root.
--      turn_kind    question (the root), follow_up or clarification.
--      interactive  the hospital's effective position when the row was made
--                   (off, shadow, clarify, clarify_and_follow_ups), computed
--                   here, never taken as asked: the lowest of what core asks
--                   (the deployment switch: anything but a position, or
--                   null, is off) and the hospital's policy, capped at
--                   shadow while the hospital's route is cloud (D18).
--      ic_clarify_rounds, ic_clarify_items
--                   the hospital's effective clarification limits at that
--                   moment (§19.5), null when the position is off. The
--                   worker applies the copy on the row.
--      outcome      answer or needs_info, set at completion; a completion
--                   that names none is an answer (an older worker).
--    One turn in flight per thread (a partial unique index), and the
--    clinician's turns per hour are counted by (created_by, created_at).
--
-- 2. The lineage trigger (BEFORE INSERT, SECURITY DEFINER, owned by
--    mhai_migrate). For a turn (turn_no > 0) it copies patient_id, urgency
--    and category from the root and refuses (23514, constraint
--    clinical_queries_turn_root) unless the root is in the row's hospital,
--    has the same created_by and is completed; the parent is the thread's
--    latest turn and is terminal; turn_no is the parent's + 1; a
--    clarification answers a parent that asked for details; and the
--    effective position allows the kind (a follow-up needs
--    clarify_and_follow_ups, a clarification clarify or more). Core checks
--    all of this first; the trigger means a bug in core can't make a
--    cross-user or out-of-order turn. It is named to fire before 00018's
--    route and 00033's patient check (alphabetical order), so the patient
--    it copies is the one checked.
--
-- 3. clinical_clarifications (§5.3): the catalogue codes a turn asked for.
--    No free-text column exists. mhai_worker inserts seven columns, only for
--    a row it is running; mhai_gateway updates four (who answered, the
--    rating); answered_by never changes once set.
--
-- 4. The worker's completion: completed needs a decision (an answer) or a
--    clarification row (needs_info), matching the outcome. mhai_worker gains
--    UPDATE (outcome) and the outbox gains query.needs_info.
--
-- 5. The switches and limits (§3.3, §19; owner, 2 Dec 2026: on by default).
--    hospital_model_policy gains interactive (default
--    clarify_and_follow_ups: every existing row takes it, and a hospital
--    with no row reads it) and five ceilings (null: none beyond the list).
--    hospital_settings gains the hospital's five chosen limits (defaults:
--    5 follow-ups, 2 rounds, 3 items, 12 hours, 30 turns an hour). The
--    effective limit is LEAST(value, ceiling) wherever it is read.
--      mhai_interactive_settings()  the caller's hospital's stored and
--                                   effective position, route, ceilings and
--                                   effective limits (mhai_gateway).
--      mhai_interactive_off(actor)  sets the caller's hospital to off and
--                                   nothing else; returns the old position
--                                   (mhai_gateway: a hospital admin's
--                                   switch-off needs no step-up).
--    mhai_platform reads and updates the five limits on hospital_settings,
--    and the position and ceilings on hospital_model_policy (as the rest of
--    the policy). mhai_gateway can't write either of the latter.
--
-- 6. feedback_buffer.turn_kind (§10), inserted by the worker.
--
-- 7. Retention by thread (§5.6, D14): mhai_retention_sweep and
--    mhai_retention_preview count and delete threads. A thread is past the
--    period when the newest of its turns' decisions and clarifications is;
--    it is kept while any turn has feedback or an undrained audit fact; it
--    is deleted as one (decisions, evaluations, then every turn in one
--    statement; clarifications and cancellations by cascade). A thread with
--    neither a decision nor a clarification is not covered, as an
--    unanswered question was not. For single questions every count is what
--    it was (one thread per decision).
--
-- 8. mhai_jobs reads the thread columns and the hospital's effective
--    position (the publish sweeper re-checks a turn's position, §6.4), and
--    a turn goes back to the queue (the platform's retry) only while it is
--    its thread's latest.

-- +goose Up

------------------------------------------------------------------------
-- 1. Thread columns.
------------------------------------------------------------------------
ALTER TABLE clinical_queries
    ADD COLUMN thread_id         uuid,
    ADD COLUMN turn_no           smallint NOT NULL DEFAULT 0,
    ADD COLUMN parent_id         uuid,
    ADD COLUMN turn_kind         text NOT NULL DEFAULT 'question',
    ADD COLUMN interactive       text,
    ADD COLUMN ic_clarify_rounds smallint,
    ADD COLUMN ic_clarify_items  smallint,
    ADD COLUMN outcome           text,
    -- Whether the consultation's first question named an MHAI patient, set
    -- at insert and never changed: 00033's unlink clears patient_id on every
    -- turn when the patient is excluded or merged away, and a thread whose
    -- patient was unlinked takes no more turns (design §12).
    ADD COLUMN patient_linked    boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT clinical_queries_turn_no_check CHECK (turn_no BETWEEN 0 AND 20),
    ADD CONSTRAINT clinical_queries_turn_kind_check CHECK (turn_kind IN ('question', 'follow_up', 'clarification')),
    ADD CONSTRAINT clinical_queries_turn_root_kind CHECK ((turn_no = 0) = (turn_kind = 'question')),
    ADD CONSTRAINT clinical_queries_turn_parent CHECK ((turn_no = 0) = (parent_id IS NULL)),
    ADD CONSTRAINT clinical_queries_interactive_check
        CHECK (interactive IS NULL OR interactive IN ('off', 'shadow', 'clarify', 'clarify_and_follow_ups')),
    ADD CONSTRAINT clinical_queries_ic_limits_check
        CHECK ((ic_clarify_rounds IS NULL) = (ic_clarify_items IS NULL)
               AND (ic_clarify_rounds IS NULL OR ic_clarify_rounds BETWEEN 0 AND 3)
               AND (ic_clarify_items IS NULL OR ic_clarify_items BETWEEN 1 AND 3)),
    ADD CONSTRAINT clinical_queries_outcome_check
        CHECK (outcome IS NULL OR (outcome IN ('answer', 'needs_info') AND status = 'completed'));

-- Backfill: every existing row is a single-question thread, in batches.
-- +goose StatementBegin
DO $$
DECLARE
    n integer;
BEGIN
    LOOP
        UPDATE clinical_queries q SET thread_id = q.id
        WHERE q.id IN (SELECT x.id FROM clinical_queries x WHERE x.thread_id IS NULL LIMIT 10000);
        GET DIAGNOSTICS n = ROW_COUNT;
        EXIT WHEN n = 0;
    END LOOP;
    UPDATE clinical_queries q SET outcome = 'answer'
    WHERE q.status = 'completed' AND q.outcome IS NULL;
    UPDATE clinical_queries q SET patient_linked = true WHERE q.patient_id IS NOT NULL;
END
$$;
-- +goose StatementEnd

ALTER TABLE clinical_queries
    ALTER COLUMN thread_id SET NOT NULL,
    ADD CONSTRAINT clinical_queries_thread_root CHECK ((turn_no = 0) = (thread_id = id)),
    ADD CONSTRAINT clinical_queries_thread_turn_key UNIQUE (thread_id, turn_no),
    -- Same hospital by construction. NO ACTION (checked at the end of the
    -- statement), so retention deletes a whole thread in one statement.
    ADD CONSTRAINT clinical_queries_thread_fk FOREIGN KEY (thread_id, hospital_id)
        REFERENCES clinical_queries (id, hospital_id),
    ADD CONSTRAINT clinical_queries_parent_fk FOREIGN KEY (parent_id, hospital_id)
        REFERENCES clinical_queries (id, hospital_id);

-- One turn in flight per thread (§6.4).
CREATE UNIQUE INDEX clinical_queries_one_live_turn ON clinical_queries (thread_id)
    WHERE status IN ('queued', 'running');
-- The clinician's turns per hour (§6.4).
CREATE INDEX clinical_queries_created_by_idx ON clinical_queries (created_by, created_at);

------------------------------------------------------------------------
-- 5 (first, the trigger reads them). Positions, ceilings and limits.
------------------------------------------------------------------------
ALTER TABLE hospital_model_policy
    ADD COLUMN interactive text NOT NULL DEFAULT 'clarify_and_follow_ups',
    ADD COLUMN ic_follow_ups_max      smallint,
    ADD COLUMN ic_clarify_rounds_max  smallint,
    ADD COLUMN ic_clarify_items_max   smallint,
    ADD COLUMN ic_open_hours_max      smallint,
    ADD COLUMN ic_turns_per_hour_max  smallint,
    ADD CONSTRAINT hospital_model_policy_interactive_check
        CHECK (interactive IN ('off', 'shadow', 'clarify', 'clarify_and_follow_ups')),
    ADD CONSTRAINT hospital_model_policy_ic_ceilings_check
        CHECK ((ic_follow_ups_max IS NULL OR ic_follow_ups_max IN (0, 1, 3, 5, 10))
               AND (ic_clarify_rounds_max IS NULL OR ic_clarify_rounds_max IN (0, 1, 2, 3))
               AND (ic_clarify_items_max IS NULL OR ic_clarify_items_max IN (1, 2, 3))
               AND (ic_open_hours_max IS NULL OR ic_open_hours_max IN (1, 4, 12, 24))
               AND (ic_turns_per_hour_max IS NULL OR ic_turns_per_hour_max IN (10, 20, 30, 60)));
GRANT UPDATE (interactive, ic_follow_ups_max, ic_clarify_rounds_max, ic_clarify_items_max, ic_open_hours_max,
              ic_turns_per_hour_max)
    ON hospital_model_policy TO mhai_platform, mhai_provision;

ALTER TABLE hospital_settings
    ADD COLUMN ic_follow_ups     smallint NOT NULL DEFAULT 5,
    ADD COLUMN ic_clarify_rounds smallint NOT NULL DEFAULT 2,
    ADD COLUMN ic_clarify_items  smallint NOT NULL DEFAULT 3,
    ADD COLUMN ic_open_hours     smallint NOT NULL DEFAULT 12,
    ADD COLUMN ic_turns_per_hour smallint NOT NULL DEFAULT 30,
    ADD CONSTRAINT hospital_settings_ic_limits_check
        CHECK (ic_follow_ups IN (0, 1, 3, 5, 10)
               AND ic_clarify_rounds IN (0, 1, 2, 3)
               AND ic_clarify_items IN (1, 2, 3)
               AND ic_open_hours IN (1, 4, 12, 24)
               AND ic_turns_per_hour IN (10, 20, 30, 60));
-- The definers below read the caller's hospital's settings as the owner.
CREATE POLICY interactive_owner_read ON hospital_settings FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital());
-- The platform app sets a hospital's five limits through one definer (it
-- holds nothing on hospital_settings: TestPlatformRoleNoClinical), which may
-- update those columns only while it runs (mhai.ic_limits).
CREATE POLICY interactive_owner_update ON hospital_settings FOR UPDATE TO mhai_migrate
    USING (current_setting('mhai.ic_limits', true) = 'on' AND hospital_id = mhai_current_hospital())
    WITH CHECK (current_setting('mhai.ic_limits', true) = 'on' AND hospital_id = mhai_current_hospital());

-- A hospital's five limits and its settings version (none: no row).
-- +goose StatementBegin
CREATE FUNCTION mhai_platform_interactive_limits(p_hospital uuid,
    OUT present boolean, OUT follow_ups smallint, OUT clarify_rounds smallint, OUT clarify_items smallint,
    OUT open_hours smallint, OUT turns_per_hour smallint, OUT version integer)
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
DECLARE
    prev text := current_setting('mhai.hospital_id', true);
BEGIN
    PERFORM set_config('mhai.hospital_id', p_hospital::text, true);
    SELECT true, s.ic_follow_ups, s.ic_clarify_rounds, s.ic_clarify_items, s.ic_open_hours, s.ic_turns_per_hour, s.version
    INTO present, follow_ups, clarify_rounds, clarify_items, open_hours, turns_per_hour, version
    FROM public.hospital_settings s WHERE s.hospital_id = p_hospital;
    present := coalesce(present, false);
    PERFORM set_config('mhai.hospital_id', coalesce(prev, ''), true);
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_platform_interactive_limits(uuid) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_platform_interactive_limits(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_platform_interactive_limits(uuid) TO mhai_platform;

-- Sets the given limits (null: unchanged) at p_version; the version moves
-- on. Returns false when the version is stale or there is no row. The
-- CHECK holds each value to its list.
-- +goose StatementBegin
CREATE FUNCTION mhai_platform_set_interactive_limits(p_hospital uuid, p_version integer, p_follow_ups smallint,
    p_clarify_rounds smallint, p_clarify_items smallint, p_open_hours smallint, p_turns_per_hour smallint, p_actor uuid)
    RETURNS boolean
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.ic_limits = 'on'
    AS $$
DECLARE
    prev text := current_setting('mhai.hospital_id', true);
    n integer;
BEGIN
    PERFORM set_config('mhai.hospital_id', p_hospital::text, true);
    UPDATE public.hospital_settings s SET
        ic_follow_ups = coalesce(p_follow_ups, s.ic_follow_ups),
        ic_clarify_rounds = coalesce(p_clarify_rounds, s.ic_clarify_rounds),
        ic_clarify_items = coalesce(p_clarify_items, s.ic_clarify_items),
        ic_open_hours = coalesce(p_open_hours, s.ic_open_hours),
        ic_turns_per_hour = coalesce(p_turns_per_hour, s.ic_turns_per_hour),
        version = s.version + 1, updated_by = p_actor, updated_at = now()
    WHERE s.hospital_id = p_hospital AND s.version = p_version;
    GET DIAGNOSTICS n = ROW_COUNT;
    PERFORM set_config('mhai.hospital_id', coalesce(prev, ''), true);
    RETURN n = 1;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_platform_set_interactive_limits(uuid, integer, smallint, smallint, smallint, smallint, smallint, uuid)
    OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_platform_set_interactive_limits(uuid, integer, smallint, smallint, smallint, smallint, smallint, uuid)
    FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_platform_set_interactive_limits(uuid, integer, smallint, smallint, smallint, smallint, smallint, uuid)
    TO mhai_platform;

-- The platform's audit entry for a change (no hospital, an actor), as each
-- platform action has its own append policy since 00059.
CREATE POLICY platform_interactive_append ON audit_log FOR INSERT TO mhai_platform
    WITH CHECK (action = 'hospital.interactive_changed' AND hospital_id IS NULL AND actor_id IS NOT NULL);

-- The effective position and limits of hospital p_hospital, as the owner.
-- Not executable by any app role: the definers below and the trigger call it.
-- +goose StatementBegin
CREATE FUNCTION mhai_interactive_effective(p_hospital uuid,
    OUT stored text, OUT effective text, OUT cloud boolean,
    OUT follow_ups smallint, OUT clarify_rounds smallint, OUT clarify_items smallint,
    OUT open_hours smallint, OUT turns_per_hour smallint,
    OUT follow_ups_max smallint, OUT clarify_rounds_max smallint, OUT clarify_items_max smallint,
    OUT open_hours_max smallint, OUT turns_per_hour_max smallint)
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
DECLARE
    prev text := current_setting('mhai.hospital_id', true);
BEGIN
    SELECT p.interactive, p.cloud_provider IS NOT NULL, p.ic_follow_ups_max, p.ic_clarify_rounds_max,
           p.ic_clarify_items_max, p.ic_open_hours_max, p.ic_turns_per_hour_max
    INTO stored, cloud, follow_ups_max, clarify_rounds_max, clarify_items_max, open_hours_max, turns_per_hour_max
    FROM public.hospital_model_policy p WHERE p.hospital_id = p_hospital;
    stored := coalesce(stored, 'clarify_and_follow_ups');
    cloud := coalesce(cloud, false);
    effective := CASE WHEN cloud AND stored IN ('clarify', 'clarify_and_follow_ups') THEN 'shadow' ELSE stored END;
    -- hospital_settings' owner policy is scoped to the hospital set.
    PERFORM set_config('mhai.hospital_id', p_hospital::text, true);
    SELECT s.ic_follow_ups, s.ic_clarify_rounds, s.ic_clarify_items, s.ic_open_hours, s.ic_turns_per_hour
    INTO follow_ups, clarify_rounds, clarify_items, open_hours, turns_per_hour
    FROM public.hospital_settings s WHERE s.hospital_id = p_hospital;
    PERFORM set_config('mhai.hospital_id', coalesce(prev, ''), true);
    follow_ups := LEAST(coalesce(follow_ups, 5), coalesce(follow_ups_max, 10));
    clarify_rounds := LEAST(coalesce(clarify_rounds, 2), coalesce(clarify_rounds_max, 3));
    clarify_items := LEAST(coalesce(clarify_items, 3), coalesce(clarify_items_max, 3));
    open_hours := LEAST(coalesce(open_hours, 12), coalesce(open_hours_max, 24));
    turns_per_hour := LEAST(coalesce(turns_per_hour, 30), coalesce(turns_per_hour_max, 60));
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_interactive_effective(uuid) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_interactive_effective(uuid) FROM PUBLIC;

-- The caller's hospital (mhai.hospital_id) only.
-- +goose StatementBegin
CREATE FUNCTION mhai_interactive_settings(
    OUT stored text, OUT effective text, OUT cloud boolean,
    OUT follow_ups smallint, OUT clarify_rounds smallint, OUT clarify_items smallint,
    OUT open_hours smallint, OUT turns_per_hour smallint,
    OUT follow_ups_max smallint, OUT clarify_rounds_max smallint, OUT clarify_items_max smallint,
    OUT open_hours_max smallint, OUT turns_per_hour_max smallint)
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
DECLARE
    hid uuid := public.mhai_current_hospital();
BEGIN
    IF hid IS NULL THEN
        RAISE EXCEPTION USING ERRCODE = 'no_data_found', MESSAGE = 'mhai_interactive_settings: no hospital';
    END IF;
    SELECT e.stored, e.effective, e.cloud, e.follow_ups, e.clarify_rounds, e.clarify_items, e.open_hours,
           e.turns_per_hour, e.follow_ups_max, e.clarify_rounds_max, e.clarify_items_max, e.open_hours_max,
           e.turns_per_hour_max
    INTO stored, effective, cloud, follow_ups, clarify_rounds, clarify_items, open_hours, turns_per_hour,
         follow_ups_max, clarify_rounds_max, clarify_items_max, open_hours_max, turns_per_hour_max
    FROM public.mhai_interactive_effective(hid) e;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_interactive_settings() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_interactive_settings() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_interactive_settings() TO mhai_gateway;

-- The hospital admin's switch-off: off, for the caller's hospital, nothing
-- else. Returns the position it replaced.
CREATE POLICY interactive_off_insert ON hospital_model_policy FOR INSERT TO mhai_migrate
    WITH CHECK (current_setting('mhai.interactive_off', true) = 'on' AND hospital_id = mhai_current_hospital()
                AND interactive = 'off');
CREATE POLICY interactive_off_update ON hospital_model_policy FOR UPDATE TO mhai_migrate
    USING (current_setting('mhai.interactive_off', true) = 'on' AND hospital_id = mhai_current_hospital())
    WITH CHECK (current_setting('mhai.interactive_off', true) = 'on' AND hospital_id = mhai_current_hospital()
                AND interactive = 'off');
-- +goose StatementBegin
CREATE FUNCTION mhai_interactive_off(p_actor uuid) RETURNS text
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.interactive_off = 'on'
    AS $$
DECLARE
    hid uuid := public.mhai_current_hospital();
    old text;
BEGIN
    IF hid IS NULL THEN
        RAISE EXCEPTION USING ERRCODE = 'no_data_found', MESSAGE = 'mhai_interactive_off: no hospital';
    END IF;
    -- The platform's policy writes take the same lock (ApplyModelPolicy,
    -- the interactive PUT), so a switch-off and a platform change never
    -- interleave and neither undoes the other.
    PERFORM pg_advisory_xact_lock(hashtext('mhai.model_policy'), hashtext(hid::text));
    SELECT p.interactive INTO old FROM public.hospital_model_policy p WHERE p.hospital_id = hid FOR UPDATE;
    IF NOT FOUND THEN
        INSERT INTO public.hospital_model_policy (hospital_id, interactive, updated_by, updated_at)
        VALUES (hid, 'off', p_actor, now())
        ON CONFLICT (hospital_id) DO NOTHING;
        IF NOT FOUND THEN
            -- A concurrent insert: switch that row off.
            SELECT p.interactive INTO old FROM public.hospital_model_policy p WHERE p.hospital_id = hid FOR UPDATE;
        ELSE
            RETURN 'clarify_and_follow_ups';
        END IF;
    END IF;
    IF old IS DISTINCT FROM 'off' THEN
        UPDATE public.hospital_model_policy p SET interactive = 'off', updated_by = p_actor, updated_at = now()
        WHERE p.hospital_id = hid;
    END IF;
    RETURN coalesce(old, 'clarify_and_follow_ups');
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_interactive_off(uuid) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_interactive_off(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_interactive_off(uuid) TO mhai_gateway;

------------------------------------------------------------------------
-- 2. The lineage trigger.
------------------------------------------------------------------------
-- The trigger reads the thread's rows as the owner, only while it runs
-- (mhai.lineage, set by its SET clause), and only the row's hospital.
CREATE POLICY lineage_read ON clinical_queries FOR SELECT TO mhai_migrate
    USING (current_setting('mhai.lineage', true) = 'on' AND hospital_id = mhai_current_hospital());

-- +goose StatementBegin
CREATE FUNCTION mhai_query_lineage() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.lineage = 'on'
    AS $$
DECLARE
    prev   text := current_setting('mhai.hospital_id', true);
    e      record;
    asked  text;
    rank_a integer;
    rank_e integer;
    root   record;
    parent record;
    latest smallint;
BEGIN
    -- A caller bound to a hospital writes its own hospital's rows only.
    IF nullif(prev, '') IS NOT NULL AND nullif(prev, '')::uuid IS DISTINCT FROM NEW.hospital_id THEN
        RAISE EXCEPTION USING ERRCODE = 'insufficient_privilege', MESSAGE = 'question lineage: another hospital';
    END IF;

    -- The position: the lowest of what core asks and the hospital's.
    SELECT * INTO e FROM public.mhai_interactive_effective(NEW.hospital_id);
    asked := CASE WHEN NEW.interactive IN ('shadow', 'clarify', 'clarify_and_follow_ups') THEN NEW.interactive ELSE 'off' END;
    rank_a := array_position(ARRAY['off', 'shadow', 'clarify', 'clarify_and_follow_ups'], asked);
    rank_e := array_position(ARRAY['off', 'shadow', 'clarify', 'clarify_and_follow_ups'], e.effective);
    NEW.interactive := (ARRAY['off', 'shadow', 'clarify', 'clarify_and_follow_ups'])[LEAST(rank_a, rank_e)];
    IF NEW.interactive = 'off' THEN
        NEW.ic_clarify_rounds := NULL;
        NEW.ic_clarify_items := NULL;
    ELSE
        NEW.ic_clarify_rounds := e.clarify_rounds;
        NEW.ic_clarify_items := e.clarify_items;
    END IF;
    -- core inserts queued rows; a row made completed (fixtures, imports) is an answer unless it says otherwise.
    NEW.outcome := CASE WHEN NEW.status = 'completed' THEN coalesce(NEW.outcome, 'answer') END;

    IF NEW.turn_no IS NULL OR NEW.turn_no = 0 THEN
        NEW.thread_id := NEW.id;
        NEW.parent_id := NULL;
        NEW.patient_linked := NEW.patient_id IS NOT NULL;
        RETURN NEW;
    END IF;

    PERFORM set_config('mhai.hospital_id', NEW.hospital_id::text, true);
    SELECT q.id, q.hospital_id, q.created_by, q.status, q.turn_no, q.patient_id, q.urgency, q.category, q.patient_linked
    INTO root FROM public.clinical_queries q
    WHERE q.id = NEW.thread_id AND q.hospital_id = NEW.hospital_id;
    IF NOT FOUND OR root.turn_no <> 0 OR root.status <> 'completed'
       OR root.created_by IS NULL OR root.created_by IS DISTINCT FROM NEW.created_by THEN
        PERFORM set_config('mhai.hospital_id', coalesce(prev, ''), true);
        RAISE EXCEPTION USING ERRCODE = 'check_violation', CONSTRAINT = 'clinical_queries_turn_root',
            MESSAGE = 'question lineage: not a completed thread of the same clinician';
    END IF;
    SELECT max(q.turn_no) INTO latest FROM public.clinical_queries q
    WHERE q.thread_id = NEW.thread_id AND q.hospital_id = NEW.hospital_id;
    SELECT q.id, q.turn_no, q.status, q.outcome INTO parent FROM public.clinical_queries q
    WHERE q.id = NEW.parent_id AND q.thread_id = NEW.thread_id AND q.hospital_id = NEW.hospital_id;
    PERFORM set_config('mhai.hospital_id', coalesce(prev, ''), true);
    IF parent.id IS NULL OR parent.turn_no IS DISTINCT FROM latest OR NEW.turn_no <> latest + 1
       OR parent.status NOT IN ('completed', 'failed', 'cancelled')
       OR (NEW.turn_kind = 'clarification' AND parent.outcome IS DISTINCT FROM 'needs_info')
       OR (NEW.turn_kind = 'follow_up' AND NEW.interactive <> 'clarify_and_follow_ups')
       OR (NEW.turn_kind = 'clarification' AND NEW.interactive NOT IN ('clarify', 'clarify_and_follow_ups')) THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation', CONSTRAINT = 'clinical_queries_turn_root',
            MESSAGE = 'question lineage: not the next turn of the thread';
    END IF;
    -- A consultation about a patient who has since been excluded or merged
    -- away (00033 unlinked it) takes no more turns.
    IF root.patient_linked AND root.patient_id IS NULL THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation', CONSTRAINT = 'clinical_queries_turn_patient',
            MESSAGE = 'question lineage: the consultation''s patient is no longer active';
    END IF;
    -- The case is the root's, whatever the insert named.
    NEW.patient_linked := root.patient_linked;
    NEW.patient_id := root.patient_id;
    NEW.urgency := root.urgency;
    NEW.category := root.category;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_query_lineage() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_query_lineage() FROM PUBLIC;
-- "lineage" sorts before "model_route" and "patient_check".
CREATE TRIGGER clinical_queries_lineage BEFORE INSERT ON clinical_queries
    FOR EACH ROW EXECUTE FUNCTION mhai_query_lineage();

-- Thread columns never change after the insert.
-- +goose StatementBegin
CREATE FUNCTION mhai_query_lineage_fixed() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    RAISE EXCEPTION USING ERRCODE = 'check_violation',
        MESSAGE = 'clinical_queries: thread columns never change';
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_query_lineage_fixed() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_query_lineage_fixed() FROM PUBLIC;
CREATE TRIGGER clinical_queries_lineage_fixed
    BEFORE UPDATE OF thread_id, turn_no, parent_id, turn_kind, interactive, ic_clarify_rounds, ic_clarify_items, patient_linked
    ON clinical_queries
    FOR EACH ROW
    WHEN (NEW.thread_id IS DISTINCT FROM OLD.thread_id OR NEW.turn_no IS DISTINCT FROM OLD.turn_no
          OR NEW.parent_id IS DISTINCT FROM OLD.parent_id OR NEW.turn_kind IS DISTINCT FROM OLD.turn_kind
          OR NEW.interactive IS DISTINCT FROM OLD.interactive
          OR NEW.ic_clarify_rounds IS DISTINCT FROM OLD.ic_clarify_rounds
          OR NEW.ic_clarify_items IS DISTINCT FROM OLD.ic_clarify_items
          OR NEW.patient_linked IS DISTINCT FROM OLD.patient_linked)
    EXECUTE FUNCTION mhai_query_lineage_fixed();

-- The gateway inserts the thread columns of a turn (core's POST
-- /queries/{id}/turns); 00003's table-wide INSERT already covers them.

------------------------------------------------------------------------
-- 3. Clarifications.
------------------------------------------------------------------------
CREATE TABLE clinical_clarifications (
    id                uuid PRIMARY KEY,
    hospital_id       uuid NOT NULL REFERENCES hospitals (id),
    query_id          uuid NOT NULL UNIQUE,
    codes             text[] NOT NULL
                      CHECK (cardinality(codes) BETWEEN 1 AND 3
                             AND array_to_string(codes, ',') ~ '^[a-z][a-z0-9_]{1,40}(,[a-z][a-z0-9_]{1,40}){0,2}$'
                             AND array_position(codes, NULL) IS NULL),
    catalogue_version text NOT NULL CHECK (catalogue_version ~ '^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$'),
    source            text NOT NULL CHECK (source IN ('guard', 'model')),
    rule_ids          text[] NOT NULL DEFAULT '{}'
                      CHECK (cardinality(rule_ids) <= 20
                             AND (cardinality(rule_ids) = 0
                                  OR array_to_string(rule_ids, ',') ~ '^[a-z0-9][a-z0-9-]{0,63}(,[a-z0-9][a-z0-9-]{0,63})*$')
                             AND array_position(rule_ids, NULL) IS NULL),
    answered_by       uuid UNIQUE,
    rating            text CHECK (rating IS NULL OR rating IN ('needed', 'not_needed')),
    rated_by          uuid REFERENCES users (id),
    rated_at          timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, hospital_id),
    CONSTRAINT clinical_clarifications_rating_by CHECK ((rating IS NULL) = (rated_by IS NULL) AND (rating IS NULL) = (rated_at IS NULL)),
    FOREIGN KEY (query_id, hospital_id) REFERENCES clinical_queries (id, hospital_id) ON DELETE CASCADE,
    FOREIGN KEY (answered_by, hospital_id) REFERENCES clinical_queries (id, hospital_id)
);
CREATE INDEX clinical_clarifications_hospital_idx ON clinical_clarifications (hospital_id, created_at);
ALTER TABLE clinical_clarifications OWNER TO mhai_migrate;
ALTER TABLE clinical_clarifications ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY hospital_rows ON clinical_clarifications TO mhai_gateway, mhai_worker
    USING (hospital_id = mhai_current_hospital()) WITH CHECK (hospital_id = mhai_current_hospital());
GRANT SELECT, INSERT (id, hospital_id, query_id, codes, catalogue_version, source, rule_ids)
    ON clinical_clarifications TO mhai_worker;
GRANT SELECT, UPDATE (answered_by, rating, rated_by, rated_at) ON clinical_clarifications TO mhai_gateway;
-- The worker records a clarification only for a turn it is running.
CREATE POLICY worker_running ON clinical_clarifications AS RESTRICTIVE FOR INSERT TO mhai_worker
    WITH CHECK (EXISTS (SELECT 1 FROM clinical_queries q
                        WHERE q.id = clinical_clarifications.query_id
                          AND q.hospital_id = clinical_clarifications.hospital_id
                          AND q.status = 'running'
                          AND q.interactive IN ('clarify', 'clarify_and_follow_ups')
                          AND q.ic_clarify_rounds > 0));

-- answered_by is set once, to a clarification turn of the same thread.
-- +goose StatementBegin
CREATE FUNCTION mhai_clarification_answered() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    IF OLD.answered_by IS NOT NULL AND NEW.answered_by IS DISTINCT FROM OLD.answered_by THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation', MESSAGE = 'clinical_clarifications: answered once';
    END IF;
    IF NEW.answered_by IS NOT NULL AND OLD.answered_by IS NULL AND NOT EXISTS (
        SELECT 1 FROM public.clinical_queries a JOIN public.clinical_queries q ON q.id = OLD.query_id
        WHERE a.id = NEW.answered_by AND a.hospital_id = NEW.hospital_id AND a.thread_id = q.thread_id
          AND a.parent_id = q.id AND a.turn_kind = 'clarification') THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation', MESSAGE = 'clinical_clarifications: not its answer';
    END IF;
    IF NEW.id <> OLD.id OR NEW.hospital_id <> OLD.hospital_id OR NEW.query_id <> OLD.query_id
       OR NEW.codes <> OLD.codes OR NEW.catalogue_version <> OLD.catalogue_version OR NEW.source <> OLD.source
       OR NEW.rule_ids <> OLD.rule_ids OR NEW.created_at <> OLD.created_at THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation', MESSAGE = 'clinical_clarifications: fixed columns';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_clarification_answered() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_clarification_answered() FROM PUBLIC;
CREATE TRIGGER clinical_clarifications_answered BEFORE UPDATE ON clinical_clarifications
    FOR EACH ROW EXECUTE FUNCTION mhai_clarification_answered();

------------------------------------------------------------------------
-- 4. Completion.
------------------------------------------------------------------------
GRANT UPDATE (outcome) ON clinical_queries TO mhai_worker;

-- A completion that names no outcome is an answer (an older worker, the
-- platform's own paths).
-- +goose StatementBegin
CREATE FUNCTION mhai_query_outcome_default() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    IF NEW.status = 'completed' AND NEW.outcome IS NULL THEN
        NEW.outcome := 'answer';
    ELSIF NEW.status <> 'completed' THEN
        NEW.outcome := NULL;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_query_outcome_default() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_query_outcome_default() FROM PUBLIC;
CREATE TRIGGER clinical_queries_outcome BEFORE UPDATE OF status, outcome ON clinical_queries
    FOR EACH ROW EXECUTE FUNCTION mhai_query_outcome_default();

-- 00008's worker_status, with the second way to complete.
DROP POLICY worker_status ON clinical_queries;
CREATE POLICY worker_status ON clinical_queries AS RESTRICTIVE FOR UPDATE TO mhai_worker
    USING (status IN ('queued', 'running'))
    WITH CHECK (status IN ('running', 'completed', 'failed')
                AND (status <> 'completed'
                     OR (outcome = 'answer'
                         AND EXISTS (SELECT 1 FROM clinical_decisions d
                                     WHERE d.query_id = clinical_queries.id
                                       AND d.hospital_id = clinical_queries.hospital_id))
                     OR (outcome = 'needs_info'
                         -- Only where a clarifying question may be shown:
                         -- never shadow (it records codes, shows nothing,
                         -- and every cloud-routed hospital is shadow at most)
                         -- and never with no rounds allowed.
                         AND interactive IN ('clarify', 'clarify_and_follow_ups')
                         AND ic_clarify_rounds > 0
                         AND EXISTS (SELECT 1 FROM clinical_clarifications c
                                     WHERE c.query_id = clinical_queries.id
                                       AND c.hospital_id = clinical_queries.hospital_id)
                         AND NOT EXISTS (SELECT 1 FROM clinical_decisions d
                                         WHERE d.query_id = clinical_queries.id
                                           AND d.hospital_id = clinical_queries.hospital_id))));

ALTER TABLE intelligence_audit_outbox
    DROP CONSTRAINT intelligence_audit_outbox_action_check,
    ADD CONSTRAINT intelligence_audit_outbox_action_check
        CHECK (action IN ('query.completed', 'query.failed', 'query.cancelled', 'correction.applied', 'correction.apply_failed',
                          'alert.requeued', 'query.needs_info'));

------------------------------------------------------------------------
-- 6. Learning data.
------------------------------------------------------------------------
ALTER TABLE feedback_buffer
    ADD COLUMN turn_kind text CHECK (turn_kind IS NULL OR turn_kind IN ('question', 'follow_up', 'clarification'));
GRANT INSERT (turn_kind) ON feedback_buffer TO mhai_worker;

------------------------------------------------------------------------
-- 8. The publish sweeper.
------------------------------------------------------------------------
GRANT SELECT (thread_id, turn_no, turn_kind, interactive) ON clinical_queries TO mhai_jobs;
-- The sweeper re-reads the hospital's effective position for an unpublished
-- turn and cancels one the hospital switched off (turned_off).
GRANT EXECUTE ON FUNCTION mhai_interactive_effective(uuid) TO mhai_jobs;

-- A turn goes back to the queue (the platform's retry) only while it is the
-- thread's latest: a later turn was asked after it ended, and re-running it
-- would answer out of order.
-- +goose StatementBegin
CREATE FUNCTION mhai_turn_requeue_check() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.lineage = 'on'
    AS $$
DECLARE
    prev text := current_setting('mhai.hospital_id', true);
    later boolean;
BEGIN
    PERFORM set_config('mhai.hospital_id', NEW.hospital_id::text, true);
    SELECT EXISTS (SELECT 1 FROM public.clinical_queries q
                   WHERE q.thread_id = NEW.thread_id AND q.hospital_id = NEW.hospital_id AND q.turn_no > NEW.turn_no)
    INTO later;
    PERFORM set_config('mhai.hospital_id', coalesce(prev, ''), true);
    IF later THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation', CONSTRAINT = 'clinical_queries_turn_root',
            MESSAGE = 'question lineage: a later turn exists';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_turn_requeue_check() OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_turn_requeue_check() FROM PUBLIC;
CREATE TRIGGER clinical_queries_turn_requeue BEFORE UPDATE OF status ON clinical_queries
    FOR EACH ROW WHEN (NEW.status = 'queued' AND OLD.status IS DISTINCT FROM 'queued')
    EXECUTE FUNCTION mhai_turn_requeue_check();

------------------------------------------------------------------------
-- 7. Retention by thread.
------------------------------------------------------------------------
CREATE POLICY retention_read ON clinical_clarifications FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital()
           AND current_setting('mhai.retention', true) = 'sweep');
CREATE POLICY retention_preview_read ON clinical_clarifications FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND current_setting('mhai.retention', true) = 'preview');
CREATE POLICY retention_preview_read ON clinical_queries FOR SELECT TO mhai_migrate
    USING (hospital_id = mhai_current_hospital() AND current_setting('mhai.retention', true) = 'preview');

-- The retention units of hospital p_hospital past p_before: each thread
-- (by the newest of its decisions and clarifications; kept while any turn
-- has feedback or an undrained audit fact), and each decision with no
-- question (as before: its own unit, never kept by a question). Read as the
-- owner under the sweep's policies; callable by the definers only.
-- +goose StatementBegin
CREATE FUNCTION mhai_retention_threads(p_hospital uuid, p_before timestamptz)
    RETURNS TABLE (unit_id uuid, newest timestamptz, kept boolean, orphan boolean)
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT t.thread_id, t.newest,
           EXISTS (SELECT 1 FROM public.clinical_queries q2
                   JOIN public.feedback_events f ON f.hospital_id = p_hospital AND f.query_id = q2.id
                   WHERE q2.hospital_id = p_hospital AND q2.thread_id = t.thread_id)
           OR EXISTS (SELECT 1 FROM public.clinical_queries q2
                      JOIN public.intelligence_audit_outbox o ON o.hospital_id = p_hospital AND o.query_id = q2.id
                      WHERE q2.hospital_id = p_hospital AND q2.thread_id = t.thread_id)
           -- A later turn still queued or running: the thread is in use
           -- (a first question with an answer is never in flight).
           OR EXISTS (SELECT 1 FROM public.clinical_queries q2
                      WHERE q2.hospital_id = p_hospital AND q2.thread_id = t.thread_id AND q2.turn_no > 0
                        AND q2.status IN ('queued', 'running')),
           false
    FROM (SELECT q.thread_id, max(GREATEST(c.created_at, k.created_at)) AS newest
          FROM public.clinical_queries q
          LEFT JOIN public.clinical_decisions c ON c.hospital_id = p_hospital AND c.query_id = q.id
          LEFT JOIN public.clinical_clarifications k ON k.hospital_id = p_hospital AND k.query_id = q.id
          WHERE q.hospital_id = p_hospital
          GROUP BY q.thread_id) t
    WHERE t.newest < p_before
    UNION ALL
    SELECT c.id, c.created_at, false, true
    FROM public.clinical_decisions c
    WHERE c.hospital_id = p_hospital AND c.query_id IS NULL AND c.created_at < p_before
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_retention_threads(uuid, timestamptz) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_retention_threads(uuid, timestamptz) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_retention_preview(p_type text, p_days integer) RETURNS bigint
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.hospital_id = ''
    SET mhai.retention = 'preview'
    AS $$
DECLARE
    h      uuid;
    n      bigint := 0;
    before timestamptz;
BEGIN
    IF p_days IS NULL OR p_days < 1 OR p_days > 36500
       OR p_type NOT IN ('records', 'documents', 'pending_corrections', 'audit_log') THEN
        RAISE EXCEPTION USING ERRCODE = 'invalid_parameter_value', MESSAGE = 'mhai_retention_preview: bad type or period';
    END IF;
    before := now() - make_interval(days => p_days);
    IF p_type = 'audit_log' THEN
        RETURN (SELECT count(*) FROM public.audit_log a WHERE a.ts < before);
    END IF;
    FOR h IN SELECT x.id FROM public.hospitals x
             WHERE NOT EXISTS (SELECT 1 FROM public.legal_holds l WHERE l.hospital_id = x.id AND l.lifted_at IS NULL)
    LOOP
        PERFORM pg_catalog.set_config('mhai.hospital_id', h::text, true);
        IF p_type = 'records' THEN
            -- Threads whose newest decision or clarification is past the
            -- period, and decisions with no question.
            n := n + (SELECT count(*) FROM public.mhai_retention_threads(h, before));
        ELSIF p_type = 'documents' THEN
            n := n + (SELECT count(*) FROM public.documents d
                      WHERE d.hospital_id = h AND d.status <> 'purged' AND d.received_at < before);
        ELSE
            n := n + (SELECT count(*) FROM public.feedback_events f
                      WHERE f.hospital_id = h AND f.status = 'pending_review' AND f.created_at < before);
        END IF;
    END LOOP;
    RETURN n;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_retention_sweep(p_type text, p_mode text, p_cap integer, p_signoff text, p_confirmed_days integer)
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
    tids     uuid[];
    dids     uuid[];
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
    held := public.emr_hold_check(hid);
    SELECT p.paused INTO paused FROM public.platform_retention_pause p;
    paused := coalesce(paused, false);

    IF p_type = 'records' THEN
        -- The unit is the thread (§5.6): past when its newest decision or
        -- clarification is; kept while any turn is referenced.
        SELECT count(*), count(*) FILTER (WHERE NOT t.kept) INTO n_past, n_due
        FROM public.mhai_retention_threads(hid, before) t;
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
            SELECT coalesce(array_agg(x.unit_id) FILTER (WHERE NOT x.orphan), '{}'),
                   coalesce(array_agg(x.unit_id) FILTER (WHERE x.orphan), '{}')
            INTO tids, dids
            FROM (SELECT t.unit_id, t.orphan FROM public.mhai_retention_threads(hid, before) t WHERE NOT t.kept
                  ORDER BY t.newest, t.unit_id LIMIT lim) x;
            DELETE FROM public.clinical_decisions c WHERE c.hospital_id = hid AND c.query_id IS NULL AND c.id = ANY (dids);
            DELETE FROM public.hga_evaluations g
            WHERE g.hospital_id = hid
              AND g.query_id IN (SELECT q.id FROM public.clinical_queries q WHERE q.hospital_id = hid AND q.thread_id = ANY (tids));
            DELETE FROM public.clinical_decisions c
            WHERE c.hospital_id = hid
              AND c.query_id IN (SELECT q.id FROM public.clinical_queries q WHERE q.hospital_id = hid AND q.thread_id = ANY (tids));
            -- Every turn in one statement (the thread and parent keys are
            -- checked at its end); clarifications and cancellations by CASCADE.
            DELETE FROM public.clinical_queries q WHERE q.hospital_id = hid AND q.thread_id = ANY (tids);
            n_del := cardinality(tids) + cardinality(dids);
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

-- +goose Down
-- Refused while any thread has more than one turn: a Down never deletes a
-- turn or merges threads.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM clinical_queries WHERE turn_no > 0) THEN
        RAISE EXCEPTION USING ERRCODE = 'object_in_use', MESSAGE = '00069 down: threads with turns exist';
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_retention_sweep(p_type text, p_mode text, p_cap integer, p_signoff text, p_confirmed_days integer)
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
    held := public.emr_hold_check(hid);
    SELECT p.paused INTO paused FROM public.platform_retention_pause p;
    paused := coalesce(paused, false);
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
CREATE OR REPLACE FUNCTION mhai_retention_preview(p_type text, p_days integer) RETURNS bigint
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.hospital_id = ''
    AS $$
DECLARE
    h      uuid;
    n      bigint := 0;
    before timestamptz;
BEGIN
    IF p_days IS NULL OR p_days < 1 OR p_days > 36500
       OR p_type NOT IN ('records', 'documents', 'pending_corrections', 'audit_log') THEN
        RAISE EXCEPTION USING ERRCODE = 'invalid_parameter_value', MESSAGE = 'mhai_retention_preview: bad type or period';
    END IF;
    before := now() - make_interval(days => p_days);
    IF p_type = 'audit_log' THEN
        RETURN (SELECT count(*) FROM public.audit_log a WHERE a.ts < before);
    END IF;
    FOR h IN SELECT x.id FROM public.hospitals x
             WHERE NOT EXISTS (SELECT 1 FROM public.legal_holds l WHERE l.hospital_id = x.id AND l.lifted_at IS NULL)
    LOOP
        PERFORM pg_catalog.set_config('mhai.hospital_id', h::text, true);
        IF p_type = 'records' THEN
            n := n + (SELECT count(*) FROM public.clinical_decisions c WHERE c.hospital_id = h AND c.created_at < before);
        ELSIF p_type = 'documents' THEN
            n := n + (SELECT count(*) FROM public.documents d
                      WHERE d.hospital_id = h AND d.status <> 'purged' AND d.received_at < before);
        ELSE
            n := n + (SELECT count(*) FROM public.feedback_events f
                      WHERE f.hospital_id = h AND f.status = 'pending_review' AND f.created_at < before);
        END IF;
    END LOOP;
    RETURN n;
END
$$;
-- +goose StatementEnd

DROP FUNCTION mhai_retention_threads(uuid, timestamptz);
DROP POLICY retention_preview_read ON clinical_queries;
DROP POLICY retention_preview_read ON clinical_clarifications;
DROP POLICY retention_read ON clinical_clarifications;
DROP TRIGGER clinical_queries_turn_requeue ON clinical_queries;
DROP FUNCTION mhai_turn_requeue_check();
REVOKE EXECUTE ON FUNCTION mhai_interactive_effective(uuid) FROM mhai_jobs;
REVOKE SELECT (thread_id, turn_no, turn_kind, interactive) ON clinical_queries FROM mhai_jobs;
REVOKE INSERT (turn_kind) ON feedback_buffer FROM mhai_worker;
ALTER TABLE feedback_buffer DROP COLUMN turn_kind;
DELETE FROM intelligence_audit_outbox WHERE action = 'query.needs_info';
ALTER TABLE intelligence_audit_outbox
    DROP CONSTRAINT intelligence_audit_outbox_action_check,
    ADD CONSTRAINT intelligence_audit_outbox_action_check
        CHECK (action IN ('query.completed', 'query.failed', 'query.cancelled', 'correction.applied', 'correction.apply_failed',
                          'alert.requeued'));
DROP POLICY worker_status ON clinical_queries;
CREATE POLICY worker_status ON clinical_queries AS RESTRICTIVE FOR UPDATE TO mhai_worker
    USING (status IN ('queued', 'running'))
    WITH CHECK (status IN ('running', 'completed', 'failed')
                AND (status <> 'completed'
                     OR EXISTS (SELECT 1 FROM clinical_decisions d
                                WHERE d.query_id = clinical_queries.id
                                  AND d.hospital_id = clinical_queries.hospital_id)));
DROP TRIGGER clinical_queries_outcome ON clinical_queries;
DROP FUNCTION mhai_query_outcome_default();
REVOKE UPDATE (outcome) ON clinical_queries FROM mhai_worker;
DROP TABLE clinical_clarifications;
DROP FUNCTION mhai_clarification_answered();
DROP TRIGGER clinical_queries_lineage_fixed ON clinical_queries;
DROP FUNCTION mhai_query_lineage_fixed();
DROP TRIGGER clinical_queries_lineage ON clinical_queries;
DROP FUNCTION mhai_query_lineage();
DROP POLICY lineage_read ON clinical_queries;
DROP FUNCTION mhai_interactive_off(uuid);
DROP POLICY interactive_off_update ON hospital_model_policy;
DROP POLICY interactive_off_insert ON hospital_model_policy;
DROP FUNCTION mhai_interactive_settings();
DROP FUNCTION mhai_interactive_effective(uuid);
DROP POLICY platform_interactive_append ON audit_log;
DROP FUNCTION mhai_platform_set_interactive_limits(uuid, integer, smallint, smallint, smallint, smallint, smallint, uuid);
DROP FUNCTION mhai_platform_interactive_limits(uuid);
DROP POLICY interactive_owner_update ON hospital_settings;
DROP POLICY interactive_owner_read ON hospital_settings;
ALTER TABLE hospital_settings
    DROP CONSTRAINT hospital_settings_ic_limits_check,
    DROP COLUMN ic_follow_ups, DROP COLUMN ic_clarify_rounds, DROP COLUMN ic_clarify_items,
    DROP COLUMN ic_open_hours, DROP COLUMN ic_turns_per_hour;
REVOKE UPDATE (interactive, ic_follow_ups_max, ic_clarify_rounds_max, ic_clarify_items_max, ic_open_hours_max,
               ic_turns_per_hour_max) ON hospital_model_policy FROM mhai_platform, mhai_provision;
ALTER TABLE hospital_model_policy
    DROP CONSTRAINT hospital_model_policy_ic_ceilings_check,
    DROP CONSTRAINT hospital_model_policy_interactive_check,
    DROP COLUMN interactive, DROP COLUMN ic_follow_ups_max, DROP COLUMN ic_clarify_rounds_max,
    DROP COLUMN ic_clarify_items_max, DROP COLUMN ic_open_hours_max, DROP COLUMN ic_turns_per_hour_max;
DROP INDEX clinical_queries_created_by_idx;
DROP INDEX clinical_queries_one_live_turn;
ALTER TABLE clinical_queries
    DROP CONSTRAINT clinical_queries_parent_fk,
    DROP CONSTRAINT clinical_queries_thread_fk,
    DROP CONSTRAINT clinical_queries_thread_turn_key,
    DROP CONSTRAINT clinical_queries_thread_root,
    DROP CONSTRAINT clinical_queries_outcome_check,
    DROP CONSTRAINT clinical_queries_ic_limits_check,
    DROP CONSTRAINT clinical_queries_interactive_check,
    DROP CONSTRAINT clinical_queries_turn_parent,
    DROP CONSTRAINT clinical_queries_turn_root_kind,
    DROP CONSTRAINT clinical_queries_turn_kind_check,
    DROP CONSTRAINT clinical_queries_turn_no_check,
    DROP COLUMN patient_linked, DROP COLUMN outcome, DROP COLUMN ic_clarify_items, DROP COLUMN ic_clarify_rounds, DROP COLUMN interactive,
    DROP COLUMN turn_kind, DROP COLUMN parent_id, DROP COLUMN turn_no, DROP COLUMN thread_id;
