-- +goose Up
-- modify "tasks" table
ALTER TABLE "tasks" ADD CONSTRAINT "tasks_delivered_have_report_time" CHECK ((state <> ALL (ARRAY['ACCEPTED'::text, 'RUNNING'::text])) OR (last_reported_at IS NOT NULL));

-- +goose Down
-- reverse: modify "tasks" table
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_delivered_have_report_time";
