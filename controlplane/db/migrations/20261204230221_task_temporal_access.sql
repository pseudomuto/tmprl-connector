-- +goose Up
-- modify "tasks" table
ALTER TABLE "tasks" ADD COLUMN "temporal_access" boolean NOT NULL DEFAULT false;

-- +goose Down
-- reverse: modify "tasks" table
ALTER TABLE "tasks" DROP COLUMN "temporal_access";
