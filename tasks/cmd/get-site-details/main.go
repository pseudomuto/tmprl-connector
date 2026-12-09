// Command get-site-details is the get-site-details task: it collects a
// self-hosted Temporal cluster's report and writes it as the task's result.
//
// Connection targets come only from the operator's environment, never from
// args (the only flag is --window), and proxy settings are ignored.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/result"
	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails"
)

const (
	// namespaceFile holds the namespace the pod runs in.
	namespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

	// collectBudget bounds collecting the report. With writeTimeout, it
	// stays under the Job's 15 minutes, so a slow cluster still ends in a
	// result (with whatever sections timed out marked) or a logged failure
	// instead of a killed pod.
	collectBudget = 12 * time.Minute

	// writeTimeout bounds writing the result. It's separate from the
	// collection's budget, so a collection that used all of it still
	// writes what it has.
	writeTimeout = time.Minute
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log, os.Args[1:]); err != nil {
		log.Error("get-site-details failed", "error", err)
		os.Exit(1)
	}
}

// run collects and writes the report. args are the command line's arguments
// after the program name. They're parsed first, on a flag set of their own
// that stays quiet, so a bad flag comes back as an error for main to log.
func run(log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("get-site-details", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	window := fs.Duration("window", 0, "how far back to measure throughput, from 1h to 720h (required)")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parsing flags: %w", err)
	}
	if *window <= 0 {
		return errors.New("--window is required and must be positive, as in --window=168h")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	collectCtx, cancel := context.WithTimeout(ctx, collectBudget)
	defer cancel()

	cfg, err := sitedetails.ConfigFromEnv(os.Getenv, *window)
	if err != nil {
		return fmt.Errorf("reading the configuration: %w", err)
	}

	collector, conn, err := sitedetails.Dial(collectCtx, cfg)
	if err != nil {
		return fmt.Errorf("connecting: %w", err)
	}
	defer func() { _ = conn.Close() }()
	collector.Log = log

	report, err := collector.Collect(collectCtx)
	if err != nil {
		return fmt.Errorf("collecting the report: %w", err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encoding the report: %w", err)
	}

	secrets, err := secretsClient()
	if err != nil {
		return err
	}
	writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancelWrite()
	if err := result.Write(writeCtx, secrets, os.Getenv, raw); err != nil {
		return fmt.Errorf("writing the result: %w", err)
	}
	log.Info("wrote the result", "bytes", len(raw), "namespaces", len(report.Namespaces))
	return nil
}

// secretsClient returns a Secrets client for the pod's own namespace, over
// the in-cluster config with proxy settings from the environment ignored.
func secretsClient() (corev1client.SecretInterface, error) {
	ns, err := os.ReadFile(namespaceFile)
	if err != nil {
		return nil, fmt.Errorf("reading the pod's namespace: %w", err)
	}

	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("loading the in-cluster config: %w", err)
	}
	cfg.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }

	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("building the Kubernetes client: %w", err)
	}
	return cs.CoreV1().Secrets(strings.TrimSpace(string(ns))), nil
}
