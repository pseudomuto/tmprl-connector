# Deploys our services into the local kind cluster and keeps them up to date as
# the code changes: the control plane (with its database migrations and
# Temporal worker), the data plane, the broker Dex (from Dex's own chart) and
# the upstream Dex that plays a customer's IdP, the operator, and the site
# Temporal that plays a customer's self-hosted cluster. `dev up`
# creates the cluster and its static infrastructure (cert-manager, the PKI,
# Temporal, Postgres) first; see scripts/dev-cluster.sh.
#
#   dev tilt      tilt up: deploy, then rebuild and redeploy on every change
#   tilt ci       deploy once and exit when everything is ready (or fails)
#
# Dev only: never point this at a real cluster.

allow_k8s_contexts("kind-tmprl-connector")

# The Dockerfile refuses to build without real build info.
build_args = {
    "VERSION": str(local("git describe --tags --always --dirty", quiet=True)).strip(),
    "COMMIT": str(local("git rev-parse HEAD", quiet=True)).strip(),
    "BUILD_TIME": str(local("date -u +%Y-%m-%dT%H:%M:%SZ", quiet=True)).strip(),
}

# Rebuild only when something an image is built from changes: the shared
# packages (which every image's base stage copies) plus each binary's own
# dirs. A plane's dir holds its protos, cmd/server, and internal/api.
go_deps = ["go.mod", "go.sum", "internal", "Dockerfile"]

def image(ref, target, extra_deps):
    docker_build(
        ref,
        ".",
        target = target,
        build_args = build_args,
        only = go_deps + extra_deps,
    )

image("tmprl-controlplane", "controlplane", ["controlplane"])
image("tmprl-dataplane", "dataplane", ["dataplane"])
image("tmprl-connector", "operator", ["operator", "dataplane/api"])

# The broker Dex, from Dex's own chart (https://github.com/dexidp/helm-charts),
# pulled once into hack/cluster/.charts (gitignored). After changing the
# version, delete hack/cluster/.charts so it's pulled again.
DEX_CHART_VERSION = "0.26.0"
local(
    "[ -d hack/cluster/.charts/dex ] || helm pull dex --repo https://charts.dexidp.io" +
    " --version %s --untar --untardir hack/cluster/.charts" % DEX_CHART_VERSION,
    quiet = True,
)
k8s_yaml(helm(
    "hack/cluster/.charts/dex",
    name = "dex",
    namespace = "tmprl-system",
    values = ["hack/cluster/dex-values.yaml"],
))

# The site Temporal: Temporal's own chart
# (https://github.com/temporalio/helm-charts) as separate frontend, history,
# matching, and worker services on their own Postgres, playing a customer's
# self-hosted cluster for the sample Site (see
# hack/cluster/site-temporal-values.yaml). Pulled once, like Dex's chart; after
# changing the version, delete hack/cluster/.charts so it's pulled again.
SITE_TEMPORAL_CHART_VERSION = "1.9.0"

# The chart names its schema and namespace Jobs for its version and the
# release revision, which helm() always renders as 1. Deriving the names
# here keeps them in step on a version bump, and if the pulled chart is stale
# (still an older version), Tilt fails on the unknown resource instead of
# quietly running the old chart.
_site_job_suffix = "%s-1" % SITE_TEMPORAL_CHART_VERSION.replace(".", "-")
SITE_TEMPORAL_SCHEMA_JOB = "site-temporal-schema-" + _site_job_suffix
SITE_TEMPORAL_NAMESPACE_JOB = "site-temporal-namespace-" + _site_job_suffix
local(
    "[ -d hack/cluster/.charts/temporal ] || helm pull temporal --repo https://go.temporal.io/helm-charts" +
    " --version %s --untar --untardir hack/cluster/.charts" % SITE_TEMPORAL_CHART_VERSION,
    quiet = True,
)
k8s_yaml(kustomize("hack/cluster/site"))

# The chart's only Pod is its `helm test` hook, which helm() would deploy as an
# ordinary Pod, so leave it out.
_site_test_pod, site_temporal = filter_yaml(
    helm(
        "hack/cluster/.charts/temporal",
        name = "site-temporal",
        namespace = "site-temporal",
        values = ["hack/cluster/site-temporal-values.yaml"],
    ),
    kind = "Pod",
)
k8s_yaml(site_temporal)

k8s_yaml(kustomize("hack/cluster/app"))
k8s_yaml(helm(
    "charts/tmprl-connector-api",
    name = "tmprl-connector-api",
    namespace = "tmprl-system",
    values = ["hack/cluster/api-values.yaml"],
))
k8s_yaml(helm(
    "charts/tmprl-connector",
    name = "tmprl-connector",
    namespace = "tmprl-system",
    set = [
        "image.pullPolicy=IfNotPresent",
        # The in-cluster data plane, whose dev serving certificate chains to
        # the dev root (hack/cluster/infra/pki.yaml).
        "dataplane.address=tmprl-connector-api-dataplane.tmprl-system.svc:9443",
        "dataplane.ca.secretName=dev-root-ca",
        "dataplane.ca.key=tls.crt",
        # The chart creates these namespaces. The sample Site's tasks run in
        # tmprl-tasks (its ServiceAccount is in hack/cluster/tasks.yaml), the
        # site health monitor runs in tmprl-monitor, and temporal-a is the
        # sample Site's managed cluster namespace (ADR-0016).
        "tasks.namespace=tmprl-tasks",
        "monitor.enabled=true",
        "monitor.namespace=tmprl-monitor",
        "temporal.managedNamespaces={temporal-a}",
    ],
))
k8s_yaml("hack/cluster/tasks.yaml")
k8s_yaml("operator/config/samples/site.yaml")

# The sample Site's managed Temporal cluster in temporal-a: its Postgres, a
# Job creating its databases, and the TemporalCluster the operator builds
# from (see hack/cluster/managed). The TemporalCluster waits for the
# databases, since the operator's schema Job needs them and gives up after a
# few tries. tilt ci doesn't wait for the cluster itself to be Ready; see
# docs/playbooks/local.md for checking it.
k8s_yaml(kustomize("hack/cluster/managed"))

k8s_resource("dex", labels = ["identity"])
k8s_resource("upstream-dex", labels = ["identity"])
# helm() renders the chart like `helm template`, so the migration Job's Helm
# hook annotations do nothing here: Tilt runs it as an ordinary Job (again on
# every control plane image rebuild), and the server, which refuses to start
# on an unmigrated database, waits for it. The bootstrap Job (the platform
# account and its Dex connector) has the same problem, and has to run after
# the migrations and once Dex is up, so it depends on both here instead of on
# a hook weight. The server needs Dex and the platform account to start.
k8s_resource("tmprl-connector-api-controlplane-migrate", labels = ["api"])
k8s_resource(
    "tmprl-connector-api-controlplane-bootstrap",
    labels = ["api"],
    resource_deps = ["dex", "tmprl-connector-api-controlplane-migrate"],
)
k8s_resource(
    "tmprl-connector-api-controlplane",
    labels = ["api"],
    resource_deps = ["dex", "tmprl-connector-api-controlplane-bootstrap"],
)
# The worker, like the server, refuses to start on an unmigrated database.
k8s_resource(
    "tmprl-connector-api-controlplane-worker",
    labels = ["api"],
    resource_deps = ["tmprl-connector-api-controlplane-migrate"],
)
k8s_resource("tmprl-connector-api-dataplane", labels = ["api"])
k8s_resource("tmprl-connector", labels = ["operator"])

# The site Temporal's schema Job (create-database and the schema, both
# idempotent) is a hook in the chart, so like the migration Job above it's
# ordered here. It waits for Postgres. On a new database each service writes
# the cluster's metadata at startup, and services starting together race
# (the loser crashes once), so history starts alone and the others wait for
# it. The namespace Job waits for every service that serves its request.
k8s_resource("site-postgres", labels = ["site"])

# A Ready pod isn't yet a reachable Service: kube-proxy routes the Service to
# it a moment later, and a Job that connects in between is refused and fails
# once. Kubernetes retries it, but `tilt ci` stops at the first pod error. So
# each Job waits until its dependency answers through its Service, checked
# from inside the cluster (in the dependency's own pod, in namespace), the path
# the Job takes. check is a shell command without single quotes, retried every
# half second; the whole wait gives up after 60s.
def wait_for_service(name, namespace, deployment, check, deps):
    local_resource(
        name,
        cmd = "kubectl --context kind-tmprl-connector -n %s exec deploy/%s --" % (namespace, deployment) +
              " timeout 60 sh -c 'until %s; do sleep 0.5; done'" % check,
        labels = ["site"],
        resource_deps = deps,
    )

wait_for_service(
    "site-postgres-service",
    "site-temporal",
    "site-postgres",
    "pg_isready -q -h site-postgres",
    ["site-postgres"],
)
k8s_resource(
    SITE_TEMPORAL_SCHEMA_JOB,
    labels = ["site"],
    resource_deps = ["site-postgres-service"],
)
k8s_resource(
    "site-temporal-history",
    labels = ["site"],
    resource_deps = [SITE_TEMPORAL_SCHEMA_JOB],
)
for svc in ["frontend", "matching", "worker"]:
    k8s_resource(
        "site-temporal-" + svc,
        labels = ["site"],
        resource_deps = ["site-temporal-history"],
    )

# The frontend's readiness probe already checks it serves gRPC, so a TCP
# connect through the Service is the only thing left to wait for.
wait_for_service(
    "site-temporal-frontend-service",
    "site-temporal",
    "site-temporal-frontend",
    "nc -z -w 2 site-temporal-frontend 7233",
    ["site-temporal-frontend"],
)
k8s_resource(
    SITE_TEMPORAL_NAMESPACE_JOB,
    labels = ["site"],
    resource_deps = ["site-temporal-frontend-service", "site-temporal-matching", "site-temporal-worker"],
)

k8s_resource(
    "temporal-a-postgres",
    objects = ["temporal-a-db:secret"],
    labels = ["managed"],
)
k8s_resource(
    "temporal-a-createdb",
    labels = ["managed"],
    resource_deps = ["temporal-a-postgres"],
)
k8s_resource(
    new_name = "temporal-a",
    objects = ["temporal-a:temporalcluster"],
    labels = ["managed"],
    resource_deps = ["temporal-a-createdb", "tmprl-connector"],
)
