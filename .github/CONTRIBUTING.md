# Contributing

Thanks for helping out! This doc covers setting up a dev environment, the day-to-day workflow, and which files you
should never edit by hand.

## Getting set up

This project uses [dev](https://github.com/pseudomuto/dev) to manage tooling and tasks. All dependencies (Go, buf,
golangci-lint, actionlint, etc.) are declared in `dev.yaml`.

```sh
dev up      # install tools and download Go modules
dev --help  # list available project commands
```

Code generators (`controller-gen`, `setup-envtest`) are pinned in `go.mod` as Go tools, so there's nothing extra to
install. Run them with `go tool <name>` if you need to call them directly.

## Common tasks

| Command               | What it does                                                                                                                                                                                                          |
| --------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `dev build`           | Build the operator binary into `dist/` (embeds git info when available)                                                                                                                                               |
| `dev image`           | Build the `tmprl-connector:latest` operator image with version, commit, and build time from git                                                                                                                       |
| `dev run`             | Run the operator against your current kubeconfig context                                                                                                                                                              |
| `dev up` / `dev down` | Install the tools, and create (or delete) the local kind cluster's infrastructure (see [Local cluster](#local-cluster))                                                                                               |
| `dev tilt`            | Deploy our services into the kind cluster from `dev up` and redeploy them as the code changes                                                                                                                         |
| `dev curl`            | Call the cluster's data plane with `buf curl` using the dev client cert (a site)                                                                                                                                      |
| `dev curl-sa`         | Like `dev curl`, but sends a site assertion signed by the client cert's key instead of using mTLS                                                                                                                     |
| `dev curl-admin`      | Call the cluster's control plane as a global admin, for APIs such as `accounts.v1.AccountsService`                                                                                                                    |
| `dev token`           | Print an ID token from the cluster's broker Dex for a dev user, e.g. `dev token --account devacct --user member` (see [Authentication and tenants](#authentication-and-tenants))                                      |
| `dev seed`            | Create the dev account and its connector to the upstream Dex, record both in `hack/cluster/.certs/devacct.env`, and print the account's ID (safe to re-run)                                                           |
| `dev dex-api`         | Call the cluster's Dex gRPC API with `buf curl` and the control plane's client cert, e.g. `dev dex-api https://localhost:15557/api.Dex/ListConnectors`                                                                |
| `dev task-image`      | Build the `get-site-details` task image, push it to the kind cluster's registry (`localhost:5001`), and print its digest-pinned reference (see [the local playbook](../docs/playbooks/local.md#run-get-site-details)) |
| `dev issue-site`      | Create a site in the dev account and issue its cert through the cluster's control plane as an account admin; `--secret` also writes it to the Secret the site's `Site` reads                                          |
| `dev test`            | Run the tests, including envtest-based controller tests. Pass `./paths` to limit which packages run                                                                                                                   |
| `dev generate`        | Regenerate protobuf code, deepcopy code, CRDs, and RBAC, and sync them into the Helm chart                                                                                                                            |
| `dev migrate:diff`    | Generate the next control plane migration from `controlplane/db/schema.sql`, e.g. `dev migrate:diff add_sites`                                                                                                        |
| `dev migrate:check`   | Fail if the migrations were edited by hand or don't cover `schema.sql` (CI runs this)                                                                                                                                 |
| `dev migrate:hash`    | Recompute `controlplane/db/migrations/atlas.sum`, e.g. after rebasing onto another branch's migration                                                                                                                 |
| `dev fmt`             | Format Go code, wrap Markdown with prettier (`.prettierrc.yaml`), and fix the Markdown issues markdownlint can fix                                                                                                    |
| `dev lint`            | Lint Go code                                                                                                                                                                                                          |
| `dev lint:md`         | Check the Markdown files git tracks or would track: prettier's wrapping, then markdownlint (`.markdownlint-cli2.yaml`)                                                                                                |
| `dev lint:actions`    | Lint GitHub Actions workflows                                                                                                                                                                                         |
| `dev lint:chart`      | Lint the Helm charts                                                                                                                                                                                                  |
| `dev test:chart`      | Run the Helm charts' unit tests ([helm-unittest](https://github.com/helm-unittest/helm-unittest) suites in `charts/*/tests/`)                                                                                         |

## Project layout

```text
operator/              The Kubernetes operator, self-contained:
  api/v1alpha1/          API types for the tmprl.pseudomuto.com group (Site, Task)
  cmd/operator/          Operator entrypoint (manager wiring)
  config/                Kustomize manifests (CRDs, RBAC, Deployment)
  internal/dataplane/    The client the operator uses to call the data plane API
  internal/reconciler/   Reconcilers, one subpackage per kind (sites/, tasks/), with their envtest tests, and
                         sitecreds/ (loading a Site's credentials for both)
  internal/tasks/        The checks a task's Job manifest passes before the operator runs it (BuildJob)
controlplane/          The control plane (users), self-contained:
  api/                   Protobuf definitions plus generated Go code (a buf module), one directory per API package
                         (accounts, caller, identity, identityadmin, sites, tasks, taskadmin, taskkinds, each v1)
  cmd/server/            gRPC server entrypoint: the `serve`, `migrate`, and `worker` (Temporal worker) commands
  cmd/ctl/               The `ctl` command line client's entrypoint (`dev build` puts it in `dist/ctl`)
  db/                    Desired database schema (schema.sql), the migrations generated from it, and the
                         store's queries (queries/)
  internal/api/          Server wiring (Config, NewServer, policy) and service implementations
  internal/app/          The fx application that assembles and runs the control plane's dependency graph
  internal/authhttp/     The auth listener's HTTP handler: login discovery and a proxy to the Dex broker's login paths
  internal/ctl/          The `ctl` client: commands, the browser login and token refresh (auth/), the control plane
                         gRPC client (client/), and the contexts file (config/)
  internal/dex/          Accounts' identity providers in the Dex broker, over Dex's gRPC API
  internal/store/        The control plane's records in Postgres: internal/dbq/ is sqlc's generated query code,
                         storetest/ has the test helpers
  internal/tasks/        Task kinds, the registry of those with an image configured, and the rule that decides
                         whether a waiting task is blocked or pending
  internal/worker/       The Temporal worker (`controlplane worker`) that polls the task queue and runs the workflows
  internal/workflows/    Temporal workflows and activities the worker runs, one package per workflow (site/, task/,
                         and sweeper/, which restarts the workflow of every unfinished task)
dataplane/             The data plane (sites), laid out the same way as controlplane/; its api/ has one directory
                       per API package (certificates, status, taskreports, each v1)
internal/server/       gRPC server plumbing shared by the API servers (TLS, interceptors, authorization, health)
internal/identity/     Client trust (root CAs, denylist, verifying the Dex broker's tokens) and tenant identity
internal/temporal/     Temporal client config shared by both planes, and the workflow contracts: sitewf/ (each site's
                       workflow) and taskwf/ (each task's workflow)
internal/taskresult/   The rules for a task's result, shared by the operator (before it reports one) and the
                       control plane's store (before it stores one)
internal/serde/        Strict YAML config decoding
internal/build/        Build metadata (version, commit) set at link time
charts/                Helm charts: tmprl-connector (the operator) and tmprl-connector-api (the API planes)
docs/adr/              Architecture decision records: what we decided, why, and what we turned down
docs/architecture.*    What runs where and what talks to what (ports, auth, Secrets); change it with any change to
                       those (see AGENTS.md)
hack/devassertion/     Mints site assertions for local dev (`dev curl-sa`)
hack/cluster/          kind config plus dev-only manifests: infra/ (applied by `dev up`), and app/ and tasks.yaml
                       (the sample Site's task namespace and ServiceAccount), deployed by Tilt
```

## Generated files

These files are produced by tooling. **Do not edit them by hand**; your changes will be overwritten on the next
`dev generate`. Change the source instead and regenerate.

| Generated file(s)                                                                         | Source of truth                                                                             | Generated by                                  |
| ----------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------- | --------------------------------------------- |
| `{controlplane,dataplane}/api/**/*.pb.go`, `{controlplane,dataplane}/api/**/*_grpc.pb.go` | `.proto` files in `controlplane/api/` and `dataplane/api/`                                  | `buf generate` (configured in `buf.gen.yaml`) |
| `buf.lock`                                                                                | Dependencies pinned in `buf.yaml`                                                           | `buf dep update`                              |
| `controlplane/db/migrations/*` (goose SQL files and `atlas.sum`)                          | `controlplane/db/schema.sql`                                                                | `atlas migrate diff` (`dev migrate:diff`)     |
| `controlplane/internal/store/internal/dbq/*`                                              | `controlplane/db/schema.sql` and `controlplane/db/queries/*.sql`, configured in `sqlc.yaml` | [sqlc](https://sqlc.dev) (`dev generate`)     |
| `operator/api/v1alpha1/zz_generated.deepcopy.go`                                          | Go types in `operator/api/v1alpha1/`                                                        | `controller-gen object`                       |
| `operator/config/crd/bases/*.yaml`                                                        | Go types and `+kubebuilder` markers in `operator/api/`                                      | `controller-gen crd`                          |
| `operator/config/rbac/role.yaml`                                                          | `+kubebuilder:rbac` markers in `operator/internal/reconciler/`                              | `controller-gen rbac`                         |
| `charts/tmprl-connector/crds/*.yaml`                                                      | `operator/config/crd/bases/`                                                                | copied by `dev generate`                      |
| `charts/tmprl-connector/files/role.yaml`                                                  | `operator/config/rbac/role.yaml`                                                            | copied by `dev generate`                      |
| `.dev/mise.toml`                                                                          | `dev.yaml`                                                                                  | `dev up`                                      |

CI runs `dev generate` and fails if it produces a diff, so commit regenerated files along with the change that caused
them.

Everything else under `operator/config/` and `charts/` (kustomizations, service account, bindings, Deployment, Helm
templates, values) is hand-written and fine to edit. When you change a chart's templates or values, cover the change in
its `tests/` suites and run `dev test:chart`. The suites assert on rendered output, so test behavior (a flag appears
when a value is set, a required value fails clearly) rather than restating the template.

## Making changes

### Changing the protos

1. Edit or add `.proto` files under `controlplane/api/` (APIs for users) or `dataplane/api/` (APIs for service
   accounts). Each is a buf module, so imports are relative to it. Request validation uses
   [protovalidate](https://protovalidate.com) annotations on the fields.
2. Run `dev generate` to regenerate the Go code.
3. Test validation rules next to the proto they're defined in, e.g. `dataplane/api/status/v1/heartbeat_test.go` for
   `heartbeat.proto`, by calling `protovalidate.Validate` on the message. Cover inputs that must be accepted as well as
   rejected.
4. Implement any new RPCs on the matching service in the plane's `internal/api` package (`controlplane/internal/api/` or
   `dataplane/internal/api/`). A new service also needs registering in that plane's `NewServer`, and an access rule in
   its `policy` if it needs more than the plane's default. Services embed the generated `Unimplemented...Server`, so new
   RPCs return `Unimplemented` until you do. Service tests only need to cover what the service adds, not re-test the
   validation rules.

### Changing the database schema

The control plane keeps its records in Postgres, and only the control plane talks to it. Its schema is declarative:
`controlplane/db/schema.sql` is the schema as it should be, and [Atlas](https://atlasgo.io) generates the migrations
that get a database there. The server applies them with goose, which is compiled in, so Atlas is a dev and CI tool only
(configured in `atlas.hcl`).

1. Edit `controlplane/db/schema.sql`.
2. Run `dev migrate:diff <name>` (it needs Docker, for a throwaway Postgres to diff against). It writes the next file to
   `controlplane/db/migrations/` and updates `atlas.sum`.
3. Read the generated SQL. We use Atlas's community build, which has no migration linting, so review is what catches
   destructive or locking changes. Migrations should keep working with the previous release, since pods running it keep
   serving while the new schema is applied.
4. Update the store's queries in `controlplane/db/queries/` to match, and run `dev generate`. sqlc checks every query
   against `schema.sql`, so it fails on a query that no longer fits the schema.
5. Commit `schema.sql`, the migration, the queries, and the generated code together. CI runs `dev migrate:check`, which
   fails if the migrations and schema disagree or a migration was edited by hand, and fails on stale generated code like
   any other.

If a rebase brings in another branch's migration, `atlas.sum` conflicts on purpose, which keeps the migration history in
one line. Take theirs, rerun `dev migrate:diff` so your migration comes after theirs (delete your old file), then
`dev migrate:hash`.

The server never migrates on its own; it refuses to start until every migration it embeds is applied. Deployments run
`controlplane migrate up` first: the Helm chart does it in a pre-install and pre-upgrade hook Job, and Tilt runs that
Job before the control plane. Concurrent runs are safe, since migrating holds a Postgres advisory lock.

### Changing a custom resource type

1. Edit the type in `operator/api/v1alpha1/`, adding validation or printcolumn markers as needed.
2. Run `dev generate`.
3. Commit the type change and the regenerated deepcopy, CRD, and chart CRD together.

### Adding or changing controller permissions

1. Add or update `+kubebuilder:rbac` markers on the reconciler in `operator/internal/reconciler/<kind>/`.
2. Run `dev generate`. Both `operator/config/rbac/role.yaml` and the Helm chart's ClusterRole pick up the change.

### Adding a new API kind

1. Add `<kind>_types.go` in `operator/api/v1alpha1/` and register the kind and its list type in `addKnownTypes` in
   `operator/api/v1alpha1/groupversion_info.go`.
2. Add a reconciler in a new `operator/internal/reconciler/<kind>/` package and register it in
   `operator/cmd/operator/main.go`.
3. Add the new CRD file to `operator/config/crd/kustomization.yaml`.
4. Run `dev generate` and add an envtest test for the reconciler.

### Importing a package from another directory

Each image builds from part of the repo, not all of it. A binary's build stage in `Dockerfile` copies `go.mod`,
`go.sum`, `internal/`, and the binary's own directory (the operator's stage also copies `dataplane/api/`). `dev test`,
`dev lint`, and `go build ./...` all build from the full checkout, so none of them notice when a binary starts importing
a directory its stage doesn't copy. The image build is the first thing to fail.

When a binary starts importing from outside its own directory and `internal/`:

1. Add a `COPY` for the directory to the binary's build stage in `Dockerfile`.
2. Add it to the binary's `image()` deps in `Tiltfile`, whose `only` limits what Tilt sends to Docker.
3. For a new top-level directory, add a `!dir/` line to `.dockerignore`. It's an allowlist, so without the line `COPY`
   fails with "not found".
4. Build the image with `dev image --target <stage>` (`operator`, `controlplane`, `dataplane`, or
   `task-get-site-details`). A plain `docker build` fails, since the Dockerfile requires the `VERSION`, `COMMIT`, and
   `BUILD_TIME` build args that `dev image` fills in. `dev image` always tags its result `tmprl-connector:latest`, so
   building another target replaces your local operator image; run `dev image` again afterwards if you need it.

## Testing

The control plane's tests run against a real Postgres in a container
([testcontainers](https://golang.testcontainers.org)), so they need Docker running. Each test gets its own database; see
`controlplane/internal/store/storetest`.

Controller tests use [envtest](https://book.kubebuilder.io/reference/envtest), which runs a real kube-apiserver and etcd
locally. `dev test` downloads the binaries and sets `KUBEBUILDER_ASSETS` for you. Plain `go test` works too: the
controller tests find installed binaries on their own, but never download them, so on a fresh checkout run `dev test`
once first.

`dev test` runs every package by default. Pass package paths to narrow it, and any other `go test` flags as usual:

```sh
dev test ./dataplane/...
dev test -run TestSiteRejectsEmptyAccountID ./operator/internal/reconciler/sites/
```

To try the API servers, run them in the local kind cluster (see [Local cluster](#local-cluster)): `dev up` once, then
`dev tilt`, and call them from another terminal. The control plane is on `https://localhost:18443` and the data plane on
`https://localhost:19443`. `dev curl` wraps `buf curl` (gRPC protocol, dev certs filled in), so other `buf curl` flags
work as usual:

```sh
dev up
dev tilt
dev seed
dev curl --list-services https://localhost:19443
dev curl -d '{}' https://localhost:19443/status.v1.StatusService/Heartbeat
```

### Authentication and tenants

There are two API servers, each multi-tenant and each serving exactly one kind of caller:

- **The control plane serves users.** Every RPC needs a bearer token from [Dex](https://dexidp.io), the broker that
  fronts every account's upstream identity provider; the control plane trusts no other issuer (`dex.issuer` in its
  config, the chart's `controlplane.dex.issuer`). Dex also stores the identity providers: each is a Dex connector (ID
  `<account-id>.<random>`), and each account has one Dex client (`acct-<account-id>`) whose `allowedConnectors` lists
  exactly that account's connectors. The control plane manages both through Dex's gRPC API, over mTLS with a client
  certificate from a CA dedicated to that API, and polls Dex for them every `trustReloadInterval`. A token's account
  comes only from the client in its single `aud`, never from a claim, and its `federated_claims.connector_id` must be
  one of that client's connectors. Clients must request the `federated:id` scope, or Dex leaves that claim out and the
  token is rejected. The connector's role claims (on `groups`, `email`, or `email_verified`, the claims Dex passes
  through) then grant roles, and with `requireRoleClaim` a user who matches none is rejected by the control plane, even
  though Dex issued the token. The server refuses to start until `controlplane bootstrap` has created the platform
  account and its connector, `platform.bootstrap` (the chart runs it as a Job; see `controlplane.bootstrap`). The chart
  owns that connector: every `helm install` and `helm upgrade` resets its role claims and `requireRoleClaim` to the
  chart's values, so manage any other platform provider through the API. For a Google provider, build a group from the
  `hd` claim (`groupsFromClaims`) and require a role claim on it: any Google user can sign in to your client, so without
  one the provider admits everyone. The control plane never asks for a client certificate (a client that has one
  configured never sends it) and rejects site assertions, so it works behind any TLS-terminating proxy.
- **The data plane serves sites**, through the operator running in each site's cluster. They authenticate with a client
  certificate whose chain is **leaf -> issuing CA -> root**; we hold every CA key. The leaf carries the identity: a
  `tmprl://accounts/<account-id>` URI SAN and a `tmprl://sites/<id>` URI SAN. Intermediates carry none, and leaves
  issued directly by the root are rejected. The certificate is presented over mTLS or, where mTLS can't reach the server
  (e.g. behind a TLS-terminating proxy), in a **site assertion**: a bearer JWT with `typ` `tmprl-site+jwt`, signed by
  the leaf's key, with the leaf and issuing CA in `x5c`. Assertions are enabled by `--site-assertion-audience` and
  checked on every RPC. Users' tokens are always rejected, as is a request with both a client certificate and a bearer
  token.

A bearer token's `typ` header alone decides whether it's an assertion or a user's token. Handlers get the caller from
`identity.TenantFromContext`. Health and reflection need authentication too, so `--list-services` needs a service
account on the data plane and a token on the control plane (`dev curl-admin` sends one).

Load balancers and kubelet probes use each server's separate plain HTTP health port (`:8081` on the control plane, set
by `health.addr` in its config file, and `:9081` on the data plane, set by `--health-bind-address`), which serves only
`/healthz` and `/readyz` and carries no data.

There are two kinds of admin, and certificates grant neither:

- **Account admins** own one account. An account's identity provider can name a claim (e.g. `groups` contains
  `tmprl-owners`) that makes a user an account admin.
- **Global admins** manage the platform itself, e.g. `accounts.v1.AccountsService`. They come only from an admin role on
  the platform account's providers (the one `controlplane bootstrap` registers, plus any a global admin adds), so no
  customer's identity provider can grant it. The platform account can't be deleted. Global admins belong to the platform
  account, so they can call tenant-scoped APIs only as that account.

The cluster has a throwaway PKI and identity setup. `dev up` exports its root and a `devacct/dev-client` client cert to
`hack/cluster/.certs/` (gitignored), and `dev curl` uses that client cert against the data plane. For users, `dev tilt`
runs a broker Dex (the `dex` release, from `hack/cluster/dex-values.yaml`) and an upstream Dex
(`hack/cluster/app/upstream-dex.yaml`) that plays the customers' identity provider, with static users whose password is
`password`:

| `dev token --user` | Upstream user                | Groups                  | Use with                              |
| ------------------ | ---------------------------- | ----------------------- | ------------------------------------- |
| `platform-admin`   | `platform-admin@example.com` | `tmprl-platform-admins` | `--account platform`: a global admin  |
| `owner`            | `owner@devacct.example.com`  | `tmprl-owners`          | `--account devacct`: an account admin |
| `member`           | `member@devacct.example.com` | none                    | `--account devacct`: a member         |

The bootstrap Job registers the platform's connector to the upstream Dex. Account IDs are assigned by the server, so
`devacct` isn't an account ID: `dev seed` creates the "Dev account" and its connector to the upstream Dex, where
`groups` containing `tmprl-owners` grants account admin, and records both IDs in `hack/cluster/.certs/devacct.env` for
`dev token`. `--user` defaults to `platform-admin` for the platform and `owner` for the dev account.

`dev token` signs the user in at the upstream Dex with the password grant, then trades that token at the broker for one
issued to the account's client (token exchange), requesting `openid federated:id groups email`. `dev curl-admin` calls
the control plane with a platform token, and `dev token` prints tokens to use with plain `buf curl`. Pass
`--reflect-header '*'` so buf's reflection requests carry the token too. `dev dex-api` calls Dex's gRPC API with the
control plane's client cert, e.g. to see the connectors the API created.

```sh
dev curl-admin -d '{"name": "Acme"}' https://localhost:18443/accounts.v1.AccountsService/Create
buf curl --protocol grpc --cacert hack/cluster/.certs/root.pem --reflect-header '*' \
  -H "Authorization: Bearer $(dev token --account devacct --user owner)" \
  -d '{}' https://localhost:18443/identity.v1.IdentityService/ListProviders
dev dex-api https://localhost:15557/api.Dex/ListConnectors
```

Site certificates are signed by the issuing CA (the control plane's `issuingCA.caCert` / `issuingCA.caKey` config keys,
the data plane's `--site-issuing-ca-cert-file` / `--site-issuing-ca-key-file`), which both servers hold. They're
short-lived (24 hours by default; `issuingCA.certLifetime` / `--site-cert-lifetime`): an account admin creates the site
with the control plane's `sites.v1.SitesService/CreateSite` and issues its first certificate with
`sites.v1.SitesService/IssueCertificate`, and the site renews its own with the data plane's
`certificates.v1.CertificatesService/Renew` before it expires. Both send a CSR, so the private key never leaves the
client. In the cluster:

```sh
dev issue-site ci   # creates site ci; writes hack/cluster/.certs/ci.pem and hack/cluster/.certs/ci-key.pem
buf curl --protocol grpc --cacert hack/cluster/.certs/root.pem \
  --cert hack/cluster/.certs/ci.pem --key hack/cluster/.certs/ci-key.pem \
  -d '{}' https://localhost:19443/status.v1.StatusService/Heartbeat
```

To call the data plane without mTLS, as a client behind a TLS-terminating proxy would, `dev curl-sa` sends a site
assertion signed by the dev client cert's key. `hack/devassertion` mints one from any cert and key; the cluster's data
plane sets `--site-assertion-audience` to `https://localhost:19443`, the URL you call it at.

```sh
dev curl-sa -d '{}' https://localhost:19443/status.v1.StatusService/Heartbeat
go run ./hack/devassertion --cert hack/cluster/.certs/ci.pem --key hack/cluster/.certs/ci-key.pem \
  --aud https://localhost:19443
```

To revoke without rotating the root, add a line to the denylist, which both servers load (the control plane's
`denylistFile` config key, the data plane's `--denylist-file`): `account <account-id>` cuts off a whole account,
`site <account-id>/<id>` one site, and a SHA-256 fingerprint one certificate (a leaf or an issuing CA). Neither server
signs certificates for a denied identity. The data plane re-reads the root bundle and denylist every 10 seconds,
independently, so a bad edit to one can't block changes to the other. New connections from a denied client are refused
right away, and assertions are re-checked on every RPC; existing mTLS connections are closed within about 15 minutes,
since the data plane makes every client reconnect (and re-check its certificate) at least that often. Each rejected
certificate (revoked, expired, or from an unknown CA) is logged as `rejected client certificate` with the peer address,
reason, and certificate details. In the cluster, edit the `tmprl-connector-api-denylist` ConfigMap (or set
`denylist.entries` in `hack/cluster/api-values.yaml` to keep the change):

```sh
kubectl --context kind-tmprl-connector -n tmprl-system patch configmap tmprl-connector-api-denylist --type merge \
  -p '{"data":{"denied.txt":"site devacct/dev-client\n"}}'
```

### Local cluster

The whole stack runs in a local [kind](https://kind.sigs.k8s.io/) cluster named `tmprl-connector`, split by how often
each part changes:

- **`dev up` creates the cluster and its static infrastructure**: a local image registry (`kind-registry` on
  `localhost:5001`, which Tilt pushes to instead of loading whole images into the node), cert-manager, the throwaway
  PKI, a Temporal dev server, Postgres (for the control plane and, in its own database, the broker Dex), and the
  platform connector's client secret (`hack/cluster/infra/`, via `scripts/dev-cluster.sh`). It's a custom dependency in
  `dev.yaml`, so `dev up` only does the work when something's missing, and `dev down` deletes the cluster and the
  registry. CI skips it, since it never needs a cluster. Docker has to be running. After changing `hack/cluster/infra/`,
  run `scripts/dev-cluster.sh up` to apply it to an existing cluster.
- **`dev tilt` deploys our services and keeps them up to date**: the control plane, its Temporal worker, and the data
  plane (from the `tmprl-connector-api` chart with `hack/cluster/api-values.yaml`), the broker Dex (from Dex's own
  chart, `dex/dex`, with `hack/cluster/dex-values.yaml`) and its NetworkPolicy, the upstream Dex (`hack/cluster/app/`),
  the site Temporal that plays a customer's self-hosted cluster (Temporal's own chart, with
  `hack/cluster/site-temporal-values.yaml`, and its Postgres from `hack/cluster/site/`, in the `site-temporal`
  namespace), and the operator (from the `tmprl-connector` chart, with the sample Site applied; it shows
  `Ready=False CredentialsInvalid` until `dev issue-site gcp-us-east1-001 --secret` gives it a certificate). The
  operator runs tasks in `tmprl-tasks` (Pod Security `restricted`) as the `tmprl-task` ServiceAccount, both from
  `hack/cluster/tasks.yaml`, and the sample Site allows the `noop` kind's image, so a `noop` task created with
  `dev curl-admin` (`taskadmin.v1.TaskAdminService/CreateTask`) runs there. It runs `tilt up` with the `Tiltfile`, which
  rebuilds and redeploys whatever you change, and shows each service's status and logs at <http://localhost:10350>.
  Stopping it leaves everything deployed. `tilt ci` deploys once and exits when everything's ready.

```sh
dev up
dev tilt
dev seed
dev curl --list-services https://localhost:19443
dev curl -d '{}' https://localhost:19443/status.v1.StatusService/Heartbeat
dev curl-sa -d '{}' https://localhost:19443/status.v1.StatusService/Heartbeat
dev curl-admin --list-services https://localhost:18443
dev issue-site gcp-us-east1-001 --secret   # the sample Site's certificate; it goes Ready within its interval
kubectl --context kind-tmprl-connector get sites
# a noop task for the sample Site; <account> is the ID `dev seed` prints
dev curl-admin -d '{"account_id":"<account>","site_id":"gcp-us-east1-001","kind":"noop"}' \
  https://localhost:18443/taskadmin.v1.TaskAdminService/CreateTask
kubectl --context kind-tmprl-connector -n tmprl-tasks get tasks,jobs
dev down
```

- **Ports:** the control plane is on `localhost:18443` (gRPC) and `localhost:18444` (the auth listener: `ctl login` and
  the broker Dex's login), the data plane on `localhost:19443`, the upstream Dex on `localhost:25554`
  (`upstream-dex.localtest.me:25554`), Temporal on `localhost:7233`, and the Temporal UI on `http://localhost:8233`.
  kind only applies port mappings when it creates the cluster, so after they change, recreate it with
  `dev down && dev up`; `dev up` tells you when.
- **`upstream-dex.localtest.me`:** public DNS resolves it to `127.0.0.1`, but DNS-rebinding protection (some routers,
  Pi-hole, NextDNS, and corporate resolvers) drops public names that resolve to loopback. If your browser (or
  `ctl login`) can't resolve it, add `127.0.0.1 upstream-dex.localtest.me` to `/etc/hosts`. The cluster doesn't need
  this; CoreDNS rewrites the name there.
- **Building `ctl`:** `go build ./controlplane/cmd/ctl` skips the version ldflags, so `ctl` reports no version or
  commit. Use `dev build`, which sets them.
- **PKI:** cert-manager issues the chain shape the data plane requires (root, issuing CA, `devacct/dev-client` leaf).
  That leaf's account ID, `devacct`, is fixed in `hack/cluster/infra/` and isn't the seeded dev account; use
  `dev issue-site` for a certificate in the dev account. A separate CA, `dex-api-ca`, signs only Dex's gRPC serving cert
  and the control plane's client cert for it. `dev up` exports the root, the client cert, and the Dex API client cert to
  `hack/cluster/.certs/` for the `dev curl` helpers and `dev dex-api`.
- **Dex:** the broker trusts the dev root through `SSL_CERT_FILE`, only in kind, to reach the upstream Dex. Its API is
  only reachable from the control plane's pods, so `dev token` and `dev dex-api` go through `kubectl port-forward`,
  which bypasses the NetworkPolicy but not mTLS.
- **Trust config** lives in the `tmprl-connector-api-denylist` ConfigMap (both planes) in `tmprl-system`, rendered from
  `hack/cluster/api-values.yaml`; identity providers are connectors in the broker Dex (the platform one comes from the
  bootstrap Job, the rest from `dev seed` or the API). The servers pick up edits within about a minute; Tilt reapplies
  the chart when it starts or its values change, which resets local edits.
- **Postgres** keeps its data in an emptyDir, so a restart wipes the control plane's records and Dex's connectors.
  `scripts/dev-cluster.sh up` prints how to recover: restart Postgres, then Dex, then Tilt, so the migrations and
  bootstrap run again, then `dev seed` (it notices the dev account is gone and seeds a new one).
- Every command pins the `kind-tmprl-connector` context, and the `Tiltfile` refuses any other, so your current
  kubeconfig context is never touched.

### Upgrading to the Dex broker

Identity providers used to come from an issuers file (the chart's `controlplane.oidc.issuers` or
`controlplane.oidc.existingConfigMap`, and the server's `oidc.issuersFile`), and later from the control plane's
database. Now Dex is the only issuer the control plane trusts, and the identity providers live in Dex as connectors. The
chart and server refuse the old settings rather than ignore them, and none of the old providers carry over:

| Removed                                                                                         | Replaced by                                                   |
| ----------------------------------------------------------------------------------------------- | ------------------------------------------------------------- |
| `controlplane.oidc.issuers`, `controlplane.oidc.existingConfigMap` (server: `oidc.issuersFile`) | Connectors in Dex, created through the API                    |
| `controlplane.oidc.sharedIssuers` (server: `oidc.sharedIssuers`)                                | Nothing: issuers are no longer exclusive to an account        |
| `controlplane.bootstrap.platform.audience`                                                      | `controlplane.bootstrap.platform.clientId` and `clientSecret` |
| The `identity_providers` table                                                                  | Dex's storage; a migration drops the table                    |

Dropping the table means this isn't a rolling upgrade: the old release's pods read the table the migration drops. To
upgrade:

1. Write down each account's providers (`identityadmin.v1.IdentityAdminService/ListProviders` on the old release), since
   the migration drops them.
2. Deploy Dex and its NetworkPolicy, and create the new Secrets: see `docs/playbooks/admin/initial-deployment.md`.
3. Update your values: remove the keys above; set `controlplane.dex` (with `ignoredConnectors: [local]` for Dex's
   placeholder connector); and set `controlplane.bootstrap.platform`'s `issuer`, `clientId`, `clientSecret`, and
   `adminClaims` for an OAuth client at the platform's upstream whose redirect URI is `<dex issuer>/callback`.
4. Scale the control plane to zero, e.g. for release `tmprl` in `tmprl-system`:

   ```sh
   kubectl -n tmprl-system scale deployment/tmprl-tmprl-connector-api-controlplane --replicas=0
   ```

5. `helm upgrade` with the new values. Its Jobs apply the migrations and bootstrap the platform connector in Dex.
6. Scale the control plane back up to `controlplane.replicaCount` (1 by default) and wait until it's ready:

   ```sh
   kubectl -n tmprl-system scale deployment/tmprl-tmprl-connector-api-controlplane --replicas=1
   kubectl -n tmprl-system rollout status deployment/tmprl-tmprl-connector-api-controlplane
   ```

7. As a global admin, recreate each account's providers through `identityadmin.v1.IdentityAdminService/CreateProvider`.
   Each needs an OAuth client at the customer's identity provider with `<dex issuer>/callback` as its redirect URI, and
   that client's secret; see `docs/playbooks/admin/adding-a-customer.md`.
