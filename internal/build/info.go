// Package build exposes metadata about how the running binary was built.
//
// The values are set at link time via -ldflags, for example:
//
//	go build -ldflags "-X github.com/pseudomuto/tmprl-connector/internal/build.Version=v1.2.3" ./operator/cmd/operator
//
// `dev build` sets them from git when it can and keeps the defaults otherwise.
// `dev image` (and the Dockerfile) always sets real values, since images are
// the release artifacts.
package build

var (
	// Version is the release version, from `git describe --tags --always
	// --dirty`. Defaults to "latest".
	Version = "latest"

	// Commit is the full git commit SHA the binary was built from. Defaults to
	// "unknown".
	Commit = "unknown"

	// BuildTime is when the binary was built, in UTC RFC 3339 format. Defaults
	// to "now".
	BuildTime = "now"
)
