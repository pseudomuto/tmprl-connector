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

-- An identity provider registers an OIDC issuer for an account: tokens from
-- that issuer carrying that audience belong to the account. (issuer, audience)
-- is unique, not issuer alone, because a shared issuer like Google serves many
-- accounts, each with its own client ID as the audience. The foreign key has no
-- ON DELETE CASCADE because accounts are soft-deleted; their providers stay,
-- and loaders skip them by joining on accounts.deleted_at. IDs are sequential,
-- which is safe because every lookup is scoped by account_id: a guessed ID from
-- another account is a plain no-rows lookup (NotFound).
CREATE TABLE identity_providers (
  id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id         text NOT NULL REFERENCES accounts (id),
  issuer             text NOT NULL CHECK (issuer LIKE 'https://%'),
  audience           text NOT NULL CHECK (audience <> ''),
  require_role_claim boolean NOT NULL DEFAULT false,
  role_claims        jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(role_claims) = 'array'),
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT identity_providers_issuer_audience_key UNIQUE (issuer, audience)
);

CREATE INDEX identity_providers_account_id_idx ON identity_providers (account_id);
