-- Queries for the tasks table. sqlc generates
-- controlplane/internal/store/internal/dbq from these (`dev generate`).
--
-- Every query but ListUnfinishedTasks is scoped to one account, so a task ID
-- from another account is never found. ListUnfinishedTasks is the sweeper's,
-- which restarts every unfinished task's workflow whatever its account. A
-- change that depends on a task's current state runs in a transaction that
-- locks the row first with GetTaskForUpdate; see the store.

-- name: CreateTask :one
INSERT INTO tasks (
  account_id, site_id, kind, params, manifest, images, permissions, state,
  state_reason, created_by, created_by_email, retention, temporal_access
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, 'BLOCKED', 'not yet scheduled', $8, $9, $10, $11
) RETURNING *;

-- name: GetTask :one
SELECT * FROM tasks WHERE account_id = $1 AND id = $2;

-- name: GetTaskForUpdate :one
-- Reads a task and locks its row until the transaction ends, so a transition
-- checks the state it then writes over.
SELECT * FROM tasks WHERE account_id = $1 AND id = $2 FOR UPDATE;

-- name: ListTasks :many
-- Pages through an account's tasks, newest first: those strictly after the
-- (@after_created_at, @after_id) cursor when @has_after is set, at most @lim
-- of them. An empty @site_id or @state matches every site or state.
SELECT * FROM tasks
WHERE account_id = @account_id
  AND (@site_id::text = '' OR site_id = @site_id)
  AND (@state::text = '' OR state = @state)
  AND (NOT @has_after::bool OR (created_at, id) < (@after_created_at::timestamptz, @after_id::uuid))
ORDER BY created_at DESC, id DESC
LIMIT @lim;

-- name: SetTaskWaitState :one
UPDATE tasks SET state = $3, state_reason = $4, updated_at = now()
WHERE account_id = $1 AND id = $2
RETURNING *;

-- name: SetTaskFinished :one
-- Moves a task to a finished state, which also stamps finished_at.
UPDATE tasks
SET state = $3, state_reason = $4, updated_at = now(), finished_at = now()
WHERE account_id = $1 AND id = $2
RETURNING *;

-- name: ListUnfinishedTaskIDs :many
-- A site's tasks that aren't in a finished state, which still have a
-- workflow to end if the site goes away.
SELECT id::text FROM tasks
WHERE account_id = $1 AND site_id = $2
  AND state NOT IN ('SUCCEEDED', 'FAILED', 'CANCELLED', 'EXPIRED')
ORDER BY created_at, id;

-- name: SetTaskState :one
-- Moves a task to an unfinished state the site reported.
UPDATE tasks
SET state = $3, state_reason = $4, updated_at = now(), last_reported_at = now()
WHERE account_id = $1 AND id = $2
RETURNING *;

-- name: SetTaskReported :one
-- Moves a task to a finished state the site reported, with its result (NULL
-- for none), which also stamps finished_at.
UPDATE tasks
SET state = $3, state_reason = $4, result = $5, updated_at = now(),
    finished_at = now(), last_reported_at = now()
WHERE account_id = $1 AND id = $2
RETURNING *;

-- name: SetTaskReportedAgain :one
-- Notes that the site repeated the state a task is already in. Nothing else
-- changes, but the site is still talking, so the silence timer restarts.
UPDATE tasks SET last_reported_at = now()
WHERE account_id = $1 AND id = $2
RETURNING *;

-- name: SetTaskCancelRequested :one
-- Records that a delivered task should be cancelled. It leaves updated_at
-- alone: that's when the task's state (or its reason) last changed, and a
-- cancel request changes neither. A site's silence is judged by
-- last_reported_at, which this leaves alone too.
UPDATE tasks SET cancel_requested_at = now()
WHERE account_id = $1 AND id = $2
RETURNING *;

-- name: ListDeliveries :many
-- A site's PENDING tasks, oldest first, at most @lim of them.
SELECT * FROM tasks
WHERE account_id = @account_id AND site_id = @site_id AND state = 'PENDING'
ORDER BY created_at, id
LIMIT @lim;

-- name: ListCancellations :many
-- The IDs of a site's delivered tasks that have a cancel request, oldest
-- request first, at most @lim of them.
SELECT id::text FROM tasks
WHERE account_id = @account_id AND site_id = @site_id
  AND state IN ('ACCEPTED', 'RUNNING')
  AND cancel_requested_at IS NOT NULL
ORDER BY cancel_requested_at, id
LIMIT @lim;

-- name: ListUnfinishedTasks :many
-- Pages through every account's tasks that aren't in a finished state, by
-- account and then ID: those strictly after the (@after_account_id,
-- @after_id) cursor when @has_after is set, at most @lim of them. The order is
-- by the uuid, as the cursor compares it, not by the text of the id::text
-- output column (the names are qualified so ORDER BY doesn't bind to it).
SELECT account_id, id::text FROM tasks
WHERE state NOT IN ('SUCCEEDED', 'FAILED', 'CANCELLED', 'EXPIRED')
  AND (NOT @has_after::bool OR (account_id, id) > (@after_account_id::text, @after_id::uuid))
ORDER BY tasks.account_id, tasks.id
LIMIT @lim;
