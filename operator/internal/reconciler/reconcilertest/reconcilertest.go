// Package reconcilertest runs a reconciler package's tests against a real
// kube-apiserver and etcd (envtest) with a controller-runtime manager.
//
// Each reconciler package calls Run from its TestMain, registering its
// reconcilers in the setup callback. Every package's test binary gets its own
// envtest instance.
package reconcilertest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

// envtestVersion is the Kubernetes version the reconciler tests run against.
// Keep it in sync with the `test` command in dev.yaml, which downloads the
// binaries.
const envtestVersion = "1.37.x"

// Env is the running test environment handed to Run's setup callback.
type Env struct {
	// Client talks to the API server directly, bypassing the manager's cache,
	// so tests see writes immediately. It supports watches.
	Client client.WithWatch

	// Manager is not started yet when setup runs. Register reconcilers on it.
	Manager ctrl.Manager
}

// Run starts envtest with the repo's CRDs installed, builds a manager, and
// calls setup so the caller can register reconcilers. It then starts the
// manager, runs the tests, and tears everything down. The return value is the
// process exit code, meant for os.Exit in TestMain.
func Run(m *testing.M, setup func(*Env) error) int {
	code, err := run(m, setup)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return code
}

// run returns m.Run's exit code, or an error if the environment couldn't be
// set up or torn down cleanly.
func run(m *testing.M, setup func(*Env) error) (code int, err error) {
	assets, err := binaryAssetsDirectory()
	if err != nil {
		return 0, err
	}

	crds, err := crdDirectory()
	if err != nil {
		return 0, err
	}

	ctrl.SetLogger(zap.New(zap.UseDevMode(true), zap.WriteTo(os.Stderr)))

	testEnv := &envtest.Environment{
		BinaryAssetsDirectory: assets,
		CRDDirectoryPaths:     []string{crds},
		ErrorIfCRDPathMissing: true,
	}

	cfg, err := testEnv.Start()
	if err != nil {
		return 0, fmt.Errorf("starting envtest: %w", err)
	}
	defer func() {
		if stopErr := testEnv.Stop(); stopErr != nil {
			err = errors.Join(err, fmt.Errorf("stopping envtest: %w", stopErr))
		}
	}()

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))

	c, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return 0, fmt.Errorf("creating client: %w", err)
	}

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	if err != nil {
		return 0, fmt.Errorf("creating manager: %w", err)
	}

	if err := setup(&Env{Client: c, Manager: mgr}); err != nil {
		return 0, fmt.Errorf("setting up reconcilers: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	mgrDone := make(chan error, 1)
	go func() { mgrDone <- mgr.Start(ctx) }()

	code = m.Run()

	cancel()
	if err := <-mgrDone; err != nil {
		return 0, fmt.Errorf("manager exited with error: %w", err)
	}

	return code, nil
}

// binaryAssetsDirectory finds the envtest binaries (kube-apiserver, etcd) so
// plain `go test` works, not just `dev test`. KUBEBUILDER_ASSETS wins when set.
// Otherwise it asks setup-envtest for an installed copy of envtestVersion; it
// never downloads, so a missing install is an error pointing at `dev test`.
func binaryAssetsDirectory() (string, error) {
	if dir := os.Getenv("KUBEBUILDER_ASSETS"); dir != "" {
		return dir, nil
	}

	out, err := exec.Command("go", "tool", "setup-envtest", "use", "-i", "-p", "path", envtestVersion).Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(exitErr.Stderr))
		}
		return "", fmt.Errorf("finding envtest %s binaries (run `dev test` once to install them): %w", envtestVersion, err)
	}

	return string(bytes.TrimSpace(out)), nil
}

// crdDirectory returns operator/config/crd/bases under the module root. go test runs
// each package in its own directory, so the root is found by walking up to
// go.mod rather than using a path that depends on package depth.
func crdDirectory() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("finding CRD directory: %w", err)
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, "operator", "config", "crd", "bases"), nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("finding CRD directory: %w", err)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("finding CRD directory: no go.mod above the working directory")
		}
		dir = parent
	}
}
