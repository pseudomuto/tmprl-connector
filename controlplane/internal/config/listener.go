package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/pseudomuto/go/validate"
)

// errInvalidHostPort is the message for an addr isHostPort rejects.
var errInvalidHostPort = errors.New("is not a valid host:port")

// Listener is where a server listens and, optionally, the TLS
// certificate it serves.
type Listener struct {
	// Addr is the address to listen on, e.g. ":8443" (key addr).
	Addr string `yaml:"addr"`

	// KeyFile and CertFile are the PEM private key and certificate
	// files (keys key and cert).
	KeyFile  string `yaml:"key"`
	CertFile string `yaml:"cert"`
}

// Validate checks l and reports every problem at once, as a
// validate.Errors whose paths are the YAML keys (addr, key, cert):
//
//   - Addr is required and must be host:port with a numeric port from 0 to
//     65535 (":8443", "localhost:8443", "[::1]:8443"). Named ports such as
//     ":https" are rejected.
//   - KeyFile and CertFile are optional, but each one that's set must name a
//     path that exists.
//
// It doesn't read the files, so it can't tell whether they hold a usable key
// and certificate.
func (l *Listener) Validate() error {
	return validate.Validate("",
		validate.Field("addr", l.Addr, isHostPort()),
		validate.Field("key", l.KeyFile, fileExists()),
		validate.Field("cert", l.CertFile, fileExists()),
	)
}

// isHostPort accepts host:port addresses with a numeric port in range and no
// path in the host.
func isHostPort() validate.Check[string] {
	return func(s string) error {
		host, port, err := net.SplitHostPort(s)
		if err != nil {
			return errInvalidHostPort
		}

		if strings.ContainsAny(host, "/") {
			return errInvalidHostPort
		}

		p, err := strconv.Atoi(port)
		if err != nil || p < 0 || p > 65535 {
			return errInvalidHostPort
		}

		return nil
	}
}

// fileExists accepts an empty path, or one os.Stat finds.
func fileExists() validate.Check[string] {
	return func(path string) error {
		path = strings.TrimSpace(path)
		if path == "" {
			return nil
		}

		if _, err := os.Stat(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("file not found: %s", path)
			}

			return fmt.Errorf("failed to stat file %s: %w", path, err)
		}

		return nil
	}
}
