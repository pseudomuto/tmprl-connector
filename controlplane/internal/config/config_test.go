package config_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pseudomuto/go/slices"
	"github.com/pseudomuto/go/validate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

// Decoding rules (strictness, URLs, empty documents) are tested in serde.
// These tests cover what config adds: its keys and loading from a file.

func TestLoad(t *testing.T) {
	t.Parallel()

	// Load checks that every file it's given exists.
	dir := t.TempDir()
	file := func(name string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		return path
	}
	keyFile, certFile := file("tls.key"), file("tls.crt")
	oidcCA, denylist := file("oidc-ca.pem"), file("denied.txt")
	caCert, caKey := file("ca.crt"), file("ca.key")
	dexCA, dexCert, dexKey := file("dex-ca.pem"), file("dex.crt"), file("dex.key")

	got, err := config.Load(strings.NewReader(`
addr: :8443
key: ` + keyFile + `
cert: ` + certFile + `
databaseUrl: postgres://tmprl@db.example.com:5432/tmprl
health:
  addr: :8081
oidc:
  caFile: ` + oidcCA + `
  allowedPrivateHosts: [idp.tmprl-system.svc]
auth:
  addr: :8444
  key: ` + keyFile + `
  cert: ` + certFile + `
  publicUrl: https://cp.example.com
  grpcAddress: cp.example.com:443
dex:
  issuer: https://cp.example.com/auth
  webUrl: https://dex.tmprl-system.svc:5554/auth
  grpcAddr: dex.tmprl-system.svc:5557
  caFile: ` + dexCA + `
  certFile: ` + dexCert + `
  keyFile: ` + dexKey + `
  ignoredConnectors: [local]
temporal:
  hostPort: temporal.example.com:7233
  namespace: tmprl
denylistFile: ` + denylist + `
issuingCA:
  caCert: ` + caCert + `
  caKey: ` + caKey + `
  certLifetime: 12h
tasks:
  images:
    noop: registry.example.com/noop@sha256:` + strings.Repeat("a", 64) + `
trustReloadInterval: 1m
shutdownTimeout: 25s
`))

	require.NoError(t, err)
	require.Equal(t, &config.Config{
		Listener: config.Listener{
			Addr:     ":8443",
			KeyFile:  keyFile,
			CertFile: certFile,
		},
		DatabaseURL: "postgres://tmprl@db.example.com:5432/tmprl",
		Health:      config.Listener{Addr: ":8081"},
		OIDC: config.OIDC{
			CAFile:              oidcCA,
			AllowedPrivateHosts: []string{"idp.tmprl-system.svc"},
		},
		Auth: config.Auth{
			Listener:    config.Listener{Addr: ":8444", KeyFile: keyFile, CertFile: certFile},
			PublicURL:   "https://cp.example.com",
			GRPCAddress: "cp.example.com:443",
		},
		Dex: config.Dex{
			Issuer:            "https://cp.example.com/auth",
			WebURL:            "https://dex.tmprl-system.svc:5554/auth",
			GRPCAddr:          "dex.tmprl-system.svc:5557",
			CAFile:            dexCA,
			CertFile:          dexCert,
			KeyFile:           dexKey,
			IgnoredConnectors: []string{"local"},
		},
		Temporal:     temporal.Config{HostPort: "temporal.example.com:7233", Namespace: "tmprl"},
		DenylistFile: denylist,
		IssuingCA:    &config.IssuingCA{CACert: caCert, CAKey: caKey, CertLifetime: 12 * time.Hour},
		Tasks: config.Tasks{Images: map[string]string{
			"noop": "registry.example.com/noop@sha256:" + strings.Repeat("a", 64),
		}},
		TrustReloadInterval: time.Minute,
		ShutdownTimeout:     25 * time.Second,
	}, got)
}

func TestLoadRejectsTheOldServiceAccountsKey(t *testing.T) {
	t.Parallel()

	_, err := config.Load(strings.NewReader(minimalConfig(t) + "serviceAccounts:\n  caCert: /etc/tmprl/ca.crt\n"))

	require.ErrorContains(t, err, `unknown field "serviceAccounts"`)
}

func TestLoadExplainsTheRemovedIssuersFile(t *testing.T) {
	t.Parallel()

	_, err := config.Load(strings.NewReader(minimalConfig(t) + "oidc:\n  issuersFile: /etc/tmprl/oidc/issuers.yaml\n"))

	require.ErrorContains(t, err, "oidc.issuersFile: was removed: identity providers now live in the Dex broker; "+
		"run `controlplane bootstrap` for the platform's connector, then register the others through "+
		"identityadmin.v1.IdentityAdminService")
}

func TestLoadExplainsTheRemovedSharedIssuers(t *testing.T) {
	t.Parallel()

	_, err := config.Load(strings.NewReader(
		minimalConfig(t) + "oidc:\n  sharedIssuers: [https://accounts.google.com]\n"))

	require.ErrorContains(t, err, "oidc.sharedIssuers: was removed: issuers are no longer exclusive to an "+
		"account; delete this key")
}

func TestLoadRequiresDex(t *testing.T) {
	t.Parallel()

	_, err := config.Load(strings.NewReader("addr: :8443\ndatabaseUrl: postgres://x\n"))

	require.ErrorContains(t, err, "dex.issuer: ")
	require.ErrorContains(t, err, "dex.grpcAddr: is required")
}

func TestLoadRequiresTemporal(t *testing.T) {
	t.Parallel()

	doc := strings.Replace(minimalConfig(t), "temporal:\n  hostPort: temporal:7233\n  namespace: tmprl\n", "", 1)
	_, err := config.Load(strings.NewReader(doc))

	require.ErrorContains(t, err, "temporal.hostPort: is required")
}

func TestLoadDefaultsTheHealthAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "no health key gets the default",
			input: "",
			want:  config.DefaultHealthAddr,
		},
		{
			name:  "an explicit address is kept",
			input: "health:\n  addr: 127.0.0.1:9000\n",
			want:  "127.0.0.1:9000",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := config.Load(strings.NewReader(minimalConfig(t) + tt.input))

			require.NoError(t, err)
			require.Equal(t, tt.want, got.Health.Addr)
		})
	}
}

func TestConfigValidateChecksTheAPISettings(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing")
	base := func() config.Config {
		return config.Config{
			Listener:    config.Listener{Addr: ":8443"},
			DatabaseURL: "postgres://x",
			Health:      config.Listener{Addr: ":8081"},
			Auth:        validAuth(),
			Dex:         validDex(t),
			Temporal:    temporal.Config{HostPort: "temporal:7233", Namespace: "tmprl"},
		}
	}

	tests := []struct {
		name    string
		change  func(*config.Config)
		wantErr string // empty when valid
	}{
		{
			name:   "no issuingCA block isn't validated",
			change: func(c *config.Config) { c.IssuingCA = nil },
		},
		{
			name:   "no tasks block is valid",
			change: func(c *config.Config) { c.Tasks = config.Tasks{} },
		},
		{
			name: "a task image pinned by digest is valid",
			change: func(c *config.Config) {
				c.Tasks.Images = map[string]string{"noop": "registry.example.com/noop@sha256:" + strings.Repeat("a", 64)}
			},
		},
		{
			name: "a task image without a digest is invalid, at its path",
			change: func(c *config.Config) {
				c.Tasks.Images = map[string]string{"noop": "registry.example.com/noop:latest"}
			},
			wantErr: `tasks.images.noop: "registry.example.com/noop:latest" must be pinned by digest ` +
				"(repo@sha256:<64 lowercase hex>)",
		},
		{
			name:    "a missing denylist file is invalid",
			change:  func(c *config.Config) { c.DenylistFile = missing },
			wantErr: "denylistFile: file not found: " + missing,
		},
		{
			name:    "an empty issuingCA block is invalid, at its path",
			change:  func(c *config.Config) { c.IssuingCA = &config.IssuingCA{} },
			wantErr: "issuingCA.caCert: is required\nissuingCA.caKey: is required",
		},
		{
			name:    "a negative trust reload interval is invalid",
			change:  func(c *config.Config) { c.TrustReloadInterval = -time.Second },
			wantErr: "trustReloadInterval: not greater than or equal to 0s",
		},
		{
			name:    "a negative shutdown timeout is invalid",
			change:  func(c *config.Config) { c.ShutdownTimeout = -time.Second },
			wantErr: "shutdownTimeout: not greater than or equal to 0s",
		},
		{
			name:   "a shutdown timeout under the stop budget is valid",
			change: func(c *config.Config) { c.ShutdownTimeout = 25 * time.Second },
		},
		{
			name:   "an unset shutdown timeout is valid, meaning the server default",
			change: func(c *config.Config) { c.ShutdownTimeout = 0 },
		},
		{
			name:    "a shutdown timeout equal to the stop budget is invalid",
			change:  func(c *config.Config) { c.ShutdownTimeout = 30 * time.Second },
			wantErr: "shutdownTimeout: must be under the 30s stop budget",
		},
		{
			name:    "a shutdown timeout over the stop budget is invalid",
			change:  func(c *config.Config) { c.ShutdownTimeout = 31 * time.Second },
			wantErr: "shutdownTimeout: must be under the 30s stop budget",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := base()
			tt.change(&c)
			err := c.Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}

func TestDefaultShutdownTimeoutIsUnderTheStopBudget(t *testing.T) {
	t.Parallel()

	require.Less(t, server.DefaultShutdownTimeout, config.StopTimeout)
}

func TestConfigDefault(t *testing.T) {
	t.Parallel()

	var empty config.Config
	empty.Default()
	require.Equal(t, config.DefaultHealthAddr, empty.Health.Addr)

	set := config.Config{Health: config.Listener{Addr: "127.0.0.1:9000"}}
	set.Default()
	require.Equal(t, "127.0.0.1:9000", set.Health.Addr, "Default replaced an address that was set")
}

func TestConfigDefaultReadsTheDatabaseURLFromTheEnvironment(t *testing.T) {
	// Not parallel: t.Setenv changes the whole process's environment.
	t.Setenv("DATABASE_URL", "postgres://from-env")

	var empty config.Config
	empty.Default()
	require.Equal(t, "postgres://from-env", empty.DatabaseURL)

	set := config.Config{DatabaseURL: "postgres://from-file"}
	set.Default()
	require.Equal(t, "postgres://from-file", set.DatabaseURL, "the environment replaced the file's databaseUrl")
}

func TestLoadRejectsAnInvalidConfig(t *testing.T) {
	// Not parallel: databaseUrl must stay missing even when the shell running
	// the tests sets DATABASE_URL.
	t.Setenv("DATABASE_URL", "")

	// Decodes cleanly, but has no addr, names a key file that doesn't exist,
	// and has no databaseUrl.
	missing := filepath.Join(t.TempDir(), "missing.key")
	got, err := config.Load(strings.NewReader("key: " + missing + "\n"))

	require.Nil(t, got)
	var verrs validate.Errors
	require.True(t, errors.As(err, &verrs), "err: %v", err)
	// Field is the leaf key; the dex ones are nested under dex (their
	// messages carry the full path, see TestConfigValidate).
	require.Equal(t, []string{"addr", "key", "databaseUrl", "addr", "publicUrl", "grpcAddress", "issuer", "webUrl", "grpcAddr", "caFile", "certFile", "keyFile", "hostPort", "namespace"}, slices.Map(verrs, validate.Error.Field))
}

func TestLoadRejectsANestedListener(t *testing.T) {
	t.Parallel()

	// The API listener's keys sit at the top level (addr, key, cert), so a
	// listener block is a mistake rather than something to ignore.
	_, err := config.Load(strings.NewReader("databaseUrl: postgres://x\nlistener:\n  addr: :8443\n"))

	require.ErrorContains(t, err, `unknown field "listener"`)
}

func TestLoadFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(name, contents string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
		return path
	}
	minimal := minimalConfig(t)
	valid := write("valid.yaml", minimal)
	typo := write("typo.yaml", "databaseURL: postgres://x\n")
	missing := filepath.Join(dir, "missing.yaml")

	tests := []struct {
		name    string
		path    string
		want    *config.Config
		wantIs  error    // when set, the error must wrap it
		wantMsg []string // substrings the error must contain
	}{
		{
			name: "a valid file is loaded",
			path: valid,
			want: &config.Config{
				Listener:    config.Listener{Addr: ":8443"},
				DatabaseURL: "postgres://x",
				Health:      config.Listener{Addr: config.DefaultHealthAddr},
				Auth:        validAuth(),
				Dex:         validDex(t),
				Temporal:    temporal.Config{HostPort: "temporal:7233", Namespace: "tmprl"},
			},
		},
		{
			name:    "a missing file names the path",
			path:    missing,
			wantIs:  fs.ErrNotExist,
			wantMsg: []string{missing},
		},
		{
			// Keys are case-sensitive: databaseURL isn't databaseUrl.
			name:    "a decoding error is returned",
			path:    typo,
			wantMsg: []string{`unknown field "databaseURL"`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := config.LoadFile(tt.path)

			if tt.want != nil {
				require.NoError(t, err)
				require.Equal(t, tt.want, got)
				return
			}
			require.Nil(t, got)
			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}
			for _, msg := range tt.wantMsg {
				require.ErrorContains(t, err, msg)
			}
		})
	}
}

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	valid := config.Config{
		Listener:    config.Listener{Addr: ":8443"},
		DatabaseURL: "postgres://x",
		Health:      config.Listener{Addr: ":8081"},
		Auth:        validAuth(),
		Dex:         validDex(t),
		Temporal:    temporal.Config{HostPort: "temporal:7233", Namespace: "tmprl"},
	}
	require.NoError(t, valid.Validate())

	var verrs validate.Errors
	require.True(t, errors.As((&config.Config{}).Validate(), &verrs))

	// Paths are the YAML keys, so they name what to fix in the file. The
	// API listener's keys are top-level, so its paths have no prefix.
	require.Equal(t, []string{
		"addr: is not a valid host:port",
		"health.addr: is not a valid host:port",
		"databaseUrl: is required",
		"auth.addr: is not a valid host:port",
		"auth.publicUrl: is required",
		"auth.grpcAddress: is required",
		`dex.issuer: issuer "" must be an https URL without user info, query, or fragment`,
		"dex.webUrl: is required",
		"dex.grpcAddr: is required",
		"dex.caFile: is required",
		"dex.certFile: is required",
		"dex.keyFile: is required",
		"temporal.hostPort: is required",
		"temporal.namespace: is required",
	}, slices.Map(verrs, validate.Error.Error))
}

func TestConfigValidateChecksTheDexIssuerAgainstTheAuthURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		issuer  string
		wantErr string // empty when valid
	}{
		{name: "the issuer is the public URL plus /auth", issuer: "https://cp.example.com/auth"},
		{
			name:    "dex issuer must match the auth public URL",
			issuer:  "https://dex.example/auth",
			wantErr: `dex.issuer: must be auth.publicUrl + "/auth" (https://cp.example.com/auth)`,
		},
		{
			name:    "an invalid issuer is reported once, not also as a mismatch",
			issuer:  "http://cp.example.com/auth",
			wantErr: `dex.issuer: issuer "http://cp.example.com/auth" must be an https URL without user info, query, or fragment`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := config.Config{
				Listener:    config.Listener{Addr: ":8443"},
				DatabaseURL: "postgres://x",
				Health:      config.Listener{Addr: ":8081"},
				Auth:        validAuth(),
				Dex:         validDex(t),
				Temporal:    temporal.Config{HostPort: "temporal:7233", Namespace: "tmprl"},
			}
			c.Dex.Issuer = tt.issuer
			err := c.Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}

// minimalConfig returns the smallest valid config document; tests append the
// keys they care about.
func minimalConfig(t *testing.T) string {
	t.Helper()

	d := validDex(t)

	a := validAuth()

	return "addr: :8443\ndatabaseUrl: postgres://x\n" +
		"auth:\n  addr: " + a.Listener.Addr + "\n  publicUrl: " + a.PublicURL + "\n  grpcAddress: " + a.GRPCAddress + "\n" +
		"temporal:\n  hostPort: temporal:7233\n  namespace: tmprl\n" +
		"dex:\n  issuer: " + d.Issuer + "\n  webUrl: " + d.WebURL + "\n  grpcAddr: " + d.GRPCAddr + "\n" +
		"  caFile: " + d.CAFile + "\n  certFile: " + d.CertFile + "\n  keyFile: " + d.KeyFile + "\n"
}

// dexBlocks remembers each test's Dex block, so validDex and minimalConfig
// agree on the files they created.
var dexBlocks sync.Map

// validDex returns a valid Dex block for t, with its files created in a
// temporary directory. It's the block minimalConfig's document decodes to.
func validDex(t *testing.T) config.Dex {
	t.Helper()

	if d, ok := dexBlocks.Load(t); ok {
		return d.(config.Dex)
	}

	dir := t.TempDir()
	file := func(name string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		return path
	}
	d := config.Dex{
		Issuer:   "https://cp.example.com/auth",
		WebURL:   "https://dex.tmprl-system.svc:5554/auth",
		GRPCAddr: "dex.tmprl-system.svc:5557",
		CAFile:   file("dex-ca.pem"),
		CertFile: file("dex.crt"),
		KeyFile:  file("dex.key"),
	}
	dexBlocks.Store(t, d)

	return d
}

// validAuth returns a valid Auth block, the one minimalConfig's document
// decodes to. Its public URL agrees with validDex's issuer.
func validAuth() config.Auth {
	return config.Auth{
		Listener:    config.Listener{Addr: ":8444"},
		PublicURL:   "https://cp.example.com",
		GRPCAddress: "cp.example.com:443",
	}
}
