# Running it end to end locally

**Who:** a developer, playing both roles: a platform admin who creates an account and its identity provider, then that
account's admin (not a global admin) who registers a site and connects the operator.

**When:** to try the whole flow on your machine, or to check a change against it. Everything runs in the kind cluster
from `dev up`; nothing here is for real deployments. For those, see [Initial deployment](admin/initial-deployment.md),
[Adding a new customer](admin/adding-a-customer.md), and [Deploying the operator](customer/deploying-the-operator.md).

## Before you start

You need the tools `dev up` installs (Docker, kind, kubectl, Helm, Tilt), a browser, and network access:
`upstream-dex.localtest.me` is public DNS for `127.0.0.1`. If your resolver blocks that (some routers, Pi-hole, NextDNS,
and corporate DNS do), add `127.0.0.1 upstream-dex.localtest.me` to `/etc/hosts`.

The kind cluster plays every part:

| Piece                                    | Where                                                                                                   | Notes                                               |
| ---------------------------------------- | ------------------------------------------------------------------------------------------------------- | --------------------------------------------------- |
| Control plane gRPC API                   | `localhost:18443`                                                                                       |                                                     |
| Control plane login (Dex behind `/auth`) | `https://localhost:18444`                                                                               | `ctl`'s default `--url`                             |
| Data plane                               | `localhost:19443` on your machine, `tmprl-connector-api-dataplane.tmprl-system.svc:9443` in the cluster |                                                     |
| Upstream identity provider               | `https://upstream-dex.localtest.me:25554`                                                               | Stands in for the platform's and the customer's IdP |
| Operator                                 | `deployment/tmprl-connector` in `tmprl-system`                                                          | Deployed by Tilt                                    |

The upstream Dex has three users, all with the password `password`:

| User                         | Groups                  | Plays                         |
| ---------------------------- | ----------------------- | ----------------------------- |
| `platform-admin@example.com` | `tmprl-platform-admins` | the global admin              |
| `owner@devacct.example.com`  | `tmprl-owners`          | the account admin             |
| `member@devacct.example.com` | none                    | a member without admin rights |

Every certificate in the cluster chains to a dev root that your browser doesn't trust: expect certificate warnings for
`localhost:18444` and `upstream-dex.localtest.me:25554` when you sign in, and accept them. `ctl` trusts the root through
`--ca-file`.

## 1. Stand up the cluster

```sh
dev up      # creates the kind cluster, cert-manager, Postgres, and the dev PKI
dev tilt    # builds and deploys everything; leave it running (or `tilt ci` to deploy once and exit)
dev build   # builds ./dist/ctl
```

`dev up` only applies kind's port mappings when it creates the cluster. If it says the cluster is missing a port
mapping, recreate it with `dev down && dev up`, which deletes everything in it.

Wait until Tilt shows every resource green, then check the control plane answers:

```sh
curl --cacert hack/cluster/.certs/root.pem https://localhost:18444/.well-known/tmprl-configuration
# {"issuer":"https://localhost:18444/auth","grpcAddress":"localhost:18443"}
```

Point `ctl` at a scratch config file for this walkthrough, so it doesn't touch your own logins:

```sh
export TMPRL_CTL_CONFIG=/tmp/ctl-local.yaml
```

## 2. Sign in as the global admin

```sh
./dist/ctl login --account platform --ca-file hack/cluster/.certs/root.pem
```

A browser tab opens. Sign in as `platform-admin@example.com`. Then check what the control plane thinks you are:

```sh
./dist/ctl whoami
# ACCOUNT   ROLES                      EMAIL                       SUBJECT
# platform  MEMBER,ADMIN,GLOBAL_ADMIN  platform-admin@example.com  ...
```

`GLOBAL_ADMIN` is what unlocks `ctl admin`: `./dist/ctl --help` lists it only for a context that holds that role.

## 3. Create an account

```sh
./dist/ctl admin accounts create --name "Acme dev"
# ID     NAME      CREATED               DELETED
# xvea8  Acme dev  2026-12-02T16:35:39Z
```

Note the ID; the rest of this playbook calls it `ACCT`:

```sh
ACCT=xvea8
```

## 4. Register the account's identity provider

The account's users sign in through a provider registered for it. Locally that's the same upstream Dex, through its
`tmprl-broker` client. Save the provider's spec as `provider.yaml`:

```yaml
name: Local upstream Dex
oidc:
  issuer: https://upstream-dex.localtest.me:25554
  clientId: tmprl-broker
  # groups carries the claim the role claim below matches.
  scopes: [profile, email, groups]
  # The upstream Dex doesn't advertise a groups claim, so ask for it anyway.
  insecureEnableGroups: true
roleClaims:
  # Members of tmprl-owners are admins of this account.
  - name: groups
    value: tmprl-owners
    role: ROLE_ADMIN
```

The client secret never goes in the file. Pass it on stdin:

```sh
echo -n dev-broker-secret | ./dist/ctl admin providers create --account "$ACCT" -f provider.yaml --client-secret-file -
./dist/ctl admin providers list --account "$ACCT"
# ID                NAME                ISSUER                                   ROLE CLAIMS
# xvea8.l5nq4uschc  Local upstream Dex  https://upstream-dex.localtest.me:25554  groups=tmprl-owners:admin
```

Without `groups` in `scopes`, sign-in still works but no role claim matches, so the account's users are members and
every site command returns `PermissionDenied`.

## 5. Sign in as the account admin

From here on you're the account's admin, which is all a customer ever is:

```sh
./dist/ctl login --account "$ACCT" --ca-file hack/cluster/.certs/root.pem
```

Sign in as `owner@devacct.example.com`.

```sh
./dist/ctl whoami
# ACCOUNT  ROLES         EMAIL                      SUBJECT
# xvea8    MEMBER,ADMIN  owner@devacct.example.com  ...
./dist/ctl contexts
# CURRENT  NAME      ACCOUNT   URL                      ROLES                      STATUS
#          platform  platform  https://localhost:18444  MEMBER,ADMIN,GLOBAL_ADMIN  valid
# *        xvea8     xvea8     https://localhost:18444  MEMBER,ADMIN               valid
```

`ADMIN` without `GLOBAL_ADMIN`: this user manages their own account only, and `ctl --help` no longer lists `admin`. Both
logins stay in the config file; `ctl use platform` switches back.

## 6. Create the site and issue its certificate

```sh
./dist/ctl sites create acme-local --description "Local walkthrough site"
mkdir -p /tmp/acme-local
./dist/ctl sites issue-certificate acme-local --out-dir /tmp/acme-local
# Certificate expires 2026-12-03T16:36:09Z
# Certificate chain: /tmp/acme-local/site.pem
# Private key: /tmp/acme-local/site-key.pem
```

`ctl` generates the private key locally and only sends a certificate request; `site-key.pem` is written `0600`.

## 7. Connect the operator

Tilt already runs the operator in `tmprl-system`, pointed at the in-cluster data plane and trusting the dev root. Don't
install a second one: `Site` is cluster-scoped, so two operators would both reconcile every `Site`. On a real cluster,
step 4 of [Deploying the operator](customer/deploying-the-operator.md) installs it.

The operator reads the site's certificate from a `kubernetes.io/tls` Secret in its own namespace:

```sh
kubectl --context kind-tmprl-connector -n tmprl-system create secret tls acme-local-tls \
  --cert=/tmp/acme-local/site.pem --key=/tmp/acme-local/site-key.pem
```

Then create the `Site`. Its name is the site's ID, and the short interval makes the check quick:

```yaml
apiVersion: tmprl.pseudomuto.com/v1alpha1
kind: Site
metadata:
  name: acme-local
spec:
  description: Local walkthrough site
  credentialsSecretName: acme-local-tls
  heartbeatInterval: 10s
```

```sh
kubectl --context kind-tmprl-connector apply -f site.yaml
```

## 8. Check it's connected

```sh
kubectl --context kind-tmprl-connector wait site/acme-local --for=condition=Ready --timeout=60s
kubectl --context kind-tmprl-connector get site acme-local
# NAME         ACCOUNT   READY   AGE
# acme-local   xvea8     True    1s
```

`ACCOUNT` comes from the certificate, and `READY` means the data plane accepted a heartbeat. The data plane logs each
one:

```sh
kubectl --context kind-tmprl-connector -n tmprl-system logs deploy/tmprl-connector-api-dataplane \
  | grep '"heartbeat"' | tail -1
# {"level":"info",...,"msg":"heartbeat","account":"xvea8","site":"acme-local","operatorVersion":"..."}
```

`kubectl get sites` also lists `gcp-us-east1-001` with `READY False`. That's the sample `Site` Tilt applies, which has
no Secret until you run `dev issue-site gcp-us-east1-001 --secret`; ignore it. For a `Site` of yours that isn't ready,
`kubectl describe site <name>` and the table in [Troubleshooting](customer/deploying-the-operator.md#troubleshooting)
say why.

## 9. Run a task (optional)

Tilt already gave the operator a task namespace, `tmprl-tasks`, with a task ServiceAccount (`hack/cluster/tasks.yaml`),
and the control plane offers the `noop` kind. `acme-local` only needs tasks turned on. Add this to the `Site`'s `spec`
(the image is the one `operator/config/samples/site.yaml` allows) and apply it again:

```yaml
tasks:
  serviceAccountName: tmprl-task
  allowedImages:
    - docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
```

As the global admin, list the kinds and create a `noop` task for the site:

```sh
./dist/ctl --context platform admin tasks kinds
./dist/ctl --context platform admin tasks create --account "$ACCT" --site acme-local --kind noop
```

Watch it with `ctl --context platform admin tasks get <task-id> --account "$ACCT"` (use the `ID` from `create`) until
its state is `SUCCEEDED`. It starts `BLOCKED` or `PENDING` and moves on at the next heartbeat. Then, as the account
admin, see it the way a customer does:

```sh
./dist/ctl tasks list
```

On the cluster, `kubectl --context kind-tmprl-connector -n tmprl-tasks get tasks` shows the same task. See
[Running a task](admin/running-a-task.md) for the states and what to do about a task that doesn't finish.

### Run get-site-details

`get-site-details` reports on the cluster's site Temporal (`site-temporal-frontend.site-temporal.svc:7233`), which plays
the customer's self-hosted cluster: separate frontend, history, matching, and worker services that `dev tilt` deploys
into the `site-temporal` namespace, apart from the control plane's own Temporal dev server in `tmprl-system`. Prometheus
(`prometheus.tmprl-system.svc:9090`) scrapes it with the label `cluster="site"`. Its image is built from this repo, and
task images are pinned by digest, so build it and push it to the cluster's registry (`localhost:5001`, from `dev up`):

```sh
dev task-image
# localhost:5001/tmprl-task-get-site-details@sha256:acd891670353b90807f842adf5d655c5064771d6877d68a6a249b026adfdc49f
```

The kubelet only resolves a digest reference from a registry, so `kind load` won't do. The build time is part of the
image, so every build gets a new digest. When it changes, put the reference in `hack/cluster/api-values.yaml`
(`controlplane.tasks.images.get-site-details`) and in both allowlists of `operator/config/samples/site.yaml`, and let
Tilt redeploy. `ctl --context platform admin tasks kinds` then lists the kind with that image.

Then give `acme-local` the image and Temporal access, in its `spec`, and apply it again:

```yaml
tasks:
  serviceAccountName: tmprl-task
  allowedImages:
    - docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
    - localhost:5001/tmprl-task-get-site-details@sha256:acd891670353b90807f842adf5d655c5064771d6877d68a6a249b026adfdc49f
temporal:
  hostPort: site-temporal-frontend.site-temporal.svc:7233
  tls: false
  allowedImages:
    - localhost:5001/tmprl-task-get-site-details@sha256:acd891670353b90807f842adf5d655c5064771d6877d68a6a249b026adfdc49f
  prometheus:
    url: http://prometheus.tmprl-system.svc:9090
    selector: 'cluster="site"'
```

The site Temporal has no auth or TLS, so there's no `credentialsSecretName`: the task gets the connection settings as
env only. Against a server that needs credentials, put them in an Opaque Secret in `tmprl-system` (keys `tls.crt`,
`tls.key`, `ca.crt`, `token`, `prometheus-token`, `prometheus-ca.crt`), name it in `temporal.credentialsSecretName`, and
set `tls: true`, as in
[Sharing Temporal access with tasks](customer/deploying-the-operator.md#sharing-temporal-access-with-tasks-optional).

Create the task, and follow it as before until it's `SUCCEEDED`, which takes a heartbeat or two:

```sh
./dist/ctl --context platform admin tasks create --account "$ACCT" --site acme-local --kind get-site-details
./dist/ctl --context platform admin tasks get <task-id> --account "$ACCT" -o json | jq .task.result
```

`--params '{"window":"259200s"}'` measures 3 days instead of 7. `nodes` counts one of each role, and `namespaces` lists
`default`. Only Temporal's own system workflows run on the site Temporal, so it has few actions to measure, and its
state, and Prometheus', resets when the pods restart. Until it records its first action, `throughput.source` is
`estimate` (`error` is `metric not found`). After that it's `prometheus`, with a `coverage` of the time since the first
recorded action, or the whole window while that's under 5 minutes, which means it couldn't be measured yet. Start a few
workflows against it first for numbers worth reading.
[Running a task](admin/running-a-task.md#reading-a-get-site-details-report) explains each field.

The operator copies the task's Temporal settings into a `task-<task-id>-temporal` Secret for the Job and deletes it when
the Job finishes, so once the task is `SUCCEEDED` it's gone:

```sh
kubectl --context kind-tmprl-connector -n tmprl-tasks get secret task-<task-id>-temporal
# Error from server (NotFound): secrets "task-<task-id>-temporal" not found
```

To see the estimate a site without Prometheus gets, remove `prometheus` from the `Site` and create another task. Its
`throughput.source` is `estimate`, with no peaks (`null`) and no `coverage`:

```sh
kubectl --context kind-tmprl-connector patch site acme-local --type=json \
  -p '[{"op":"remove","path":"/spec/temporal/prometheus"}]'
```

The sample `Site`, `gcp-us-east1-001`, is set up the same way, once `dev issue-site gcp-us-east1-001 --secret` gives it
a certificate.

## The managed Temporal cluster

Tilt also deploys the sample Site's managed Temporal cluster
([ADR-0016](../adr/0016-managed-temporal-clusters-are-desired-state.md)) into `temporal-a`, a namespace the operator
chart creates under Pod Security `restricted`. `hack/cluster/managed` holds its Postgres, a Job that creates its two
databases, the database Secret `temporal-a-db`, and the `TemporalCluster` `temporal-a` (Temporal 1.32.3, one replica of
each service). It doesn't need the Site's certificate: the operator builds it from the Site's `spec.clusters` alone.
`tilt ci` doesn't wait for it, so check it yourself; it takes a few minutes on a fresh cluster while the images
download:

```sh
kubectl --context kind-tmprl-connector -n temporal-a wait temporalcluster/temporal-a --for=condition=Ready --timeout=10m
kubectl --context kind-tmprl-connector -n temporal-a get temporalcluster,pods
```

`Ready` means the schema Job succeeded and every Deployment is available. `kubectl describe temporalcluster temporal-a`
shows the condition holding it back. The UI talks to the frontend over mTLS with the cluster's own certificates; reach
it with a port-forward:

```sh
kubectl --context kind-tmprl-connector -n temporal-a port-forward svc/temporal-a-ui 8080
curl -fsS localhost:8080/healthz
```

Postgres keeps its data in an emptyDir, so it starts empty whenever its pod restarts. Restarting Tilt doesn't run the
finished `temporal-a-createdb` Job again, but triggering it in the Tilt UI (or `tilt trigger temporal-a-createdb`) does:
Tilt deletes and recreates it. To set the cluster up again, trigger it, wait for it to finish, then have the operator
run the schema Job again and restart the servers, which read the database settings only at startup:

```sh
tilt trigger temporal-a-createdb
kubectl --context kind-tmprl-connector -n temporal-a wait job/temporal-a-createdb --for=condition=Complete
kubectl --context kind-tmprl-connector -n temporal-a delete job temporal-a-schema-1-32-3
kubectl --context kind-tmprl-connector -n temporal-a wait job/temporal-a-schema-1-32-3 --for=condition=Complete
kubectl --context kind-tmprl-connector -n temporal-a rollout restart \
  deploy/temporal-a-frontend deploy/temporal-a-history deploy/temporal-a-matching deploy/temporal-a-worker
```

The operator recreates the schema Job a moment after the delete, so if the second `wait` says it's not found, run it
again. On a new database the services race to write the cluster's metadata, and one may crash and restart once.

## Cleaning up

As the account admin, remove the site, then as the global admin, delete the account:

```sh
kubectl --context kind-tmprl-connector delete site acme-local
kubectl --context kind-tmprl-connector -n tmprl-system delete secret acme-local-tls
./dist/ctl sites delete acme-local --yes
./dist/ctl --context platform admin accounts delete "$ACCT" --yes
rm -rf /tmp/acme-local /tmp/ctl-local.yaml
```

A deleted account stays in `ctl admin accounts list --include-deleted`, and `ctl admin accounts undelete` restores it.
`dev down` deletes the whole cluster.
