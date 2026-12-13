-- Queries for the sites table. sqlc generates
-- controlplane/internal/store/internal/dbq from these (`dev generate`).
--
-- Every query but ListSiteHealth is scoped to one account, so a site ID from
-- another account is never found. ListSiteHealth is for global admins and
-- reads every active account. CreateSite runs after locking the account with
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

-- SetSiteStatus doesn't touch updated_at, which tracks user edits.
-- name: SetSiteStatus :execrows
UPDATE sites
SET last_contact_at = $3, operator_version = $4, tasks_enabled = $5, allowed_images = $6
WHERE account_id = $1 AND id = $2;

-- name: DeleteSite :one
DELETE FROM sites WHERE account_id = $1 AND id = $2 RETURNING *;

-- GetSiteForUpdate locks the site's row for the rest of the transaction, so
-- a health change is decided against the health it replaces. NO KEY UPDATE
-- still serializes status writes and deletes, but doesn't block inserts
-- whose foreign keys name the site (a new task, say).
-- name: GetSiteForUpdate :one
SELECT * FROM sites WHERE account_id = $1 AND id = $2 FOR NO KEY UPDATE;

-- name: SetSiteHealth :exec
UPDATE sites
SET health_state = $3, health_checks = $4, health_changed_at = $5
WHERE account_id = $1 AND id = $2;

-- name: InsertSiteHealthEvent :exec
INSERT INTO site_health_events (account_id, site_id, at, state, checks) VALUES ($1, $2, $3, $4, $5);

-- name: PruneSiteHealthEvents :execrows
DELETE FROM site_health_events WHERE account_id = $1 AND site_id = $2 AND at < $3;

-- name: ListSiteHealthEvents :many
SELECT id, at, state, checks FROM site_health_events
WHERE account_id = @account_id AND site_id = @site_id
ORDER BY at DESC, id DESC
LIMIT @lim;

-- ListSiteHealthEventsAfter pages past the event at (@at, @id).
-- name: ListSiteHealthEventsAfter :many
SELECT id, at, state, checks FROM site_health_events
WHERE account_id = @account_id AND site_id = @site_id
  AND (at < @at OR (at = @at AND id < @id))
ORDER BY at DESC, id DESC
LIMIT @lim;

-- ListSiteHealth pages through monitored sites of active accounts, by
-- account then site. A site last heard from before @no_contact_before (or
-- never) counts as UNKNOWN, as the API serves it.
-- name: ListSiteHealth :many
SELECT s.* FROM sites s JOIN accounts a ON a.id = s.account_id
WHERE a.deleted_at IS NULL
  AND s.health_state IS NOT NULL
  AND (s.account_id, s.id) > (@after_account_id::text, @after_site_id::text)
  AND (sqlc.narg('state')::text IS NULL OR sqlc.narg('state')::text =
    CASE WHEN s.last_contact_at IS NULL OR s.last_contact_at < @no_contact_before
      THEN 'UNKNOWN' ELSE s.health_state END)
ORDER BY s.account_id, s.id
LIMIT @lim;
