# Atlas authors the control plane's migrations from the desired schema in
# controlplane/db/schema.sql; goose (embedded in the server) applies them.
# Atlas never connects to a real database, so there's no `url` here: use
# `controlplane migrate status` to see what a database has applied.
#
# The dev database is a throwaway Postgres container Atlas starts to replay
# the existing migrations and diff them against the desired schema.
#
# Uses the community build (Apache 2), which has no `migrate lint`: review
# generated migrations for destructive changes by hand.

locals {
  src = "file://controlplane/db/schema.sql"
  dir = "file://controlplane/db/migrations"
  dev = "docker://postgres/17/dev?search_path=public"
}

env "local" {
  src = local.src
  dev = local.dev
  migration {
    dir    = local.dir
    format = goose
  }
}
