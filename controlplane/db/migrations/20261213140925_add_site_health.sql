-- +goose Up
-- modify "sites" table
ALTER TABLE "sites" ADD CONSTRAINT "sites_health_state_check" CHECK (health_state = ANY (ARRAY['UNKNOWN'::text, 'HEALTHY'::text, 'DEGRADED'::text, 'UNHEALTHY'::text])), ADD COLUMN "health_state" text NULL, ADD COLUMN "health_checks" jsonb NULL, ADD COLUMN "health_changed_at" timestamptz NULL;
-- create "site_health_events" table
CREATE TABLE "site_health_events" ("id" bigint NOT NULL GENERATED ALWAYS AS IDENTITY, "account_id" text NOT NULL, "site_id" text NOT NULL, "at" timestamptz NOT NULL, "state" text NULL, "checks" jsonb NULL, PRIMARY KEY ("id"), CONSTRAINT "site_health_events_account_id_site_id_fkey" FOREIGN KEY ("account_id", "site_id") REFERENCES "sites" ("account_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE, CONSTRAINT "site_health_events_state_check" CHECK (state = ANY (ARRAY['UNKNOWN'::text, 'HEALTHY'::text, 'DEGRADED'::text, 'UNHEALTHY'::text])));
-- create index "site_health_events_site_at" to table: "site_health_events"
CREATE INDEX "site_health_events_site_at" ON "site_health_events" ("account_id", "site_id", "at" DESC, "id" DESC);

-- +goose Down
-- reverse: create index "site_health_events_site_at" to table: "site_health_events"
DROP INDEX "site_health_events_site_at";
-- reverse: create "site_health_events" table
DROP TABLE "site_health_events";
-- reverse: modify "sites" table
ALTER TABLE "sites" DROP COLUMN "health_changed_at", DROP COLUMN "health_checks", DROP COLUMN "health_state", DROP CONSTRAINT "sites_health_state_check";
