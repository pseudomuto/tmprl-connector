-- +goose Up
-- modify "tasks" table
ALTER TABLE "tasks" ADD COLUMN "last_reported_at" timestamptz NULL;

-- +goose Down
-- reverse: modify "tasks" table
ALTER TABLE "tasks" DROP COLUMN "last_reported_at";
