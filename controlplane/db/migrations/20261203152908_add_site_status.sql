-- +goose Up
-- modify "sites" table
ALTER TABLE "sites" ADD COLUMN "last_contact_at" timestamptz NULL, ADD COLUMN "operator_version" text NOT NULL DEFAULT '', ADD COLUMN "tasks_enabled" boolean NOT NULL DEFAULT false, ADD COLUMN "allowed_images" text[] NOT NULL DEFAULT '{}';

-- +goose Down
-- reverse: modify "sites" table
ALTER TABLE "sites" DROP COLUMN "allowed_images", DROP COLUMN "tasks_enabled", DROP COLUMN "operator_version", DROP COLUMN "last_contact_at";
