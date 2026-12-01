-- A clinician's unsent consultation, kept so it survives a sign-out
-- (GET, PUT and DELETE /me/draft; docs/specs/2026-12-01-draft-autosave-design.md).
--
-- One row per user (the latest save wins). The body (the form's fields and
-- the linked patient's id, if any) is sealed by core with AES-256-GCM
-- under a key derived from the MFA master key, bound to the row's hospital
-- and user (the additional data), so the database never holds the text in
-- the clear and a body copied into another row doesn't open. The columns in
-- the clear are ids and times only.
--
-- Access:
--   - mhai_gateway: its own row only (hospital and user both the caller's,
--     mhai_current_user()), read, write and delete. No other role holds a
--     grant on the table.
--   - Deleted with the account's or the hospital's access, whatever path
--     made the change (the hospital admin's route, staff removal, the
--     platform app, the CLI or a manual UPDATE): two AFTER UPDATE triggers,
--     users.is_active true -> false and hospitals.status away from active,
--     run SECURITY DEFINER functions owned by mhai_migrate (as 00009's
--     cancellations). FORCE ROW LEVEL SECURITY holds the owner too, so
--     mhai_migrate gets policies scoped to exactly those rows.
--   - Expiry: a draft lives 24 hours from its last save (expires_at). Core
--     never serves an expired row, and mhai_sweep_drafts (SECURITY DEFINER,
--     owned by mhai_migrate, run by mhai_auth only, as 00006's
--     mhai_sweep_idempotency) hard-deletes expired rows on core's sweeper
--     tick. Its policies see and delete only expired rows.
--   - The foreign keys cascade, so a deleted account or hospital never
--     leaves a draft behind.

-- +goose Up

CREATE TABLE user_drafts (
    user_id     uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    hospital_id uuid NOT NULL REFERENCES hospitals (id) ON DELETE CASCADE,
    body_enc    bytea NOT NULL CHECK (octet_length(body_enc) BETWEEN 29 AND 32768),
    saved_at    timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    CHECK (expires_at > saved_at AND expires_at <= saved_at + interval '24 hours')
);
CREATE INDEX user_drafts_expires_idx ON user_drafts (expires_at);
CREATE INDEX user_drafts_hospital_idx ON user_drafts (hospital_id);
ALTER TABLE user_drafts OWNER TO mhai_migrate;
ALTER TABLE user_drafts ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;

-- The clinician's own row, nothing else.
GRANT SELECT (user_id, hospital_id, body_enc, saved_at, expires_at),
      INSERT (user_id, hospital_id, body_enc, saved_at, expires_at),
      UPDATE (body_enc, saved_at, expires_at),
      DELETE ON user_drafts TO mhai_gateway;
CREATE POLICY gateway_own ON user_drafts TO mhai_gateway
    USING (hospital_id = mhai_current_hospital() AND user_id = mhai_current_user())
    WITH CHECK (hospital_id = mhai_current_hospital() AND user_id = mhai_current_user());

-- The owner (the definer functions below) sees and deletes only the rows
-- of an inactive account or a hospital that isn't active, or an expired
-- row.
CREATE POLICY forget_read ON user_drafts FOR SELECT TO mhai_migrate
    USING (expires_at < now()
           OR EXISTS (SELECT 1 FROM users u WHERE u.id = user_drafts.user_id AND NOT u.is_active)
           OR EXISTS (SELECT 1 FROM hospitals h WHERE h.id = user_drafts.hospital_id AND h.status <> 'active'));
CREATE POLICY forget_delete ON user_drafts FOR DELETE TO mhai_migrate
    USING (expires_at < now()
           OR EXISTS (SELECT 1 FROM users u WHERE u.id = user_drafts.user_id AND NOT u.is_active)
           OR EXISTS (SELECT 1 FROM hospitals h WHERE h.id = user_drafts.hospital_id AND h.status <> 'active'));

-- +goose StatementBegin
CREATE FUNCTION mhai_forget_user_draft() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    DELETE FROM public.user_drafts d WHERE d.user_id = NEW.id;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION mhai_forget_hospital_drafts() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    DELETE FROM public.user_drafts d WHERE d.hospital_id = NEW.id;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- Deletes at most batch expired drafts (1 to 10000) and returns how many.
-- +goose StatementBegin
CREATE FUNCTION mhai_sweep_drafts(batch integer) RETURNS bigint
    LANGUAGE sql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $$
    WITH doomed AS (
        SELECT d.user_id FROM public.user_drafts d
        WHERE d.expires_at < now()
        ORDER BY d.expires_at
        LIMIT GREATEST(LEAST(batch, 10000), 1)
    ), gone AS (
        DELETE FROM public.user_drafts d USING doomed x
        WHERE d.user_id = x.user_id AND d.expires_at < now()
        RETURNING 1
    )
    SELECT count(*) FROM gone
$$;
-- +goose StatementEnd

ALTER FUNCTION mhai_forget_user_draft() OWNER TO mhai_migrate;
ALTER FUNCTION mhai_forget_hospital_drafts() OWNER TO mhai_migrate;
ALTER FUNCTION mhai_sweep_drafts(integer) OWNER TO mhai_migrate;
REVOKE ALL ON FUNCTION mhai_forget_user_draft(), mhai_forget_hospital_drafts(), mhai_sweep_drafts(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mhai_sweep_drafts(integer) TO mhai_auth;

CREATE TRIGGER users_forget_draft AFTER UPDATE OF is_active ON users
    FOR EACH ROW WHEN (OLD.is_active AND NOT NEW.is_active)
    EXECUTE FUNCTION mhai_forget_user_draft();
CREATE TRIGGER hospitals_forget_drafts AFTER UPDATE OF status ON hospitals
    FOR EACH ROW WHEN (OLD.status = 'active' AND NEW.status <> 'active')
    EXECUTE FUNCTION mhai_forget_hospital_drafts();

-- +goose Down
DROP TRIGGER hospitals_forget_drafts ON hospitals;
DROP TRIGGER users_forget_draft ON users;
DROP FUNCTION mhai_sweep_drafts(integer);
DROP FUNCTION mhai_forget_hospital_drafts();
DROP FUNCTION mhai_forget_user_draft();
DROP TABLE user_drafts;
