-- +goose Up
-- create "identity_providers" table
CREATE TABLE "identity_providers" ("id" bigint NOT NULL GENERATED ALWAYS AS IDENTITY, "account_id" text NOT NULL, "issuer" text NOT NULL, "audience" text NOT NULL, "require_role_claim" boolean NOT NULL DEFAULT false, "role_claims" jsonb NOT NULL DEFAULT '[]', "created_at" timestamptz NOT NULL DEFAULT now(), "updated_at" timestamptz NOT NULL DEFAULT now(), PRIMARY KEY ("id"), CONSTRAINT "identity_providers_issuer_audience_key" UNIQUE ("issuer", "audience"), CONSTRAINT "identity_providers_account_id_fkey" FOREIGN KEY ("account_id") REFERENCES "accounts" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION, CONSTRAINT "identity_providers_audience_check" CHECK (audience <> ''::text), CONSTRAINT "identity_providers_issuer_check" CHECK (issuer ~~ 'https://%'::text), CONSTRAINT "identity_providers_role_claims_check" CHECK (jsonb_typeof(role_claims) = 'array'::text));
-- create index "identity_providers_account_id_idx" to table: "identity_providers"
CREATE INDEX "identity_providers_account_id_idx" ON "identity_providers" ("account_id");

-- +goose Down
-- reverse: create index "identity_providers_account_id_idx" to table: "identity_providers"
DROP INDEX "identity_providers_account_id_idx";
-- reverse: create "identity_providers" table
DROP TABLE "identity_providers";
