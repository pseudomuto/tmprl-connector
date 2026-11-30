-- Queries for the sites table. sqlc generates
-- controlplane/internal/store/internal/dbq from these (`dev generate`).
--
-- Every query is scoped to one account, so a site ID from another account is
-- never found. CreateSite runs after locking the account with
-- GetAccountForUpdate; see the store.

-- name: CreateSite :one
INSERT INTO sites (account_id, id, description) VALUES ($1, $2, $3) RETURNING *;

-- name: GetSite :one
SELECT * FROM sites WHERE account_id = $1 AND id = $2;

-- name: ListSites :many
SELECT * FROM sites WHERE account_id = $1 ORDER BY id;

-- name: SetSiteDescription :one
UPDATE sites SET description = $3, updated_at = now()
WHERE account_id = $1 AND id = $2
RETURNING *;

-- name: DeleteSite :one
DELETE FROM sites WHERE account_id = $1 AND id = $2 RETURNING *;
