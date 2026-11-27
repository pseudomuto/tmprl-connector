-- The control plane's desired schema. Edit this file, then run
-- `dev migrate:diff <name>` to generate the migration that gets a database
-- here. Never edit the files in migrations/ by hand.

-- An account is a tenant. Its ID appears in service account certificates
-- (tmprl://accounts/<id>), so it never changes, and the CHECK mirrors
-- identity.ValidateAccountID. Accounts are soft-deleted via deleted_at.
CREATE TABLE accounts (
  id         text PRIMARY KEY CHECK (id ~ '^[a-z][a-z0-9]{4,19}$'),
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);
