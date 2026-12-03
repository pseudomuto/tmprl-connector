-- +goose Up
-- create "tasks" table
CREATE TABLE "tasks" ("account_id" text NOT NULL, "site_id" text NOT NULL, "id" uuid NOT NULL DEFAULT gen_random_uuid(), "kind" text NOT NULL, "params" jsonb NOT NULL, "manifest" jsonb NOT NULL, "images" text[] NOT NULL, "permissions" jsonb NOT NULL, "state" text NOT NULL, "state_reason" text NOT NULL DEFAULT '', "created_by" text NOT NULL, "created_by_email" text NOT NULL DEFAULT '', "retention" interval NULL, "created_at" timestamptz NOT NULL DEFAULT now(), "updated_at" timestamptz NOT NULL DEFAULT now(), "finished_at" timestamptz NULL, PRIMARY KEY ("account_id", "id"), CONSTRAINT "tasks_account_id_site_id_fkey" FOREIGN KEY ("account_id", "site_id") REFERENCES "sites" ("account_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE, CONSTRAINT "tasks_state_check" CHECK (state = ANY (ARRAY['BLOCKED'::text, 'PENDING'::text, 'ACCEPTED'::text, 'RUNNING'::text, 'SUCCEEDED'::text, 'FAILED'::text, 'CANCELLED'::text, 'EXPIRED'::text])));
-- create index "tasks_by_site_and_state" to table: "tasks"
CREATE INDEX "tasks_by_site_and_state" ON "tasks" ("account_id", "site_id", "state");

-- +goose Down
-- reverse: create index "tasks_by_site_and_state" to table: "tasks"
DROP INDEX "tasks_by_site_and_state";
-- reverse: create "tasks" table
DROP TABLE "tasks";
