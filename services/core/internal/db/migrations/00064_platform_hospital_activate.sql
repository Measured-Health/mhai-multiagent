-- Activating a hospital from the platform app (POST
-- /platform/hospitals/{id}/activate; mhai-web's Activate hospital button).
--
-- A hospital added from the platform app (00059) starts setup_incomplete,
-- and asking a question needs an active one. Until now only the
-- provisioning CLI (core hospitals activate, 00010) could activate a
-- hospital, so a hospital added on the platform had no way to start
-- consultations from any screen.
--
-- mhai_platform gains:
--   - hospitals: one more status move for 00060's trigger,
--     setup_incomplete -> active. It still can never activate a
--     deactivated hospital without its open record (that is a
--     reactivation), take a hospital back into set-up, or start, finish or
--     reverse a removal. Moving to active cancels nothing: 00009's trigger
--     only fires when a hospital leaves active.
--   - audit_log: hospital.activated with an actor and no hospital (the
--     hospital is in the payload, as hospital.deactivated). The
--     provisioning CLI's own row (00010: no actor, the hospital set) is
--     unchanged.

-- +goose Up

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_platform_status_guard() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    IF NEW.status IS NOT DISTINCT FROM OLD.status THEN
        RETURN NEW;
    END IF;
    IF OLD.status IN ('active', 'setup_incomplete') AND NEW.status = 'deactivated' THEN
        RETURN NEW;
    END IF;
    -- 00064: activating a hospital whose set-up is finished.
    IF OLD.status = 'setup_incomplete' AND NEW.status = 'active' THEN
        RETURN NEW;
    END IF;
    IF OLD.status = 'deactivated' AND EXISTS (
            SELECT 1 FROM public.hospital_deactivations d
            WHERE d.hospital_id = NEW.id AND d.reactivated_at IS NULL AND d.from_status = NEW.status) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'hospital status change refused for the platform role' USING ERRCODE = 'insufficient_privilege';
END
$$;
-- +goose StatementEnd

CREATE POLICY platform_hospital_activate_append ON audit_log FOR INSERT TO mhai_platform
    WITH CHECK (action = 'hospital.activated' AND hospital_id IS NULL AND actor_id IS NOT NULL);

-- +goose Down

DROP POLICY platform_hospital_activate_append ON audit_log;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION mhai_platform_status_guard() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    IF NEW.status IS NOT DISTINCT FROM OLD.status THEN
        RETURN NEW;
    END IF;
    IF OLD.status IN ('active', 'setup_incomplete') AND NEW.status = 'deactivated' THEN
        RETURN NEW;
    END IF;
    IF OLD.status = 'deactivated' AND EXISTS (
            SELECT 1 FROM public.hospital_deactivations d
            WHERE d.hospital_id = NEW.id AND d.reactivated_at IS NULL AND d.from_status = NEW.status) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'hospital status change refused for the platform role' USING ERRCODE = 'insufficient_privilege';
END
$$;
-- +goose StatementEnd
