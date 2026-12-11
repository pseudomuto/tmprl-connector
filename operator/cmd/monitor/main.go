// Command monitor is the site health monitor: it checks the Temporal
// cluster of each Site with spec.monitoring.enabled and writes the Site's
// SiteHealth. It runs in its own namespace and reads only the operator's
// credentials copies there (ADR 0015).
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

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
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor"
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor/checks"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/monitorcreds"
)

const (
	leaderElectionID = "tmprl-monitor.tmprl.pseudomuto.com"

	// hysteresisRuns is how many runs in a row a better state needs.
	hysteresisRuns = 3
)

func main() {
	var (
		metricsAddr  string
		probeAddr    string
		leaderElect  bool
		printVersion bool
		namespace    string
		interval     time.Duration
		timeout      time.Duration
	)

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Address the metrics endpoint binds to. Use 0 to disable.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address the health probe endpoint binds to.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Enable leader election to ensure only one active monitor.")
	flag.BoolVar(&printVersion, "version", false, "Print build information and exit.")
	flag.StringVar(&namespace, "namespace", os.Getenv("POD_NAMESPACE"),
		"The monitor's own namespace, where the operator copies Sites' Temporal credentials. "+
			"Defaults to $POD_NAMESPACE. Required.")
	flag.DurationVar(&interval, "interval", 15*time.Second, "How often each monitored Site is checked.")
	flag.DurationVar(&timeout, "check-timeout", 5*time.Second, "How long each check may take. Must be under --interval.")

	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	if printVersion {
		fmt.Printf("tmprl-monitor %s (commit %s, built %s)\n", build.Version, build.Commit, build.BuildTime)
		return
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts)))
	setupLog := ctrl.Log.WithName("setup")

	switch {
	case namespace == "":
		setupLog.Error(nil, "--namespace is required: set it or $POD_NAMESPACE to the monitor's namespace")
		os.Exit(1)
	case interval <= 0:
		setupLog.Error(nil, "--interval must be positive", "interval", interval)
		os.Exit(1)
	case timeout <= 0 || timeout >= interval:
		setupLog.Error(nil, "--check-timeout must be positive and under --interval", "checkTimeout", timeout,
			"interval", interval)
		os.Exit(1)
	}

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))

	// The only Secrets the monitor reads are the operator's credentials
	// copies in its own namespace, and it caches only those: its access is a
	// Role there. Sites and SiteHealths are cluster-scoped.
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       leaderElectionID,
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&corev1.Secret{}: {Namespaces: map[string]cache.Config{
				namespace: {LabelSelector: monitorcreds.CacheSelector()},
			}},
		}},
	})
	if err != nil {
		setupLog.Error(err, "unable to create manager")
		os.Exit(1)
	}

	if err := (&monitor.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Namespace: namespace,
		Interval:  interval,
		Timeout:   timeout,
		Checks:    checks.All(),
		Tracker:   monitor.NewTracker(hysteresisRuns),
		Dial:      monitor.Dial,
		Now:       time.Now,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "site-health")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting monitor",
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "monitor exited with error")
		os.Exit(1)
	}
}
