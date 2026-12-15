package main

import (
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/pseudomuto/tmprl-connector/internal/build"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/monitorcreds"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/sites"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/tasks"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/temporalclusters"
)

const leaderElectionID = "tmprl-connector.tmprl.pseudomuto.com"

func main() {
	var (
		metricsAddr     string
		probeAddr       string
		leaderElect     bool
		printVersion    bool
		dataplaneAddr   string
		dataplaneCAFile string
		namespace       string
		taskNamespace   string
		monitorNS       string
		managedNSFlag   string
	)

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Address the metrics endpoint binds to. Use 0 to disable.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address the health probe endpoint binds to.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Enable leader election to ensure only one active manager.")
	flag.BoolVar(&printVersion, "version", false, "Print build information and exit.")
	flag.StringVar(&dataplaneAddr, "dataplane-address", "",
		"host:port of the data plane's gRPC API, where Sites send heartbeats and renew their certificates. Required.")
	flag.StringVar(&dataplaneCAFile, "dataplane-ca-file", "",
		"Optional CA bundle (PEM) the data plane's serving certificate chains to. Empty uses the system roots.")
	flag.StringVar(&namespace, "namespace", os.Getenv("POD_NAMESPACE"),
		"Namespace holding the Sites' credentials Secrets: the operator's own. Defaults to $POD_NAMESPACE. Required.")
	flag.StringVar(&taskNamespace, "task-namespace", "",
		"Namespace where tasks run: their Tasks, Jobs, and result Secrets. Must not be the operator's own. "+
			"Empty disables tasks.")
	flag.StringVar(&monitorNS, "monitor-namespace", "",
		"Namespace the site health monitor runs in, where the operator copies opted-in Sites' Temporal credentials. "+
			"Must not be the operator's own or the task namespace. Empty disables the copies.")

	flag.StringVar(&managedNSFlag, "managed-namespaces", "",
		"Comma-separated namespaces managed Temporal clusters may live in. None may be the operator's own, the task, "+
			"or the monitor namespace. Empty disables managed clusters.")

	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	if printVersion {
		fmt.Printf("tmprl-connector %s (commit %s, built %s)\n", build.Version, build.Commit, build.BuildTime)
		return
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts)))
	setupLog := ctrl.Log.WithName("setup")

	switch {
	case dataplaneAddr == "":
		setupLog.Error(nil, "--dataplane-address is required: Sites send heartbeats and renew certificates there")
		os.Exit(1)
	case namespace == "":
		setupLog.Error(nil, "--namespace is required: set it or $POD_NAMESPACE to the operator's namespace")
		os.Exit(1)
	case taskNamespace == namespace:
		setupLog.Error(nil, "--task-namespace must differ from --namespace: the site credentials live in the latter",
			"namespace", namespace)
		os.Exit(1)
	case monitorNS != "" && monitorNS == namespace:
		setupLog.Error(nil, "--monitor-namespace must differ from --namespace: the site credentials live in the latter",
			"namespace", namespace)
		os.Exit(1)
	case monitorNS != "" && monitorNS == taskNamespace:
		setupLog.Error(nil, "--monitor-namespace must differ from --task-namespace: task ServiceAccounts write Secrets "+
			"there", "namespace", taskNamespace)
		os.Exit(1)
	}

	// Split only when set, so "a,,b" reaches the check as an empty entry
	// rather than being dropped.
	var managedNS []string
	if managedNSFlag != "" {
		managedNS = strings.Split(managedNSFlag, ",")
	}
	if err := clusters.ValidateNamespaces(managedNS, namespace, taskNamespace, monitorNS); err != nil {
		setupLog.Error(err, "invalid --managed-namespaces")
		os.Exit(1)
	}

	rootCAs, err := loadCAs(dataplaneCAFile)
	if err != nil {
		setupLog.Error(err, "unable to load the data plane's CA", "file", dataplaneCAFile)
		os.Exit(1)
	}

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))

	// Credentials Secrets only live in the operator's namespace, and it's
	// only cached and watched there. With a monitor namespace, the
	// monitor's credentials copies (only those, by label) are cached and
	// watched there too (its access is a Role in that namespace). With a task
	// namespace, it also reads Tasks and their Jobs there, and nowhere else:
	// its access to them is a Role in that namespace. Task Secrets are never
	// cached: the Task reconciler reads them through the API reader and only
	// creates them. With managed namespaces, it caches TemporalClusters,
	// Deployments, Services, ConfigMaps, and Jobs there (no label selector:
	// the reconciler must see objects it didn't create to refuse them), each
	// with its access a Role in that namespace. Secrets there are never
	// cached either, so the TemporalCluster reconciler reads them through the
	// API reader. Nothing but the reconcilers for those kinds reads them.
	secretNamespaces := map[string]cache.Config{namespace: {}}
	if monitorNS != "" {
		secretNamespaces[monitorNS] = cache.Config{LabelSelector: monitorcreds.CacheSelector()}
	}
	cacheByObject := map[client.Object]cache.ByObject{
		&corev1.Secret{}: {Namespaces: secretNamespaces},
	}
	if taskNamespace != "" {
		inTaskNamespace := cache.ByObject{Namespaces: map[string]cache.Config{taskNamespace: {}}}
		cacheByObject[&v1alpha1.Task{}] = inTaskNamespace
	}
	jobNamespaces := map[string]cache.Config{}
	if taskNamespace != "" {
		jobNamespaces[taskNamespace] = cache.Config{}
	}
	if len(managedNS) > 0 {
		inManaged := cache.ByObject{Namespaces: map[string]cache.Config{}}
		for _, ns := range managedNS {
			inManaged.Namespaces[ns] = cache.Config{}
			jobNamespaces[ns] = cache.Config{}
		}
		cacheByObject[&v1alpha1.TemporalCluster{}] = inManaged
		cacheByObject[&appsv1.Deployment{}] = inManaged
		cacheByObject[&corev1.Service{}] = inManaged
		cacheByObject[&corev1.ConfigMap{}] = inManaged
	}
	if len(jobNamespaces) > 0 {
		cacheByObject[&batchv1.Job{}] = cache.ByObject{Namespaces: jobNamespaces}
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       leaderElectionID,
		Cache:                  cache.Options{ByObject: cacheByObject},
	})
	if err != nil {
		setupLog.Error(err, "unable to create manager")
		os.Exit(1)
	}

	dp := dataplane.NewClient(dataplaneAddr, rootCAs)
	if err := (&sites.Reconciler{
		Client:            mgr.GetClient(),
		Scheme:            mgr.GetScheme(),
		DataPlane:         dp,
		Namespace:         namespace,
		TaskNamespace:     taskNamespace,
		ManagedNamespaces: managedNS,
		OperatorVersion:   build.Version,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "site")
		os.Exit(1)
	}

	if taskNamespace != "" {
		if err := (&tasks.Reconciler{
			Client:        mgr.GetClient(),
			APIReader:     mgr.GetAPIReader(),
			Scheme:        mgr.GetScheme(),
			DataPlane:     dp,
			Access:        &tasks.SubjectAccessReviewer{Client: mgr.GetClient()},
			Namespace:     namespace,
			TaskNamespace: taskNamespace,
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "task")
			os.Exit(1)
		}
	}

	if monitorNS != "" {
		if err := (&monitorcreds.Reconciler{
			Client:           mgr.GetClient(),
			APIReader:        mgr.GetAPIReader(),
			Scheme:           mgr.GetScheme(),
			Namespace:        namespace,
			MonitorNamespace: monitorNS,
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "site-monitoring")
			os.Exit(1)
		}
	}

	if len(managedNS) > 0 {
		if err := (&temporalclusters.Reconciler{
			Client:     mgr.GetClient(),
			APIReader:  mgr.GetAPIReader(),
			Namespaces: managedNS,
			Now:        time.Now,
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "temporalcluster")
			os.Exit(1)
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager",
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)
	err = mgr.Start(ctrl.SetupSignalHandler())
	if closeErr := dp.Close(); closeErr != nil {
		setupLog.Error(closeErr, "closing data plane connections")
	}
	if err != nil {
		setupLog.Error(err, "manager exited with error")
		os.Exit(1)
	}
}

// loadCAs reads a PEM CA bundle, or returns nil (the system roots) when file
// is empty.
func loadCAs(file string) (*x509.CertPool, error) {
	if file == "" {
		return nil, nil
	}

	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading the data plane CA bundle: %w", err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, errors.New("the data plane CA bundle has no PEM certificates")
	}

	return pool, nil
}
