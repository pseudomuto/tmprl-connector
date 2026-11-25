// Package config loads the control plane's configuration from YAML.
//
// Loading goes through serde, so it's strict: unknown keys (including
// misspelled or wrongly cased ones), empty files, and malformed values are
// errors rather than settings silently left at their zero values.
//
// Load and LoadFile read a Config directly, and FromFile adds one to an fx
// app. All three go through Load, which validates, so none of them ever
// hands out an invalid Config.
package config
