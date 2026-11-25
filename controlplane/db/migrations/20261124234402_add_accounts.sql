-- +goose Up
-- create "accounts" table
CREATE TABLE "accounts" ("id" text NOT NULL, "name" text NOT NULL, "created_at" timestamptz NOT NULL DEFAULT now(), "updated_at" timestamptz NOT NULL DEFAULT now(), "deleted_at" timestamptz NULL, PRIMARY KEY ("id"), CONSTRAINT "accounts_id_check" CHECK (id ~ '^[a-z][a-z0-9]{4,19}$'::text));

-- +goose Down
-- reverse: create "accounts" table
DROP TABLE "accounts";
