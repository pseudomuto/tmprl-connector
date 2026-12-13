-- +goose Up
-- modify "sites" table
ALTER TABLE "sites" ADD CONSTRAINT "sites_health_state_and_checks" CHECK (((health_state IS NULL) = (health_checks IS NULL)) AND ((health_state IS NULL) = (health_changed_at IS NULL)));

-- +goose Down
-- reverse: modify "sites" table
ALTER TABLE "sites" DROP CONSTRAINT "sites_health_state_and_checks";
