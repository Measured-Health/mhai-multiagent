-- Paste your clinical notes, PR 3: the per-hospital switch
-- (docs/specs/2026-12-08-clinical-notes-input-design.md §3.3, §8.4, §15).
-- NUMBERED 00070: 00069 is interactive consultations.
--
-- 1. hospital_model_policy gains notes_input: 'off' (the default, for every
--    existing row and every new one) or 'parser' (v1: the deterministic
--    parser in the worker). A hospital with no row is off. Phase 2's
--    'parser_and_model' is not a value yet: it needs its own migration.
--    Nothing else is stored: the pasted notes never reach the database.
--
-- 2. Who may change it (owner, 8 Dec 2026, design §14 Q6):
--      mhai_platform  UPDATE (notes_input), as the rest of the policy: a
--                     platform admin turns it on (with a fresh step-up code,
--                     checked by core) or off.
--      mhai_gateway   nothing on the table. A hospital admin turns it off
--                     through mhai_notes_input_off(actor), which writes only
--                     'off', only for the caller's hospital, under the
--                     policy's advisory lock (as mhai_interactive_off).
--
-- 3. Who may read it: mhai_notes_input_position(hospital), a definer that
--    answers 'off' or 'parser'. mhai_auth calls it at sign-in (the login
--    user's features.notes_input) and mhai_gateway on every
--    POST /notes/extract. A caller acting as mhai_gateway, or with a
--    hospital set, learns only its own hospital's value (any other is
--    'off'), as mhai_analysis_position.
--
-- 4. The platform's audit entry for a change (hospital.notes_input_changed,
--    no hospital, an actor) gets its own append policy, as each platform
--    action has since 00059. The hospital admin's switch-off and every
--    notes.extracted entry are the gateway's own (gateway_append, 00003).

-- +goose Up

ALTER TABLE hospital_model_policy
    ADD COLUMN notes_input text NOT NULL DEFAULT 'off',
    ADD CONSTRAINT hospital_model_policy_notes_input_check CHECK (notes_input IN ('off', 'parser'));
GRANT UPDATE (notes_input) ON hospital_model_policy TO mhai_platform;

-- +goose StatementBegin
CREATE FUNCTION mhai_notes_input_position(p_hospital uuid) RETURNS text
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT CASE
        WHEN p_hospital IS NULL THEN 'off'
        WHEN (pg_catalog.current_setting('role') = 'mhai_gateway' OR public.mhai_current_hospital() IS NOT NULL)
             AND p_hospital IS DISTINCT FROM public.mhai_current_hospital() THEN 'off'
        ELSE coalesce((SELECT CASE WHEN p.notes_input = 'parser' THEN 'parser' ELSE 'off' END
                       FROM public.hospital_model_policy p WHERE p.hospital_id = p_hospital), 'off') END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_notes_input_position(uuid) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_notes_input_position(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_notes_input_position(uuid) TO mhai_gateway, mhai_auth;

-- The hospital admin's switch-off: off, for the caller's hospital, nothing
-- else. Returns the value it replaced ('off' when there was nothing to do:
-- no row is off already, so none is inserted).
CREATE POLICY notes_input_off_update ON hospital_model_policy FOR UPDATE TO mhai_migrate
    USING (current_setting('mhai.notes_input_off', true) = 'on' AND hospital_id = mhai_current_hospital())
    WITH CHECK (current_setting('mhai.notes_input_off', true) = 'on' AND hospital_id = mhai_current_hospital()
                AND notes_input = 'off');
-- +goose StatementBegin
CREATE FUNCTION mhai_notes_input_off(p_actor uuid) RETURNS text
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    SET mhai.notes_input_off = 'on'
    AS $$
DECLARE
    hid uuid := public.mhai_current_hospital();
    old text;
BEGIN
    IF hid IS NULL THEN
        RAISE EXCEPTION USING ERRCODE = 'no_data_found', MESSAGE = 'mhai_notes_input_off: no hospital';
    END IF;
    -- The platform's policy writes take the same lock, so a switch-off and
    -- a platform change never interleave and neither undoes the other.
    PERFORM pg_advisory_xact_lock(hashtext('mhai.model_policy'), hashtext(hid::text));
    SELECT p.notes_input INTO old FROM public.hospital_model_policy p WHERE p.hospital_id = hid FOR UPDATE;
    IF NOT FOUND THEN
        RETURN 'off';
    END IF;
    IF old IS DISTINCT FROM 'off' THEN
        UPDATE public.hospital_model_policy p SET notes_input = 'off', updated_by = p_actor, updated_at = now()
        WHERE p.hospital_id = hid;
    END IF;
    RETURN old;
END
$$;
-- +goose StatementEnd
ALTER FUNCTION mhai_notes_input_off(uuid) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_notes_input_off(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_notes_input_off(uuid) TO mhai_gateway;

CREATE POLICY platform_notes_input_append ON audit_log FOR INSERT TO mhai_platform
    WITH CHECK (action = 'hospital.notes_input_changed' AND hospital_id IS NULL AND actor_id IS NOT NULL);

-- +goose Down
DROP POLICY platform_notes_input_append ON audit_log;
DROP FUNCTION mhai_notes_input_off(uuid);
DROP POLICY notes_input_off_update ON hospital_model_policy;
DROP FUNCTION mhai_notes_input_position(uuid);
REVOKE UPDATE (notes_input) ON hospital_model_policy FROM mhai_platform;
ALTER TABLE hospital_model_policy DROP CONSTRAINT hospital_model_policy_notes_input_check, DROP COLUMN notes_input;
