-- Queries for the identity_providers table. sqlc generates
-- controlplane/internal/store/internal/dbq from these (`dev generate`).

-- name: CreateIdentityProvider :one
INSERT INTO identity_providers (account_id, issuer, audience, require_role_claim, role_claims)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetIdentityProvider :one
SELECT * FROM identity_providers WHERE account_id = $1 AND id = $2;

-- name: GetIdentityProviderForUpdate :one
-- Reads a provider and locks its row until the transaction ends.
SELECT * FROM identity_providers WHERE account_id = $1 AND id = $2 FOR UPDATE;

-- name: ListIdentityProviders :many
SELECT * FROM identity_providers WHERE account_id = $1 ORDER BY created_at, id;

-- name: UpdateIdentityProvider :one
UPDATE identity_providers
SET issuer = $3,
    audience = $4,
    require_role_claim = $5,
    role_claims = $6,
    updated_at = now()
WHERE account_id = $1 AND id = $2
RETURNING *;

-- name: DeleteIdentityProvider :one
DELETE FROM identity_providers WHERE account_id = $1 AND id = $2 RETURNING *;

-- name: ListActiveIdentityProviders :many
-- Lists every provider whose account is not deleted, for loading the issuer
-- registrations.
SELECT p.*
FROM identity_providers p
JOIN accounts a ON a.id = p.account_id
WHERE a.deleted_at IS NULL
ORDER BY p.created_at, p.id;

-- name: CountIdentityProviders :one
SELECT count(*) FROM identity_providers WHERE account_id = $1;

-- name: UpsertPlatformIdentityProvider :one
-- Creates the platform account's provider, or updates it if the platform
-- account already registers (issuer, audience). Returns no row if another
-- account registers it.
INSERT INTO identity_providers (account_id, issuer, audience, require_role_claim, role_claims)
VALUES ('platform', $1, $2, $3, $4)
ON CONFLICT (issuer, audience) DO UPDATE
  SET require_role_claim = EXCLUDED.require_role_claim,
      role_claims = EXCLUDED.role_claims,
      updated_at = now()
  WHERE identity_providers.account_id = 'platform'
RETURNING *;

-- name: LockIssuer :exec
-- Serializes writes of providers for one issuer until the transaction ends,
-- so checking who else uses the issuer and then writing is atomic.
SELECT pg_advisory_xact_lock(hashtext(sqlc.arg(issuer)::text));

-- name: IssuerUsedByOtherAccount :one
-- Reports whether any provider for the issuer belongs to an account other
-- than the given one, deleted accounts included.
SELECT EXISTS (
  SELECT 1 FROM identity_providers
  WHERE issuer = sqlc.arg(issuer) AND account_id <> sqlc.arg(account_id)
);
