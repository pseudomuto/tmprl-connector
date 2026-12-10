package temporalconn_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/temporalconn"
)

// source builds a Credentials holding files, once per kind of source.
type source struct {
	name  string
	build func(t *testing.T, files map[string][]byte) temporalconn.Credentials
}

var sources = []source{
	{
		name: "files",
		build: func(t *testing.T, files map[string][]byte) temporalconn.Credentials {
			t.Helper()
			dir := t.TempDir()
			for name, b := range files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), b, 0o600))
			}
			return temporalconn.DirCredentials(dir)
		},
	},
	{
		name: "a map",
		build: func(_ *testing.T, files map[string][]byte) temporalconn.Credentials {
			return temporalconn.MapCredentials(files)
		},
	},
}

func TestValidate(t *testing.T) {
	t.Parallel()

	cert, key := selfSigned(t)

	tests := []struct {
		name    string
		cfg     temporalconn.Config
		files   map[string][]byte
		wantErr string
	}{
		{
			name:  "a TLS config with every file is valid",
			cfg:   temporalconn.Config{HostPort: "t:7233", TLS: true, PrometheusURL: "https://prom:9090"},
			files: map[string][]byte{"tls.crt": cert, "tls.key": key, "ca.crt": cert, "token": []byte("tok"), "prometheus-token": []byte("ptok"), "prometheus-ca.crt": cert},
		},
		{
			name:  "no credentials is valid",
			cfg:   temporalconn.Config{HostPort: "t:7233"},
			files: nil,
		},
		{
			name:    "a token with only whitespace is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233", TLS: true},
			files:   map[string][]byte{"token": []byte(" \n")},
			wantErr: "token is empty",
		},
		{
			name:    "an empty token is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233", TLS: true},
			files:   map[string][]byte{"token": {}},
			wantErr: "token is empty",
		},
		{
			name:    "a token without TLS is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233"},
			files:   map[string][]byte{"token": []byte("tok")},
			wantErr: "a bearer token needs TLS",
		},
		{
			name:    "a client certificate without TLS is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233"},
			files:   map[string][]byte{"tls.crt": cert},
			wantErr: "tls.crt is set, but TLS is off",
		},
		{
			name:    "a client key without TLS is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233"},
			files:   map[string][]byte{"tls.key": key},
			wantErr: "tls.key is set, but TLS is off",
		},
		{
			name:    "a CA without TLS is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233"},
			files:   map[string][]byte{"ca.crt": cert},
			wantErr: "ca.crt is set, but TLS is off",
		},
		{
			name:    "a prometheus URL that isn't http or https is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233", PrometheusURL: "ftp://prom:9090"},
			wantErr: "the Prometheus URL must be an http or https URL",
		},
		{
			name:    "a prometheus token with an http URL is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233", PrometheusURL: "http://prom:9090"},
			files:   map[string][]byte{"prometheus-token": []byte("ptok")},
			wantErr: "https",
		},
		{
			name:    "an empty prometheus token is an error",
			cfg:     temporalconn.Config{HostPort: "t:7233", PrometheusURL: "https://prom:9090"},
			files:   map[string][]byte{"prometheus-token": []byte("\n")},
			wantErr: "prometheus-token is empty",
		},
	}

	for _, src := range sources {
		for _, tc := range tests {
			t.Run(tc.name+" from "+src.name, func(t *testing.T) {
				t.Parallel()

				cfg := tc.cfg
				cfg.Credentials = src.build(t, tc.files)

				err := cfg.Validate()
				if tc.wantErr == "" {
					require.NoError(t, err)
					return
				}
				require.ErrorContains(t, err, tc.wantErr)
			})
		}
	}
}

func TestPrometheusToken(t *testing.T) {
	t.Parallel()

	for _, src := range sources {
		t.Run("a redirect never carries the token to another server, from "+src.name, func(t *testing.T) {
			t.Parallel()

			var leaked atomic.Int32
			plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				leaked.Add(1)
			}))
			t.Cleanup(plain.Close)

			prom := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "Bearer s3cret", r.Header.Get("Authorization"))
				http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusTemporaryRedirect)
			}))
			t.Cleanup(prom.Close)

			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: prom.Certificate().Raw})
			api, err := temporalconn.Prometheus(temporalconn.Config{
				HostPort:      "127.0.0.1:1",
				PrometheusURL: prom.URL,
				Credentials: src.build(t, map[string][]byte{
					"prometheus-ca.crt": ca,
					"prometheus-token":  []byte("s3cret"),
				}),
			})
			require.NoError(t, err)

			_, _, err = api.Query(t.Context(), "up", time.Now())
			require.Error(t, err)
			require.Zero(t, leaked.Load())
		})
	}

	t.Run("no prometheus URL is an error", func(t *testing.T) {
		t.Parallel()

		_, err := temporalconn.Prometheus(temporalconn.Config{HostPort: "t:7233"})
		require.Error(t, err)
	})
}

func TestFrontend(t *testing.T) {
	t.Parallel()

	cert, key := selfSigned(t)
	_, otherKey := selfSigned(t)

	t.Run("a token without TLS is refused", func(t *testing.T) {
		t.Parallel()

		_, err := temporalconn.Frontend(temporalconn.Config{
			HostPort:    "127.0.0.1:1",
			Credentials: temporalconn.MapCredentials(map[string][]byte{"token": []byte("tok")}),
		})
		require.ErrorContains(t, err, "a bearer token needs TLS")
	})

	t.Run("a certificate and key that don't match are refused", func(t *testing.T) {
		t.Parallel()

		_, err := temporalconn.Frontend(temporalconn.Config{
			HostPort: "127.0.0.1:1",
			TLS:      true,
			Credentials: temporalconn.MapCredentials(map[string][]byte{
				"tls.crt": cert, "tls.key": otherKey,
			}),
		})
		require.ErrorContains(t, err, "loading tls.crt and tls.key")
	})

	t.Run("a certificate without its key is refused", func(t *testing.T) {
		t.Parallel()

		_, err := temporalconn.Frontend(temporalconn.Config{
			HostPort:    "127.0.0.1:1",
			TLS:         true,
			Credentials: temporalconn.MapCredentials(map[string][]byte{"tls.crt": cert}),
		})
		require.ErrorContains(t, err, "tls.crt and tls.key must be set together")
	})

	t.Run("a valid TLS config connects lazily", func(t *testing.T) {
		t.Parallel()

		conn, err := temporalconn.Frontend(temporalconn.Config{
			HostPort: "127.0.0.1:1",
			TLS:      true,
			Credentials: temporalconn.MapCredentials(map[string][]byte{
				"tls.crt": cert, "tls.key": key, "ca.crt": cert, "token": []byte("tok"),
			}),
		})
		require.NoError(t, err)
		require.NoError(t, conn.Close())
	})
}

// selfSigned returns a PEM certificate and its PEM private key.
func selfSigned(t *testing.T) (cert, key []byte) {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(priv)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}
