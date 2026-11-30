-- +goose Up
-- create "sites" table
CREATE TABLE "sites" ("account_id" text NOT NULL, "id" text NOT NULL, "description" text NOT NULL DEFAULT '', "created_at" timestamptz NOT NULL DEFAULT now(), "updated_at" timestamptz NOT NULL DEFAULT now(), PRIMARY KEY ("account_id", "id"), CONSTRAINT "sites_account_id_fkey" FOREIGN KEY ("account_id") REFERENCES "accounts" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION, CONSTRAINT "sites_id_check" CHECK ((id ~ '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'::text) AND (length(id) <= 63)));

-- +goose Down
-- reverse: create "sites" table
DROP TABLE "sites";
