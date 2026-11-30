-- v0.8.0: tenant-level forced MFA enrolment.
--
-- Additive only: existing tenants keep the permissive default so upgraded
-- deployments behave exactly as before until an operator flips the switch.
-- The switch is enforced at sign-in (password verified, then the tenant gate),
-- never by revoking existing sessions or by trimming stored secrets.

ALTER TABLE tenants ADD COLUMN IF NOT EXISTS require_mfa boolean NOT NULL DEFAULT false;
