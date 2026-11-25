package config

import "go.uber.org/fx"

var (
	// module provides the *Config. It's unexported so FromFile, which
	// includes it, is the only way to add it to an app: including it twice
	// would provide *Config twice, which fx rejects.
	module = fx.Module("config", fx.Provide(func(p configParams) (*Config, error) {
		return LoadFile(p.ConfigFile)
	}))

	// configFileTag names the config file's path in the graph, so it can't
	// be confused with any other string.
	configFileTag = fx.ResultTags(`name:"configFile"`)
)

// configParams is what the module's provider needs from the graph.
type configParams struct {
	fx.In
	ConfigFile string `name:"configFile"`
}

// FromFile adds the *Config loaded from the YAML file at path to an fx app,
// as LoadFile would load it. The app fails to build if the file can't be
// read or decoded, or the Config is invalid.
func FromFile(path string) fx.Option {
	return fx.Options(fx.Supply(fx.Annotate(path, configFileTag)), module)
}
