-- Longer idle timeouts (owner, 1 Dec 2026). A new hospital's
-- idle_timeout_minutes now defaults to 30 (was 15, from 00001). Existing
-- rows keep the value they hold: this changes the column default only, and
-- each hospital's admin can now choose 5, 10, 15, 30, 60 or 120 minutes
-- (internal/hospital Limits; a longer choice still needs a step-up code).
-- Core's fallback for a hospital with no settings row is also 30
-- (auth.hospitalIdleMinutes); platform accounts are 60.
-- NUMBERED 00064: 00063 is the platform retention sweep.

-- +goose Up
ALTER TABLE hospital_settings ALTER COLUMN idle_timeout_minutes SET DEFAULT 30;

-- +goose Down
ALTER TABLE hospital_settings ALTER COLUMN idle_timeout_minutes SET DEFAULT 15;
