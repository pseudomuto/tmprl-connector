-- The control plane's desired schema. Edit this file, then run
-- `dev migrate:diff <name>` to generate the migration that gets a database
-- here. Never edit the files in migrations/ by hand.

-- An account is a tenant. Its ID appears in site certificates
-- (tmprl://accounts/<id>), so it never changes, and the CHECK mirrors
-- identity.ValidateAccountID. Accounts are soft-deleted via deleted_at.
CREATE TABLE accounts (
  id         text PRIMARY KEY CHECK (id ~ '^[a-z][a-z0-9]{4,19}$'),
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);

-- A site is where an account runs the operator, and belongs to exactly one
-- account. Its ID appears in the site's certificate (tmprl://sites/<id>), so
-- it never changes, and the CHECK mirrors identity.ValidateSiteID. IDs are
-- unique per account, since every certificate also carries the account.
-- Deleting a site removes the row, so its ID can be reused, along with its
-- tasks.
--
-- The status and health columns are written by the site workflow from the
-- site's heartbeats, never by users. last_contact_at is NULL until the first
-- heartbeat is recorded and moves at most once a minute. health_state is NULL
-- while the site's monitoring is off; it's derived from health_checks
-- (internal/sitehealth), whose states it must agree with, and
-- health_changed_at moves only when a check's state or the overall state does.
-- The three health columns are all set or all NULL.
CREATE TABLE sites (
  account_id       text NOT NULL REFERENCES accounts (id),
  id               text NOT NULL CHECK (id ~ '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$' AND length(id) <= 63),
  description      text NOT NULL DEFAULT '',
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  last_contact_at  timestamptz,
  operator_version text NOT NULL DEFAULT '',
  tasks_enabled    boolean NOT NULL DEFAULT false,
  allowed_images   text[] NOT NULL DEFAULT '{}',
  health_state      text CHECK (health_state IN ('UNKNOWN', 'HEALTHY', 'DEGRADED', 'UNHEALTHY')),
  health_checks     jsonb,
  health_changed_at timestamptz,
  PRIMARY KEY (account_id, id),
  CONSTRAINT sites_health_state_and_checks CHECK (
    (health_state IS NULL) = (health_checks IS NULL) AND (health_state IS NULL) = (health_changed_at IS NULL)
  )
);

-- A site health event is one change to a site's health, as the site workflow
-- recorded it: a check's state or the overall state changed, or monitoring
-- turned off (state and checks NULL). The site workflow prunes a site's events
-- older than 90 days, and they go with their site.
CREATE TABLE site_health_events (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id text NOT NULL,
  site_id    text NOT NULL,
  at         timestamptz NOT NULL,
  state      text CHECK (state IN ('UNKNOWN', 'HEALTHY', 'DEGRADED', 'UNHEALTHY')),
  checks     jsonb,
  FOREIGN KEY (account_id, site_id) REFERENCES sites (account_id, id) ON DELETE CASCADE
);

CREATE INDEX site_health_events_site_at ON site_health_events (account_id, site_id, at DESC, id DESC);

-- A task is a Kubernetes Job a global admin has asked a site to run, with a
-- Temporal workflow driving it. The store is the authority on the state
-- machine (see store.Task): every transition runs under the row lock and is
-- checked there, so nothing holding the workflow's credentials can move a
-- task somewhere it couldn't go. IDs are unique per account, and a task
-- belongs to a site, whose deletion takes its tasks with it. The state CHECK
-- lists every state; finished_at is set on entering a finished one.
-- permissions is a JSON array of {verb, group, resource, name} objects,
-- temporal_access is whether the task's Job needs the site's Temporal
-- connection details (the kind decides; the site decides which images get
-- them), and retention is how long the site keeps the finished Job (NULL for
-- its default). result is the JSON object a site reported with a SUCCEEDED or
-- FAILED state; cancel_requested_at is when an admin asked for a delivered
-- task to stop (the site then reports CANCELLED); last_reported_at is when
-- the site last sent an accepted report for it, repeats included, which is
-- what the silent-site timeout counts from (the CHECK makes it always set on
-- a delivered task, so the timeout never meets a NULL).
CREATE TABLE tasks (
  account_id       text NOT NULL,
  site_id          text NOT NULL,
  id               uuid NOT NULL DEFAULT gen_random_uuid(),
  kind             text NOT NULL,
  params           jsonb NOT NULL,
  manifest         jsonb NOT NULL,
  images           text[] NOT NULL,
  permissions      jsonb NOT NULL,
  temporal_access  boolean NOT NULL DEFAULT false,
  state            text NOT NULL CHECK (state IN ('BLOCKED', 'PENDING', 'ACCEPTED', 'RUNNING', 'SUCCEEDED', 'FAILED', 'CANCELLED', 'EXPIRED')),
  state_reason     text NOT NULL DEFAULT '',
  created_by       text NOT NULL,
  created_by_email text NOT NULL DEFAULT '',
  retention        interval,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  finished_at      timestamptz,
  result           jsonb,
  cancel_requested_at timestamptz,
  last_reported_at timestamptz,
  CONSTRAINT tasks_delivered_have_report_time CHECK (state NOT IN ('ACCEPTED', 'RUNNING') OR last_reported_at IS NOT NULL),
  PRIMARY KEY (account_id, id),
  FOREIGN KEY (account_id, site_id) REFERENCES sites (account_id, id) ON DELETE CASCADE
);
CREATE INDEX tasks_by_site_and_state ON tasks (account_id, site_id, state);
-- Serves ListTasks's account-wide page, newest first.
CREATE INDEX tasks_by_account_created ON tasks (account_id, created_at DESC, id DESC);
