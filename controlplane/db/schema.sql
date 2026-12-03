-- The control plane's desired schema. Edit this file, then run
-- `dev migrate:diff <name>` to generate the migration that gets a database
-- here. Never edit the files in migrations/ by hand.

-- An account is a tenant. Its ID appears in site certificates
-- (tmprl://accounts/<id>), so it never changes, and the CHECK mirrors
-- identity.ValidateAccountID. Accounts are soft-deleted via deleted_at.
CREATE TABLE accounts (
  id         text PRIMARY KEY CHECK (id ~ '^[a-z][a-z0-9]{4,19}$'),
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);

-- A site is where an account runs the operator, and belongs to exactly one
-- account. Its ID appears in the site's certificate (tmprl://sites/<id>), so
-- it never changes, and the CHECK mirrors identity.ValidateSiteID. IDs are
-- unique per account, since every certificate also carries the account.
-- Deleting a site removes the row, so its ID can be reused.
--
-- The status columns are written by the site workflow from the site's
-- heartbeats, never by users. last_contact_at is NULL until the first
-- heartbeat is recorded and moves at most once a minute.
CREATE TABLE sites (
  account_id       text NOT NULL REFERENCES accounts (id),
  id               text NOT NULL CHECK (id ~ '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$' AND length(id) <= 63),
  description      text NOT NULL DEFAULT '',
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  last_contact_at  timestamptz,
  operator_version text NOT NULL DEFAULT '',
  tasks_enabled    boolean NOT NULL DEFAULT false,
  allowed_images   text[] NOT NULL DEFAULT '{}',
  PRIMARY KEY (account_id, id)
);
