package config

import "go.uber.org/fx"

var (
	// module provides the *Config. It's unexported so FromFile, which
	// includes it, is the only way to add it to an app: including it twice
	// would provide *Config twice, which fx rejects.
	module = fx.Module("config", fx.Provide(
		func(p configParams) (*Config, error) { return LoadFile(p.ConfigFile) },
		func(c *Config) DatabaseURL { return DatabaseURL(c.DatabaseURL) },
	))

	// workerModule provides the *Worker, unexported for the same reason as
	// module.
	workerModule = fx.Module("workerconfig", fx.Provide(
		func(p configParams) (*Worker, error) { return LoadWorkerFile(p.ConfigFile) },
		func(w *Worker) DatabaseURL { return DatabaseURL(w.DatabaseURL) },
	))

	// configFileTag names the config file's path in the graph, so it can't
	// be confused with any other string.
	configFileTag = fx.ResultTags(`name:"configFile"`)
)

type (
	// DatabaseURL is the Postgres connection URL the store opens. Both
	// FromFile and WorkerFromFile provide it, so the store doesn't depend on
	// which config file format the process reads.
	DatabaseURL string

	// configParams is what the module's provider needs from the graph.
	configParams struct {
		fx.In
		ConfigFile string `name:"configFile"`
	}
)

// FromFile adds the *Config loaded from the YAML file at path to an fx app,
// as LoadFile would load it. The app fails to build if the file can't be
// read or decoded, or the Config is invalid. It also provides the Config's
// DatabaseURL.
func FromFile(path string) fx.Option {
	return fx.Options(fx.Supply(fx.Annotate(path, configFileTag)), module)
}

// WorkerFromFile adds the *Worker loaded from the YAML file at path to an fx
// app, as LoadWorkerFile would load it, along with its DatabaseURL. The app
// fails to build if the file can't be read or decoded, or the Worker is
// invalid.
func WorkerFromFile(path string) fx.Option {
	return fx.Options(fx.Supply(fx.Annotate(path, configFileTag)), workerModule)
}
