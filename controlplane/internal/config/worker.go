package config

import (
	"fmt"
	"io"
	"os"

	"github.com/pseudomuto/go/validate"

	"github.com/pseudomuto/tmprl-connector/internal/serde"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

// Worker is the Temporal worker's configuration. It's deliberately separate
// from Config and holds only what the worker needs, so the worker's pod never
// receives the issuing CA key, Dex credentials, or serving TLS material.
type Worker struct {
	// DatabaseURL is the Postgres connection URL for the control plane's
	// records (key databaseUrl). It defaults to $DATABASE_URL (see Default).
	DatabaseURL string `yaml:"databaseUrl"`

	// Health is the health check listener (key health). Its Addr defaults
	// to DefaultHealthAddr (see Default).
	Health Listener `yaml:"health"`

	// Temporal says how to reach the Temporal frontend (key temporal).
	Temporal temporal.Config `yaml:"temporal"`
}

// LoadWorker reads a Worker from the YAML document in r. Like Load, it never
// returns an invalid Worker, and rejects unknown keys.
func LoadWorker(r io.Reader) (*Worker, error) {
	return serde.Unmarshal[Worker](r)
}

// LoadWorkerFile reads a Worker from the YAML file at path. If the file can't
// be opened, the error names path and wraps the cause.
func LoadWorkerFile(path string) (*Worker, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open config file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	return LoadWorker(f)
}

// Default fills in what the file may leave out: Health.Addr becomes
// DefaultHealthAddr, and DatabaseURL becomes $DATABASE_URL, when they're
// empty. It implements serde.Defaulter.
func (w *Worker) Default() {
	if w.Health.Addr == "" {
		w.Health.Addr = DefaultHealthAddr
	}

	if w.DatabaseURL == "" {
		w.DatabaseURL = os.Getenv("DATABASE_URL")
	}
}

// Validate checks w and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: databaseUrl is required, and health and
// temporal must pass their own Validate (health.addr, temporal.hostPort, ...).
// It implements serde.Validator.
func (w *Worker) Validate() error {
	return validate.Validate("",
		validate.Field("databaseUrl", w.DatabaseURL, validate.Required[string]()),
		validate.Nested("health", &w.Health),
		validate.Nested("temporal", &w.Temporal),
	)
}
