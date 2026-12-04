-- +goose Up
-- modify "tasks" table
ALTER TABLE "tasks" ADD COLUMN "result" jsonb NULL, ADD COLUMN "cancel_requested_at" timestamptz NULL;

-- +goose Down
-- reverse: modify "tasks" table
ALTER TABLE "tasks" DROP COLUMN "cancel_requested_at", DROP COLUMN "result";
