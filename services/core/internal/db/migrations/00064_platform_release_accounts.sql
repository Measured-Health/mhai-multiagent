-- Releasing a deactivated hospital's accounts (POST
-- /platform/hospitals/{id}/release-accounts and core hospitals
-- release-accounts; platform.ReleaseAccounts). Email addresses are unique
-- across the platform, so a deactivated hospital's staff kept theirs and a
-- new hospital couldn't invite them (the invite was skipped as
-- not_available). The release removes each account the way a hospital admin
-- removes one (DELETE /hospital/staff/{id}, internal/staffremove): roles,
-- two-step, sessions, trusted devices, password and live links go, a
-- correction waiting on them is unassigned, and the email becomes a
-- tombstone.
--
-- It runs in one transaction: the hospital's row locked and checked as
-- mhai_platform, then each account removed as mhai_gateway with the
-- hospital set (its row-level security keeps every statement to that
-- hospital) and mhai.user_id the platform admin, then the hospital-level
-- entry as mhai_platform. Two of the removal's guards required an active
-- hospital admin of the hospital as the actor; this lets a platform admin
-- through them, for a deactivated hospital only:
--   - mhai_platform_releasing(hospital): true only as mhai_gateway, for the
--     request's own hospital, when it is deactivated and mhai.user_id is an
--     active platform admin (an account with no hospital). It reads
--     hospitals (00054's owner_link_read), users and user_roles (00003's
--     pairing_check) as its owner.
--   - mhai_remove_analyst: its grantor check passes when
--     mhai_platform_releasing holds; nothing else changes.
--   - mhai_feedback_transition_check: a waiting correction's reviewer may
--     be cleared (never set) when mhai_platform_releasing holds.
--   - audit_log: mhai_platform appends hospital.accounts_released, with an
--     actor and no hospital (the hospital in the payload, as
--     hospital.deactivated).
-- No new table grant: the gateway already writes every row the removal
-- touches, and mhai_platform gains no table.

-- +goose Up

-- +goose StatementBegin
CREATE FUNCTION mhai_platform_releasing(p_hospital uuid) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT pg_catalog.current_setting('role') = 'mhai_gateway'
       AND p_hospital IS NOT NULL
       AND p_hospital IS NOT DISTINCT FROM public.mhai_current_hospital()
       AND EXISTS (SELECT 1 FROM public.hospitals h WHERE h.id = p_hospital AND h.status = 'deactivated')
       AND EXISTS (SELECT 1 FROM public.users u
                   WHERE u.id = public.mhai_current_user() AND u.hospital_id IS NULL AND u.is_active
                     AND EXISTS (SELECT 1 FROM public.user_roles r WHERE r.user_id = u.id AND r.role = 'platform_admin'))
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_platform_releasing(uuid) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_platform_releasing(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_platform_releasing(uuid) TO mhai_analyst_rules;

-- The runner acts as mhai_analyst_rules while it replaces its function
-- (as 00030 did), and only for that.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT pg_has_role(current_user, 'mhai_analyst_rules', 'MEMBER') THEN
        EXECUTE format('GRANT %I TO %I', 'mhai_analyst_rules', current_user);
        PERFORM set_config('mhai.mhai_analyst_rules_granted', 'yes', false);
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_remove_analyst(p_user uuid) RETURNS boolean
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
DECLARE
    v_h  uuid;
    v_by uuid;
BEGIN
    v_h := public.mhai_analyst_person(p_user);
    SELECT a.by_user INTO v_by FROM public.mhai_analyst_actor() a;
    -- 00064: or a platform admin releasing the deactivated hospital's
    -- accounts (removing only ever takes access away).
    IF NOT public.mhai_platform_releasing(v_h) THEN
        PERFORM public.mhai_analyst_check_grantor(v_by, v_h);
    END IF;
    PERFORM public.mhai_analyst_lock(v_h);
    DELETE FROM public.user_roles r WHERE r.user_id = p_user AND r.role = 'analyst';
    RETURN FOUND;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
BEGIN
    IF current_setting('mhai.mhai_analyst_rules_granted', true) = 'yes' THEN
        EXECUTE format('REVOKE %I FROM %I', 'mhai_analyst_rules', current_user);
        PERFORM set_config('mhai.mhai_analyst_rules_granted', '', false);
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_feedback_transition_check() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.status NOT IN ('recorded', 'pending_review') THEN
            RAISE EXCEPTION USING ERRCODE = 'check_violation',
                MESSAGE = 'feedback_events: a row starts recorded or pending_review';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id
       OR NEW.hospital_id IS DISTINCT FROM OLD.hospital_id
       OR NEW.query_id IS DISTINCT FROM OLD.query_id
       OR NEW.submitted_by IS DISTINCT FROM OLD.submitted_by
       OR NEW.action IS DISTINCT FROM OLD.action
       OR NEW.reason IS DISTINCT FROM OLD.reason
       OR NEW.corrected_diagnosis IS DISTINCT FROM OLD.corrected_diagnosis
       OR NEW.client_created_at IS DISTINCT FROM OLD.client_created_at
       OR NEW.request_id IS DISTINCT FROM OLD.request_id
       OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: a submitted feedback does not change';
    END IF;
    IF OLD.status <> 'pending_review' THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: this feedback is final';
    END IF;
    IF NEW.status = 'pending_review' THEN
        -- The assignment: nothing but the assignee changes.
        IF NEW.decided_by IS DISTINCT FROM OLD.decided_by
           OR NEW.decided_at IS DISTINCT FROM OLD.decided_at
           OR NEW.rejection_code IS DISTINCT FROM OLD.rejection_code
           OR NEW.rejection_note IS DISTINCT FROM OLD.rejection_note THEN
            RAISE EXCEPTION USING ERRCODE = 'check_violation',
                MESSAGE = 'feedback_events: a waiting correction changes only its assignee';
        END IF;
        IF NEW.assigned_to IS NOT DISTINCT FROM OLD.assigned_to THEN
            -- A stay that changes nothing is not a transition (as 00011).
            RAISE EXCEPTION USING ERRCODE = 'check_violation',
                MESSAGE = 'feedback_events: a waiting correction is approved, rejected or withdrawn';
        END IF;
        BEGIN
            PERFORM 1 FROM public.users a
            WHERE a.id = public.mhai_current_user() AND a.is_active AND a.hospital_id = NEW.hospital_id
              AND EXISTS (SELECT 1 FROM public.user_roles r WHERE r.user_id = a.id AND r.role = 'hospital_admin');
            -- 00064: or, clearing it only, a platform admin releasing the
            -- accounts of the deactivated hospital (mhai_platform_releasing).
            IF NOT FOUND AND NOT (NEW.assigned_to IS NULL AND public.mhai_platform_releasing(NEW.hospital_id)) THEN
                RAISE EXCEPTION USING ERRCODE = 'check_violation',
                    MESSAGE = 'feedback_events: only a hospital admin of the hospital assigns a reviewer';
            END IF;
            IF NEW.assigned_to IS NOT NULL THEN
                PERFORM 1 FROM public.users u
                WHERE u.id = NEW.assigned_to AND u.is_active AND u.hospital_id = NEW.hospital_id
                  AND (u.password_hash IS NOT NULL OR u.oidc_subject IS NOT NULL)
                  AND u.id IS DISTINCT FROM NEW.submitted_by
                  AND EXISTS (SELECT 1 FROM public.user_roles r WHERE r.user_id = u.id AND r.role = 'clinician')
                FOR SHARE OF u;
                IF NOT FOUND THEN
                    RAISE EXCEPTION USING ERRCODE = 'check_violation',
                        MESSAGE = 'feedback_events: the reviewer must be an active clinician of the hospital, not the submitter';
                END IF;
            END IF;
        END;
        RETURN NEW;
    END IF;
    IF NEW.assigned_to IS DISTINCT FROM OLD.assigned_to THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: a decision does not move the assignee';
    END IF;
    IF NEW.status NOT IN ('approved', 'rejected', 'withdrawn') THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: a waiting correction is approved, rejected or withdrawn';
    END IF;
    IF NEW.status = 'withdrawn' AND NEW.submitted_by IS DISTINCT FROM public.mhai_current_user() THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: only the submitter withdraws';
    END IF;
    IF NEW.status IN ('approved', 'rejected') AND NEW.decided_by IS DISTINCT FROM public.mhai_current_user() THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: the decider must be the signed-in user';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE POLICY platform_hospital_release_append ON audit_log FOR INSERT TO mhai_platform
    WITH CHECK (action = 'hospital.accounts_released' AND hospital_id IS NULL AND actor_id IS NOT NULL);

-- +goose Down

DROP POLICY platform_hospital_release_append ON audit_log;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_feedback_transition_check() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.status NOT IN ('recorded', 'pending_review') THEN
            RAISE EXCEPTION USING ERRCODE = 'check_violation',
                MESSAGE = 'feedback_events: a row starts recorded or pending_review';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id
       OR NEW.hospital_id IS DISTINCT FROM OLD.hospital_id
       OR NEW.query_id IS DISTINCT FROM OLD.query_id
       OR NEW.submitted_by IS DISTINCT FROM OLD.submitted_by
       OR NEW.action IS DISTINCT FROM OLD.action
       OR NEW.reason IS DISTINCT FROM OLD.reason
       OR NEW.corrected_diagnosis IS DISTINCT FROM OLD.corrected_diagnosis
       OR NEW.client_created_at IS DISTINCT FROM OLD.client_created_at
       OR NEW.request_id IS DISTINCT FROM OLD.request_id
       OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: a submitted feedback does not change';
    END IF;
    IF OLD.status <> 'pending_review' THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: this feedback is final';
    END IF;
    IF NEW.status = 'pending_review' THEN
        -- The assignment: nothing but the assignee changes.
        IF NEW.decided_by IS DISTINCT FROM OLD.decided_by
           OR NEW.decided_at IS DISTINCT FROM OLD.decided_at
           OR NEW.rejection_code IS DISTINCT FROM OLD.rejection_code
           OR NEW.rejection_note IS DISTINCT FROM OLD.rejection_note THEN
            RAISE EXCEPTION USING ERRCODE = 'check_violation',
                MESSAGE = 'feedback_events: a waiting correction changes only its assignee';
        END IF;
        IF NEW.assigned_to IS NOT DISTINCT FROM OLD.assigned_to THEN
            -- A stay that changes nothing is not a transition (as 00011).
            RAISE EXCEPTION USING ERRCODE = 'check_violation',
                MESSAGE = 'feedback_events: a waiting correction is approved, rejected or withdrawn';
        END IF;
        BEGIN
            PERFORM 1 FROM public.users a
            WHERE a.id = public.mhai_current_user() AND a.is_active AND a.hospital_id = NEW.hospital_id
              AND EXISTS (SELECT 1 FROM public.user_roles r WHERE r.user_id = a.id AND r.role = 'hospital_admin');
            IF NOT FOUND THEN
                RAISE EXCEPTION USING ERRCODE = 'check_violation',
                    MESSAGE = 'feedback_events: only a hospital admin of the hospital assigns a reviewer';
            END IF;
            IF NEW.assigned_to IS NOT NULL THEN
                PERFORM 1 FROM public.users u
                WHERE u.id = NEW.assigned_to AND u.is_active AND u.hospital_id = NEW.hospital_id
                  AND (u.password_hash IS NOT NULL OR u.oidc_subject IS NOT NULL)
                  AND u.id IS DISTINCT FROM NEW.submitted_by
                  AND EXISTS (SELECT 1 FROM public.user_roles r WHERE r.user_id = u.id AND r.role = 'clinician')
                FOR SHARE OF u;
                IF NOT FOUND THEN
                    RAISE EXCEPTION USING ERRCODE = 'check_violation',
                        MESSAGE = 'feedback_events: the reviewer must be an active clinician of the hospital, not the submitter';
                END IF;
            END IF;
        END;
        RETURN NEW;
    END IF;
    IF NEW.assigned_to IS DISTINCT FROM OLD.assigned_to THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: a decision does not move the assignee';
    END IF;
    IF NEW.status NOT IN ('approved', 'rejected', 'withdrawn') THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: a waiting correction is approved, rejected or withdrawn';
    END IF;
    IF NEW.status = 'withdrawn' AND NEW.submitted_by IS DISTINCT FROM public.mhai_current_user() THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: only the submitter withdraws';
    END IF;
    IF NEW.status IN ('approved', 'rejected') AND NEW.decided_by IS DISTINCT FROM public.mhai_current_user() THEN
        RAISE EXCEPTION USING ERRCODE = 'check_violation',
            MESSAGE = 'feedback_events: the decider must be the signed-in user';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- The runner acts as mhai_analyst_rules while it replaces its function
-- (as 00030 did), and only for that.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT pg_has_role(current_user, 'mhai_analyst_rules', 'MEMBER') THEN
        EXECUTE format('GRANT %I TO %I', 'mhai_analyst_rules', current_user);
        PERFORM set_config('mhai.mhai_analyst_rules_granted', 'yes', false);
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_remove_analyst(p_user uuid) RETURNS boolean
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
DECLARE
    v_h  uuid;
    v_by uuid;
BEGIN
    v_h := public.mhai_analyst_person(p_user);
    SELECT a.by_user INTO v_by FROM public.mhai_analyst_actor() a;
    PERFORM public.mhai_analyst_check_grantor(v_by, v_h);
    PERFORM public.mhai_analyst_lock(v_h);
    DELETE FROM public.user_roles r WHERE r.user_id = p_user AND r.role = 'analyst';
    RETURN FOUND;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
BEGIN
    IF current_setting('mhai.mhai_analyst_rules_granted', true) = 'yes' THEN
        EXECUTE format('REVOKE %I FROM %I', 'mhai_analyst_rules', current_user);
        PERFORM set_config('mhai.mhai_analyst_rules_granted', '', false);
    END IF;
END
$$;
-- +goose StatementEnd

DROP FUNCTION mhai_platform_releasing(uuid);
