package identity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// reloadInterval is how often Run reloads in TestRun. It's fake time inside
// a synctest bubble, so the value only needs to be positive.
const reloadInterval = 10 * time.Second

type (
	// logRecorder collects log lines. It's safe for concurrent use, since
	// TrustStore.Run logs from its own goroutine.
	logRecorder struct {
		mu    sync.Mutex
		lines []string
	}

	// runHarness is a TrustStore over temp trust files, with its logs recorded.
	runHarness struct {
		ts        *identity.TrustStore
		logs      logRecorder
		root      *identitytest.CA
		acme      *identitytest.CA
		acmeConn  tls.ConnectionState
		rootsFile string
		denyFile  string
	}
)

func TestTenantFromPeer(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", identitytest.AccountURI("acme123"))
	globex := root.NewIntermediate(t, "globex", identitytest.AccountURI("globex"))
	acmeLeaf := acme.IssueServiceAccount(t, "svc").Leaf
	rootLeaf := root.IssueServiceAccount(t, "svc").Leaf

	intermediate := func(uris ...string) *x509.Certificate {
		return root.NewIntermediate(t, "test", uris...).Cert
	}
	leaf := func(uris ...string) *x509.Certificate {
		return acme.IssueClient(t, "test", uris...).Leaf
	}
	chain := func(certs ...*x509.Certificate) []*x509.Certificate { return certs }
	serviceAccount := func(account, name string) identity.Tenant {
		return identity.Tenant{
			AccountID: account,
			Principal: identity.Principal{Kind: identity.PrincipalServiceAccount, Name: name},
		}
	}

	tests := []struct {
		name    string
		chains  [][]*x509.Certificate
		want    identity.Tenant
		wantErr string
	}{
		{
			name:   "account intermediate and service account leaf",
			chains: [][]*x509.Certificate{chain(acmeLeaf, acme.Cert, root.Cert)},
			want:   serviceAccount("acme123", "svc"),
		},
		{
			name:   "extra non-tmprl URI SANs are ignored",
			chains: [][]*x509.Certificate{chain(leaf("spiffe://cluster/ns/sa/ctl", identitytest.ServiceAccountURI("ctl")), intermediate("https://example.com", identitytest.AccountURI("acmeco")), root.Cert)},
			want:   serviceAccount("acmeco", "ctl"),
		},
		{
			name:    "admin role on the intermediate",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(identitytest.AccountURI("opsadm"), "tmprl://roles/admin"), root.Cert)},
			wantErr: `has role URI "tmprl://roles/admin"`,
		},
		{
			name:    "any role on the intermediate",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(identitytest.AccountURI("acmeco"), "tmprl://roles/owner"), root.Cert)},
			wantErr: `has role URI "tmprl://roles/owner"`,
		},
		{
			name:    "admin role on the leaf",
			chains:  [][]*x509.Certificate{chain(leaf(identitytest.ServiceAccountURI("svc"), "tmprl://roles/admin"), acme.Cert, root.Cert)},
			wantErr: `unexpected URI SAN "tmprl://roles/admin"`,
		},
		{
			name:    "leaf without a service account URI",
			chains:  [][]*x509.Certificate{chain(leaf(), acme.Cert, root.Cert)},
			wantErr: "has no tmprl://service-accounts/<name> URI SAN",
		},
		{
			name:    "leaf with two service account URIs",
			chains:  [][]*x509.Certificate{chain(leaf(identitytest.ServiceAccountURI("a"), identitytest.ServiceAccountURI("b")), acme.Cert, root.Cert)},
			wantErr: "has 2 service account URI SANs",
		},
		{
			name:    "service account URI with an invalid name",
			chains:  [][]*x509.Certificate{chain(leaf(identitytest.ServiceAccountURI("Ctl_1")), acme.Cert, root.Cert)},
			wantErr: "invalid service account name",
		},
		{
			name:    "service account URI with nested path",
			chains:  [][]*x509.Certificate{chain(leaf("tmprl://service-accounts/ns/ctl"), acme.Cert, root.Cert)},
			wantErr: "malformed service account URI",
		},
		{
			name:    "service account URI with a query",
			chains:  [][]*x509.Certificate{chain(leaf("tmprl://service-accounts/ctl?x=1"), acme.Cert, root.Cert)},
			wantErr: "malformed service account URI",
		},
		{
			name:    "service account URI with user info",
			chains:  [][]*x509.Certificate{chain(leaf("tmprl://u@service-accounts/ctl"), acme.Cert, root.Cert)},
			wantErr: "malformed service account URI",
		},
		{
			name:    "service account URI with a port",
			chains:  [][]*x509.Certificate{chain(leaf("tmprl://service-accounts:8443/ctl"), acme.Cert, root.Cert)},
			wantErr: "malformed service account URI",
		},
		{
			name:    "service account URI with empty name",
			chains:  [][]*x509.Certificate{chain(leaf("tmprl://service-accounts/"), acme.Cert, root.Cert)},
			wantErr: "malformed service account URI",
		},
		{
			name:    "account URI on the leaf",
			chains:  [][]*x509.Certificate{chain(leaf(identitytest.ServiceAccountURI("svc"), identitytest.AccountURI("globex")), acme.Cert, root.Cert)},
			wantErr: `unexpected URI SAN "tmprl://accounts/globex"`,
		},
		{
			name:    "no chains",
			chains:  nil,
			wantErr: "no verified client certificate chain",
		},
		{
			name:    "leaf issued by root",
			chains:  [][]*x509.Certificate{chain(rootLeaf, root.Cert)},
			wantErr: "got a chain of 2",
		},
		{
			name:    "intermediate without account URI",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(), root.Cert)},
			wantErr: "has no tmprl://accounts/<account-id> URI SAN",
		},
		{
			name:    "intermediate with two account URIs",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(identitytest.AccountURI("acmeco"), identitytest.AccountURI("globex")), root.Cert)},
			wantErr: "has 2 account URI SANs",
		},
		{
			name:    "account URI with nested path",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://accounts/acme/extra"), root.Cert)},
			wantErr: "malformed account URI",
		},
		{
			name:    "account URI with wrong host",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://users/acme"), root.Cert)},
			wantErr: "malformed account URI",
		},
		{
			name:    "account URI with empty account ID",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://accounts/"), root.Cert)},
			wantErr: "malformed account URI",
		},
		{
			name:    "account URI with an invalid account ID",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://accounts/Acme-Co"), root.Cert)},
			wantErr: "invalid account ID",
		},
		{
			name: "chains disagree on account",
			chains: [][]*x509.Certificate{
				chain(acmeLeaf, acme.Cert, root.Cert),
				chain(acmeLeaf, globex.Cert, root.Cert),
			},
			wantErr: "multiple accounts",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tenant, err := identity.TenantFromPeer(peerWithChains(t.Context(), tt.chains...))

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, tenant)
		})
	}
}

func TestVerifyConnection(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", identitytest.AccountURI("acmeco"))
	acmeOld := root.NewIntermediate(t, "acme old", identitytest.AccountURI("acmeco"))
	globex := root.NewIntermediate(t, "globex", identitytest.AccountURI("globex"))
	acmeLeaf := acme.IssueServiceAccount(t, "svc").Leaf
	acmeOldLeaf := acmeOld.IssueServiceAccount(t, "svc").Leaf
	globexLeaf := globex.IssueServiceAccount(t, "svc").Leaf
	rootLeaf := root.IssueServiceAccount(t, "svc").Leaf

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	denyFile := writeTestFile(t, dir, "denied.txt", identitytest.Fingerprint(acmeOld.Cert)+"\n")
	ts, err := identity.NewTrustStore(rootsFile, denyFile, testr.New(t))
	require.NoError(t, err)

	chain := func(certs ...*x509.Certificate) []*x509.Certificate { return certs }

	tests := []struct {
		name    string
		chains  [][]*x509.Certificate
		peer    []*x509.Certificate // defaults to the first chain's leaf
		wantErr string
	}{
		{
			// Whether a certificate is required is the tls.Config's
			// ClientAuth decision, not the trust store's.
			name: "no client certificate",
		},
		{
			name:    "a client certificate that wasn't verified",
			peer:    []*x509.Certificate{globexLeaf},
			wantErr: "no verified client certificate chain",
		},
		{
			name:    "verified chains without peer certificates are still checked",
			chains:  [][]*x509.Certificate{chain(acmeOldLeaf, acmeOld.Cert, root.Cert)},
			peer:    []*x509.Certificate{},
			wantErr: "issued by denied intermediate",
		},
		{
			name:   "allowed intermediate",
			chains: [][]*x509.Certificate{chain(globexLeaf, globex.Cert, root.Cert)},
		},
		{
			name:   "allowed intermediate for same account as a denied one",
			chains: [][]*x509.Certificate{chain(acmeLeaf, acme.Cert, root.Cert)},
		},
		{
			name:    "denied intermediate",
			chains:  [][]*x509.Certificate{chain(acmeOldLeaf, acmeOld.Cert, root.Cert)},
			wantErr: "issued by denied intermediate " + identitytest.Fingerprint(acmeOld.Cert),
		},
		{
			name: "any chain through a denied intermediate",
			chains: [][]*x509.Certificate{
				chain(acmeLeaf, acme.Cert, root.Cert),
				chain(acmeLeaf, acmeOld.Cert, root.Cert),
			},
			wantErr: "issued by denied intermediate",
		},
		{
			name:    "leaf issued by root",
			chains:  [][]*x509.Certificate{chain(rootLeaf, root.Cert)},
			wantErr: "got a chain of 2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			peerCerts := tt.peer
			if peerCerts == nil && len(tt.chains) > 0 {
				peerCerts = tt.chains[0][:1]
			}

			err := ts.VerifyConnection(tls.ConnectionState{PeerCertificates: peerCerts, VerifiedChains: tt.chains})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestNewTrustStore(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", identitytest.AccountURI("acmeco"))
	acmeChain := []*x509.Certificate{acme.IssueServiceAccount(t, "svc").Leaf, acme.Cert, root.Cert}

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	notPEM := writeTestFile(t, dir, "not-pem", "definitely not PEM")
	denyFile := writeTestFile(t, dir, "denied.txt", identitytest.Fingerprint(acme.Cert)+"\n")
	badDeny := writeTestFile(t, dir, "bad-denied.txt", "not a fingerprint\n")
	missing := filepath.Join(dir, "missing")

	tests := []struct {
		name       string
		rootsFile  string
		denyFile   string
		wantErr    string
		wantDenied bool
	}{
		{name: "roots only", rootsFile: rootsFile},
		{name: "roots and denylist", rootsFile: rootsFile, denyFile: denyFile, wantDenied: true},
		{name: "missing roots file", rootsFile: missing, wantErr: "reading root CAs"},
		{name: "roots file has no certificates", rootsFile: notPEM, wantErr: "no PEM certificates found"},
		{name: "missing denylist", rootsFile: rootsFile, denyFile: missing, wantErr: "reading intermediate denylist"},
		{name: "malformed denylist", rootsFile: rootsFile, denyFile: badDeny, wantErr: "parsing intermediate denylist"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ts, err := identity.NewTrustStore(tt.rootsFile, tt.denyFile, testr.New(t))
			if tt.wantErr != "" {
				require.Nil(t, ts)
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)

			require.True(t, clientCAs(t, ts).Equal(identitytest.Pool(root)), "should load the roots")

			err = ts.VerifyConnection(tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{acmeChain}})
			if tt.wantDenied {
				require.ErrorContains(t, err, "denied intermediate")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDenylistFormats(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", identitytest.AccountURI("acmeco"))
	acmeChain := []*x509.Certificate{acme.IssueServiceAccount(t, "svc").Leaf, acme.Cert, root.Cert}

	fp := identitytest.Fingerprint(acme.Cert)
	// The format `openssl x509 -noout -fingerprint -sha256` prints.
	var pairs []string
	for i := 0; i < len(fp); i += 2 {
		pairs = append(pairs, strings.ToUpper(fp[i:i+2]))
	}
	opensslFP := "sha256 Fingerprint=" + strings.Join(pairs, ":")

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)

	tests := []struct {
		name       string
		data       string
		wantDenied bool
		wantErr    string
	}{
		{name: "empty file", data: ""},
		{name: "plain hex", data: fp + "\n", wantDenied: true},
		{name: "openssl -fingerprint output", data: opensslFP + "\n", wantDenied: true},
		{
			name:       "comments and blank lines",
			data:       "# revoked 2026-11-23: acme offboarded\n\n  " + fp + "  # acme\n",
			wantDenied: true,
		},
		{name: "not hex", data: "not-a-fingerprint\n", wantErr: "line 1"},
		{name: "SHA-1 length", data: "\n" + fp[:40] + "\n", wantErr: "line 2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			denyFile := writeTestFile(t, t.TempDir(), "denied.txt", tt.data)

			ts, err := identity.NewTrustStore(rootsFile, denyFile, testr.New(t))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)

			err = ts.VerifyConnection(tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{acmeChain}})
			if tt.wantDenied {
				require.ErrorContains(t, err, "denied intermediate")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfigForClient(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")

	rootsFile := filepath.Join(t.TempDir(), "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	ts, err := identity.NewTrustStore(rootsFile, "", testr.New(t))
	require.NoError(t, err)

	base := &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert}

	cfg, err := ts.ConfigForClient(base)(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	require.True(t, cfg.ClientCAs.Equal(identitytest.Pool(root)), "should apply the loaded roots")
	require.Equal(t, base.MinVersion, cfg.MinVersion)
	require.Equal(t, base.ClientAuth, cfg.ClientAuth)
	require.Nil(t, base.ClientCAs, "base config must not be modified")
}

func TestRun(t *testing.T) {
	t.Parallel()

	// Each case runs in its own synctest bubble, so Run's ticker uses a fake
	// clock and h.tick() returns only once the reload it triggered is done.

	t.Run("unchanged files are quiet", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			h.tick(3)

			require.Zero(t, h.logs.count(""))
		})
	})

	t.Run("a rotated root is applied and logged", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			newRoot := identitytest.NewRoot(t, "new root")
			identitytest.WriteCAs(t, h.rootsFile, h.root, newRoot)
			h.tick(1)

			require.True(t, clientCAs(t, h.ts).Equal(identitytest.Pool(h.root, newRoot)))
			require.Equal(t, 1, h.logs.count("reloaded root CAs"))
		})
	})

	t.Run("a corrupt root bundle keeps the previous roots", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.rootsFile), "roots.pem", "corrupted")
			h.tick(1)

			require.Equal(t, 1, h.logs.count("no PEM certificates found"))
			require.True(t, clientCAs(t, h.ts).Equal(identitytest.Pool(h.root)))
		})
	})

	t.Run("a persistent failure is logged once", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.rootsFile), "roots.pem", "corrupted")
			h.tick(5)

			require.Equal(t, 1, h.logs.count("no PEM certificates found"))
		})
	})

	t.Run("a different failure is logged", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.rootsFile), "roots.pem", "corrupted")
			h.tick(1)
			require.NoError(t, os.Remove(h.rootsFile))
			h.tick(1)

			require.Equal(t, 1, h.logs.count("no PEM certificates found"))
			require.Equal(t, 1, h.logs.count("reading root CAs"))
		})
	})

	t.Run("restoring the last good roots logs recovery", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.rootsFile), "roots.pem", "corrupted")
			h.tick(1)
			identitytest.WriteCAs(t, h.rootsFile, h.root)
			h.tick(1)

			require.Equal(t, 1, h.logs.count("root CAs is valid again"))
			require.Zero(t, h.logs.count("reloaded root CAs"), "unchanged roots shouldn't log a reload")
		})
	})

	t.Run("the denylist reloads while the root bundle is broken", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.rootsFile), "roots.pem", "corrupted")
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", identitytest.Fingerprint(h.acme.Cert)+"\n")
			h.tick(1)

			require.ErrorContains(t, h.ts.VerifyConnection(h.acmeConn), "denied intermediate")
			require.Equal(t, 1, h.logs.count("reloaded intermediate denylist"))
		})
	})

	t.Run("a corrupt denylist keeps the previous denylist", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", identitytest.Fingerprint(h.acme.Cert)+"\n")
			h.tick(1)
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", "not a fingerprint\n")
			h.tick(1)

			require.Equal(t, 1, h.logs.count("parsing intermediate denylist"))
			require.ErrorContains(t, h.ts.VerifyConnection(h.acmeConn), "denied intermediate")
		})
	})

	t.Run("recovering with a change logs the change", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", "not a fingerprint\n")
			h.tick(1)
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", identitytest.Fingerprint(h.acme.Cert)+"\n")
			h.tick(1)

			require.ErrorContains(t, h.ts.VerifyConnection(h.acmeConn), "denied intermediate")
			require.Equal(t, 1, h.logs.count("reloaded intermediate denylist"))
			require.Zero(t, h.logs.count("intermediate denylist is valid again"))
		})
	})

	t.Run("stops when the context is canceled", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := newRunHarness(t)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				h.ts.Run(ctx, reloadInterval)
			}()

			cancel()
			synctest.Wait()

			select {
			case <-done:
			default:
				require.FailNow(t, "Run should return once ctx is canceled")
			}
		})
	})
}

func (r *logRecorder) logger() logr.Logger {
	return funcr.New(func(_, args string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, args)
	}, funcr.Options{})
}

// count returns how many lines contain substr.
func (r *logRecorder) count(substr string) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := 0
	for _, l := range r.lines {
		if strings.Contains(l, substr) {
			n++
		}
	}
	return n
}

// tick advances the fake clock by n reload intervals, waiting after each for
// Run to finish the reload it triggered.
func (h *runHarness) tick(n int) {
	for range n {
		time.Sleep(reloadInterval)
		synctest.Wait()
	}
}

// peerWithChains returns a context for an RPC whose TLS handshake verified
// chains.
func peerWithChains(ctx context.Context, chains ...[]*x509.Certificate) context.Context {
	return peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: chains},
	}})
}

func writeTestFile(t *testing.T, dir, name, contents string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

// clientCAs returns the root CAs ts currently applies to handshakes.
func clientCAs(t *testing.T, ts *identity.TrustStore) *x509.CertPool {
	t.Helper()

	cfg, err := ts.ConfigForClient(&tls.Config{})(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	return cfg.ClientCAs
}

// newRunHarness writes a roots file (root) and an empty denylist, and builds a
// TrustStore over them that logs to h.logs. It must be called in a synctest
// bubble.
func newRunHarness(t *testing.T) *runHarness {
	t.Helper()

	h := &runHarness{root: identitytest.NewRoot(t, "root")}
	h.acme = h.root.NewIntermediate(t, "acme", identitytest.AccountURI("acmeco"))
	h.acmeConn = tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{
		{h.acme.IssueServiceAccount(t, "svc").Leaf, h.acme.Cert, h.root.Cert},
	}}

	dir := t.TempDir()
	h.rootsFile = filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, h.rootsFile, h.root)
	h.denyFile = writeTestFile(t, dir, "denied.txt", "")

	ts, err := identity.NewTrustStore(h.rootsFile, h.denyFile, h.logs.logger())
	require.NoError(t, err)
	h.ts = ts
	return h
}

// startRun is newRunHarness plus Run, which stops when the bubble's test
// context is canceled at the end of the test.
func startRun(t *testing.T) *runHarness {
	t.Helper()

	h := newRunHarness(t)
	go h.ts.Run(t.Context(), reloadInterval)
	synctest.Wait()
	return h
}
