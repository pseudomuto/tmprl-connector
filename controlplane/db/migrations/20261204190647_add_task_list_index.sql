-- +goose Up
-- create index "tasks_by_account_created" to table: "tasks"
CREATE INDEX "tasks_by_account_created" ON "tasks" ("account_id", "created_at" DESC, "id" DESC);

-- +goose Down
-- reverse: create index "tasks_by_account_created" to table: "tasks"
DROP INDEX "tasks_by_account_created";
