-- Queries for the accounts table. sqlc generates
-- controlplane/internal/store/internal/dbq from these (`dev generate`).
--
-- Changes that depend on an account's current state (renaming only an active
-- account, deleting only an active one) run in a transaction that locks the
-- row first with GetAccountForUpdate; see the store.

-- name: CreateAccount :one
INSERT INTO accounts (id, name) VALUES ($1, $2) RETURNING *;

-- name: GetAccountForUpdate :one
-- Reads an account and locks its row until the transaction ends. Run it
-- first in any transaction that decides what to change from the account's
-- current state: if another transaction holds the lock, this waits and then
-- returns the row as that transaction left it.
SELECT * FROM accounts WHERE id = $1 FOR UPDATE;

-- name: SetAccountName :one
UPDATE accounts SET name = $2, updated_at = now() WHERE id = $1 RETURNING *;

-- name: MarkAccountDeleted :one
UPDATE accounts SET deleted_at = now(), updated_at = now() WHERE id = $1 RETURNING *;

-- name: MarkAccountRestored :one
UPDATE accounts SET deleted_at = NULL, updated_at = now() WHERE id = $1 RETURNING *;

-- name: CreatePlatformAccount :exec
-- Ensures the platform account exists.
INSERT INTO accounts (id, name) VALUES ('platform', 'Platform')
ON CONFLICT (id) DO NOTHING;

-- name: ListActiveAccountIDs :many
SELECT id FROM accounts WHERE deleted_at IS NULL ORDER BY id;

-- name: GetAccount :one
-- Reads an account in any state, without locking it.
SELECT * FROM accounts WHERE id = $1;

-- name: ListAccounts :many
-- Pages through accounts in ID order: those after @after, at most @lim of
-- them, with deleted ones only when @include_deleted is set.
SELECT * FROM accounts
WHERE id > @after AND (@include_deleted::bool OR deleted_at IS NULL)
ORDER BY id
LIMIT @lim;
