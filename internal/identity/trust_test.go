package identity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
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
		issuing   *identitytest.CA
		acmeConn  tls.ConnectionState
		rootsFile string
		denyFile  string
	}
)

func TestTenantFromPeer(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	other := root.NewIssuingCA(t, "other issuing")
	acmeLeaf := issuing.IssueSite(t, "acme123", "svc").Leaf
	rootLeaf := root.IssueSite(t, "acme123", "svc").Leaf

	intermediate := func(uris ...string) *x509.Certificate {
		return root.NewIntermediate(t, "test", uris...).Cert
	}
	leaf := func(uris ...string) *x509.Certificate {
		return issuing.IssueClient(t, "test", uris...).Leaf
	}
	// withSite and withAccount complete a leaf's identity so a case can focus
	// on one URI.
	withSite := func(uris ...string) *x509.Certificate {
		return leaf(append(uris, identitytest.SiteURI("svc"))...)
	}
	withAccount := func(uris ...string) *x509.Certificate {
		return leaf(append(uris, identitytest.AccountURI("acmeco"))...)
	}
	chain := func(certs ...*x509.Certificate) []*x509.Certificate { return certs }

	tests := []struct {
		name    string
		chains  [][]*x509.Certificate
		want    identity.Tenant
		wantErr string
	}{
		{
			name:   "the leaf carries the account and site",
			chains: [][]*x509.Certificate{chain(acmeLeaf, issuing.Cert, root.Cert)},
			want: identity.Tenant{
				AccountID: "acme123",
				Principal: identity.Principal{Kind: identity.PrincipalSite, Name: "svc"},
			},
		},
		{
			name: "every chain through an issuing CA is accepted",
			chains: [][]*x509.Certificate{
				chain(acmeLeaf, issuing.Cert, root.Cert),
				chain(acmeLeaf, other.Cert, root.Cert),
			},
			want: identity.Tenant{
				AccountID: "acme123",
				Principal: identity.Principal{Kind: identity.PrincipalSite, Name: "svc"},
			},
		},
		{
			name: "non-tmprl URI SANs are ignored",
			chains: [][]*x509.Certificate{chain(
				withSite("spiffe://cluster/ns/sa/ctl", identitytest.AccountURI("acmeco")),
				intermediate("https://example.com"), root.Cert,
			)},
			want: identity.Tenant{
				AccountID: "acmeco",
				Principal: identity.Principal{Kind: identity.PrincipalSite, Name: "svc"},
			},
		},
		{
			name:    "an account URI on the intermediate",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(identitytest.AccountURI("acmeco")), root.Cert)},
			wantErr: `intermediate "test" has identity URI "tmprl://accounts/acmeco"`,
		},
		{
			name:    "a role URI on the intermediate",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://roles/admin"), root.Cert)},
			wantErr: `intermediate "test" has identity URI "tmprl://roles/admin"`,
		},
		{
			name:    "a role URI on the leaf",
			chains:  [][]*x509.Certificate{chain(withAccount(identitytest.SiteURI("svc"), "tmprl://roles/admin"), issuing.Cert, root.Cert)},
			wantErr: `unexpected URI SAN "tmprl://roles/admin"`,
		},
		{
			name:    "a leaf without an account URI",
			chains:  [][]*x509.Certificate{chain(withSite(), issuing.Cert, root.Cert)},
			wantErr: "has no tmprl://accounts/<account-id> URI SAN",
		},
		{
			name:    "a leaf with two account URIs",
			chains:  [][]*x509.Certificate{chain(withSite(identitytest.AccountURI("acmeco"), identitytest.AccountURI("globex")), issuing.Cert, root.Cert)},
			wantErr: "has 2 account URI SANs",
		},
		{
			name:    "a leaf without a site URI",
			chains:  [][]*x509.Certificate{chain(withAccount(), issuing.Cert, root.Cert)},
			wantErr: "has no tmprl://sites/<id> URI SAN",
		},
		{
			name:    "a leaf with two site URIs",
			chains:  [][]*x509.Certificate{chain(withAccount(identitytest.SiteURI("a"), identitytest.SiteURI("b")), issuing.Cert, root.Cert)},
			wantErr: "has 2 site URI SANs",
		},
		{
			name:    "an account URI with an invalid account ID",
			chains:  [][]*x509.Certificate{chain(withSite("tmprl://accounts/Acme-Co"), issuing.Cert, root.Cert)},
			wantErr: "invalid account ID",
		},
		{
			name:    "an account URI with a nested path",
			chains:  [][]*x509.Certificate{chain(withSite("tmprl://accounts/acme/extra"), issuing.Cert, root.Cert)},
			wantErr: "malformed account URI",
		},
		{
			name:    "an account URI with empty account ID",
			chains:  [][]*x509.Certificate{chain(withSite("tmprl://accounts/"), issuing.Cert, root.Cert)},
			wantErr: "malformed account URI",
		},
		{
			name:    "an account URI with a port",
			chains:  [][]*x509.Certificate{chain(withSite("tmprl://accounts:8443/acmeco"), issuing.Cert, root.Cert)},
			wantErr: "malformed account URI",
		},
		{
			name:    "a site URI with an invalid name",
			chains:  [][]*x509.Certificate{chain(withAccount(identitytest.SiteURI("Ctl_1")), issuing.Cert, root.Cert)},
			wantErr: "invalid site ID",
		},
		{
			name:    "a site URI with a nested path",
			chains:  [][]*x509.Certificate{chain(withAccount("tmprl://sites/ns/ctl"), issuing.Cert, root.Cert)},
			wantErr: "malformed site URI",
		},
		{
			name:    "a site URI with a query",
			chains:  [][]*x509.Certificate{chain(withAccount("tmprl://sites/ctl?x=1"), issuing.Cert, root.Cert)},
			wantErr: "malformed site URI",
		},
		{
			name:    "a site URI with user info",
			chains:  [][]*x509.Certificate{chain(withAccount("tmprl://u@sites/ctl"), issuing.Cert, root.Cert)},
			wantErr: "malformed site URI",
		},
		{
			name:    "the old service account URI is rejected",
			chains:  [][]*x509.Certificate{chain(withAccount("tmprl://service-accounts/svc"), issuing.Cert, root.Cert)},
			wantErr: `unexpected URI SAN "tmprl://service-accounts/svc"`,
		},
		{
			name:    "an unknown tmprl URI on the leaf",
			chains:  [][]*x509.Certificate{chain(withAccount(identitytest.SiteURI("svc"), "tmprl://users/ada"), issuing.Cert, root.Cert)},
			wantErr: `unexpected URI SAN "tmprl://users/ada"`,
		},
		{
			name:    "no chains",
			chains:  nil,
			wantErr: "no verified client certificate chain",
		},
		{
			name:    "a leaf issued by the root",
			chains:  [][]*x509.Certificate{chain(rootLeaf, root.Cert)},
			wantErr: "got a chain of 2",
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
	issuing := root.NewIssuingCA(t, "issuing")
	issuingOld := root.NewIssuingCA(t, "issuing old")
	acmeLeaf := issuing.IssueSite(t, "acmeco", "svc").Leaf
	stolenLeaf := issuing.IssueSite(t, "acmeco", "ci").Leaf
	oldLeaf := issuingOld.IssueSite(t, "acmeco", "svc").Leaf
	globexLeaf := issuing.IssueSite(t, "globex", "svc").Leaf
	revokedLeaf := issuing.IssueSite(t, "acmeco", "revoked").Leaf
	initechRevokedLeaf := issuing.IssueSite(t, "initech", "revoked").Leaf
	rootLeaf := root.IssueSite(t, "acmeco", "svc").Leaf

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	denyFile := writeTestFile(t, dir, "denied.txt", strings.Join([]string{
		identitytest.Fingerprint(issuingOld.Cert),
		identitytest.Fingerprint(stolenLeaf),
		"account globex",
		"site acmeco/revoked",
	}, "\n")+"\n")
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
			peer:    []*x509.Certificate{acmeLeaf},
			wantErr: "no verified client certificate chain",
		},
		{
			name:   "an allowed site",
			chains: [][]*x509.Certificate{chain(acmeLeaf, issuing.Cert, root.Cert)},
		},
		{
			name:    "a denied issuing CA",
			chains:  [][]*x509.Certificate{chain(oldLeaf, issuingOld.Cert, root.Cert)},
			wantErr: "denied certificate " + identitytest.Fingerprint(issuingOld.Cert),
		},
		{
			name: "any chain through a denied issuing CA",
			chains: [][]*x509.Certificate{
				chain(oldLeaf, issuing.Cert, root.Cert),
				chain(oldLeaf, issuingOld.Cert, root.Cert),
			},
			wantErr: "denied certificate",
		},
		{
			name:    "a denied leaf",
			chains:  [][]*x509.Certificate{chain(stolenLeaf, issuing.Cert, root.Cert)},
			wantErr: "denied certificate " + identitytest.Fingerprint(stolenLeaf),
		},
		{
			name:    "a denied account",
			chains:  [][]*x509.Certificate{chain(globexLeaf, issuing.Cert, root.Cert)},
			wantErr: `account "globex" is denied`,
		},
		{
			name:    "a denied site",
			chains:  [][]*x509.Certificate{chain(revokedLeaf, issuing.Cert, root.Cert)},
			wantErr: `site "acmeco/revoked" is denied`,
		},
		{
			name:   "the same site name in another account",
			chains: [][]*x509.Certificate{chain(initechRevokedLeaf, issuing.Cert, root.Cert)},
		},
		{
			name:    "verified chains without peer certificates are still checked",
			chains:  [][]*x509.Certificate{chain(revokedLeaf, issuing.Cert, root.Cert)},
			peer:    []*x509.Certificate{},
			wantErr: "is denied",
		},
		{
			name:    "a leaf issued by the root",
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

				rejected, ok := errors.AsType[*identity.CertificateRejectedError](err)
				require.True(t, ok, "want a *identity.CertificateRejectedError, got %T", err)
				if len(peerCerts) > 0 {
					require.Same(t, peerCerts[0], rejected.Leaf)
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestIsDenied(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	denyFile := writeTestFile(t, dir, "denied.txt", "account globex\nsite acmeco/revoked\n")
	ts, err := identity.NewTrustStore(rootsFile, denyFile, testr.New(t))
	require.NoError(t, err)

	tests := []struct {
		name    string
		account string
		sa      string
		want    bool
	}{
		{name: "an allowed site", account: "acmeco", sa: "svc"},
		{name: "a denied site", account: "acmeco", sa: "revoked", want: true},
		{name: "any site in a denied account", account: "globex", sa: "svc", want: true},
		{name: "a denied name in another account", account: "initech", sa: "revoked"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.want, ts.IsDenied(tt.account, tt.sa))
		})
	}
}

func TestNewTrustStore(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	acmeChain := []*x509.Certificate{issuing.IssueSite(t, "acmeco", "svc").Leaf, issuing.Cert, root.Cert}

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	identitytest.WriteCAs(t, rootsFile, root)
	notPEM := writeTestFile(t, dir, "not-pem", "definitely not PEM")
	denyFile := writeTestFile(t, dir, "denied.txt", identitytest.Fingerprint(issuing.Cert)+"\n")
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
		{name: "missing denylist", rootsFile: rootsFile, denyFile: missing, wantErr: "reading denylist"},
		{name: "malformed denylist", rootsFile: rootsFile, denyFile: badDeny, wantErr: "parsing denylist"},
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
				require.ErrorContains(t, err, "denied certificate")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDenylistFormats(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	acmeChain := []*x509.Certificate{issuing.IssueSite(t, "acmeco", "svc").Leaf, issuing.Cert, root.Cert}

	fp := identitytest.Fingerprint(issuing.Cert)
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
		wantDenied string
		wantErr    string
	}{
		{name: "empty file", data: ""},
		{name: "plain hex", data: fp + "\n", wantDenied: "denied certificate"},
		{name: "openssl -fingerprint output", data: opensslFP + "\n", wantDenied: "denied certificate"},
		{
			name:       "comments and blank lines",
			data:       "# revoked 2026-11-23: issuing CA rotated\n\n  " + fp + "  # issuing\n",
			wantDenied: "denied certificate",
		},
		{name: "an account", data: "account acmeco\n", wantDenied: `account "acmeco" is denied`},
		{name: "a site", data: "site acmeco/svc # leaked\n", wantDenied: `site "acmeco/svc" is denied`},
		{name: "another account's site", data: "site globex/svc\n"},
		{name: "not hex", data: "not-a-fingerprint\n", wantErr: "line 1"},
		{name: "SHA-1 length", data: "\n" + fp[:40] + "\n", wantErr: "line 2"},
		{name: "an invalid account ID", data: "account Acme-Co\n", wantErr: "invalid account ID"},
		{name: "an account entry with extra fields", data: "account acmeco extra\n", wantErr: "want `account <account-id>`"},
		{name: "the old service-account keyword", data: "service-account acmeco/svc\n", wantErr: "line 1"},
		{name: "a site without a name", data: "site acmeco\n", wantErr: "want `site <account-id>/<id>`"},
		{name: "a site with an invalid name", data: "site acmeco/Bad_Name\n", wantErr: "invalid site ID"},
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
			if tt.wantDenied != "" {
				require.ErrorContains(t, err, tt.wantDenied)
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
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", identitytest.Fingerprint(h.issuing.Cert)+"\n")
			h.tick(1)

			require.ErrorContains(t, h.ts.VerifyConnection(h.acmeConn), "denied certificate")
			require.Equal(t, 1, h.logs.count("reloaded denylist"))
		})
	})

	t.Run("a corrupt denylist keeps the previous denylist", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", identitytest.Fingerprint(h.issuing.Cert)+"\n")
			h.tick(1)
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", "not a fingerprint\n")
			h.tick(1)

			require.Equal(t, 1, h.logs.count("parsing denylist"))
			require.ErrorContains(t, h.ts.VerifyConnection(h.acmeConn), "denied certificate")
		})
	})

	t.Run("recovering with a change logs the change", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", "not a fingerprint\n")
			h.tick(1)
			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", identitytest.Fingerprint(h.issuing.Cert)+"\n")
			h.tick(1)

			require.ErrorContains(t, h.ts.VerifyConnection(h.acmeConn), "denied certificate")
			require.Equal(t, 1, h.logs.count("reloaded denylist"))
			require.Zero(t, h.logs.count("denylist is valid again"))
		})
	})

	t.Run("a reloaded denylist applies to the next assertion", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			v, err := identity.NewAssertionVerifier(h.ts, "aud")
			require.NoError(t, err)
			token := identitytest.SignAssertion(t, h.issuing.IssueSite(t, "acmeco", "svc"), "aud", nil, nil)
			_, err = v.Verify(token)
			require.NoError(t, err)

			writeTestFile(t, filepath.Dir(h.denyFile), "denied.txt", "account acmeco\n")
			h.tick(1)

			_, err = v.Verify(token)
			require.ErrorContains(t, err, `account "acmeco" is denied`)
		})
	})

	t.Run("a rotated root applies to the next assertion", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := startRun(t)
			v, err := identity.NewAssertionVerifier(h.ts, "aud")
			require.NoError(t, err)
			token := identitytest.SignAssertion(t, h.issuing.IssueSite(t, "acmeco", "svc"), "aud", nil, nil)
			_, err = v.Verify(token)
			require.NoError(t, err)

			identitytest.WriteCAs(t, h.rootsFile, identitytest.NewRoot(t, "new root"))
			h.tick(1)

			_, err = v.Verify(token)
			require.ErrorContains(t, err, "verifying client certificate chain")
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
	h.issuing = h.root.NewIssuingCA(t, "issuing")
	h.acmeConn = tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{
		{h.issuing.IssueSite(t, "acmeco", "svc").Leaf, h.issuing.Cert, h.root.Cert},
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

func TestSiteFromLeaf(t *testing.T) {
	t.Parallel()

	issuing := identitytest.NewRoot(t, "root").NewIssuingCA(t, "issuing")

	tests := []struct {
		name        string
		leaf        *x509.Certificate
		wantAccount string
		wantSite    string
		wantErr     string
	}{
		{
			name:        "a site's leaf",
			leaf:        issuing.IssueSite(t, "acmeco", "edge-1").Leaf,
			wantAccount: "acmeco",
			wantSite:    "edge-1",
		},
		{
			name:    "a leaf with only an account",
			leaf:    issuing.IssueClient(t, "edge-1", identitytest.AccountURI("acmeco")).Leaf,
			wantErr: "has no tmprl://sites/<id> URI SAN",
		},
		{
			name: "a leaf with the old service account SAN",
			leaf: issuing.IssueClient(t, "edge-1",
				identitytest.AccountURI("acmeco"), "tmprl://service-accounts/edge-1").Leaf,
			wantErr: `unexpected URI SAN "tmprl://service-accounts/edge-1"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			account, site, err := identity.SiteFromLeaf(tt.leaf)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantAccount, account)
			require.Equal(t, tt.wantSite, site)
		})
	}
}
