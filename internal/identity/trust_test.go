package identity

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity/pkitest"
)

func TestTenantFromChains(t *testing.T) {
	root := pkitest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", pkitest.OrgURI("acme-123"))
	globex := root.NewIntermediate(t, "globex", pkitest.OrgURI("globex"))
	acmeLeaf := acme.IssueClient(t, "svc").Leaf
	rootLeaf := root.IssueClient(t, "svc").Leaf

	intermediate := func(uris ...string) *x509.Certificate {
		return root.NewIntermediate(t, "test", uris...).Cert
	}
	chain := func(certs ...*x509.Certificate) []*x509.Certificate { return certs }

	tests := []struct {
		name    string
		chains  [][]*x509.Certificate
		wantOrg string
		wantErr string
	}{
		{
			name:    "org intermediate",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, acme.Cert, root.Cert)},
			wantOrg: "acme-123",
		},
		{
			name:    "extra non-org URI SANs are ignored",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("https://example.com", pkitest.OrgURI("acme")), root.Cert)},
			wantOrg: "acme",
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
			name:    "intermediate without org URI",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(), root.Cert)},
			wantErr: "has no tmprl://orgs/<org-id> URI SAN",
		},
		{
			name:    "intermediate with two org URIs",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate(pkitest.OrgURI("a"), pkitest.OrgURI("b")), root.Cert)},
			wantErr: "has 2 org URI SANs",
		},
		{
			name:    "org URI with nested path",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://orgs/acme/extra"), root.Cert)},
			wantErr: "malformed org URI",
		},
		{
			name:    "org URI with wrong host",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://users/acme"), root.Cert)},
			wantErr: "malformed org URI",
		},
		{
			name:    "org URI with empty org ID",
			chains:  [][]*x509.Certificate{chain(acmeLeaf, intermediate("tmprl://orgs/"), root.Cert)},
			wantErr: "malformed org URI",
		},
		{
			name: "chains disagree on org",
			chains: [][]*x509.Certificate{
				chain(acmeLeaf, acme.Cert, root.Cert),
				chain(acmeLeaf, globex.Cert, root.Cert),
			},
			wantErr: "multiple orgs",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tenant, err := tenantFromChains(tt.chains)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantOrg, tenant.OrgID)
		})
	}
}

func TestParseDenylist(t *testing.T) {
	const fp = "4c0a2dcaa6d6fdda061d61440a7ec216e6588af5a49d6c54f2415e4cf10df379"

	tests := []struct {
		name    string
		data    string
		want    []string
		wantErr string
	}{
		{name: "empty file", data: "", want: nil},
		{name: "plain hex", data: fp + "\n", want: []string{fp}},
		{
			name: "openssl -fingerprint output",
			data: "sha256 Fingerprint=4C:0A:2D:CA:A6:D6:FD:DA:06:1D:61:44:0A:7E:C2:16:E6:58:8A:F5:A4:9D:6C:54:F2:41:5E:4C:F1:0D:F3:79\n",
			want: []string{fp},
		},
		{
			name: "comments and blank lines",
			data: "# revoked 2026-11-23: acme offboarded\n\n  " + fp + "  # acme\n",
			want: []string{fp},
		},
		{name: "not hex", data: "not-a-fingerprint\n", wantErr: "line 1"},
		{name: "SHA-1 length", data: "\n" + fp[:40] + "\n", wantErr: "line 2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			denied, err := parseDenylist([]byte(tt.data))

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Len(t, denied, len(tt.want))
			for _, w := range tt.want {
				require.Contains(t, denied, w)
			}
		})
	}
}

func TestNewTrustStore(t *testing.T) {
	root := pkitest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", pkitest.OrgURI("acme"))

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	pkitest.WriteCAs(t, rootsFile, root)
	notPEM := writeTestFile(t, dir, "not-pem", "definitely not PEM")
	denyFile := writeTestFile(t, dir, "denied.txt", pkitest.Fingerprint(acme.Cert)+"\n")
	badDeny := writeTestFile(t, dir, "bad-denied.txt", "not a fingerprint\n")
	missing := filepath.Join(dir, "missing")

	tests := []struct {
		name       string
		rootsFile  string
		denyFile   string
		wantErr    string
		wantDenied []string
	}{
		{name: "roots only", rootsFile: rootsFile},
		{name: "roots and denylist", rootsFile: rootsFile, denyFile: denyFile, wantDenied: []string{pkitest.Fingerprint(acme.Cert)}},
		{name: "missing roots file", rootsFile: missing, wantErr: "reading root CAs"},
		{name: "roots file has no certificates", rootsFile: notPEM, wantErr: "no PEM certificates found"},
		{name: "missing denylist", rootsFile: rootsFile, denyFile: missing, wantErr: "reading intermediate denylist"},
		{name: "malformed denylist", rootsFile: rootsFile, denyFile: badDeny, wantErr: "parsing intermediate denylist"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts, err := NewTrustStore(tt.rootsFile, tt.denyFile, testr.New(t))
			if tt.wantErr != "" {
				require.Nil(t, ts)
				require.ErrorContains(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, ts.roots.Load().pool)
			require.Len(t, ts.denied.Load().fingerprints, len(tt.wantDenied))
			for _, fp := range tt.wantDenied {
				require.Contains(t, ts.denied.Load().fingerprints, fp)
			}
		})
	}
}

func writeTestFile(t *testing.T, dir, name, contents string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

func TestVerifyConnection(t *testing.T) {
	root := pkitest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", pkitest.OrgURI("acme"))
	acmeOld := root.NewIntermediate(t, "acme old", pkitest.OrgURI("acme"))
	globex := root.NewIntermediate(t, "globex", pkitest.OrgURI("globex"))
	acmeLeaf := acme.IssueClient(t, "svc").Leaf
	acmeOldLeaf := acmeOld.IssueClient(t, "svc").Leaf
	globexLeaf := globex.IssueClient(t, "svc").Leaf
	rootLeaf := root.IssueClient(t, "svc").Leaf

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	pkitest.WriteCAs(t, rootsFile, root)
	denyFile := writeTestFile(t, dir, "denied.txt", pkitest.Fingerprint(acmeOld.Cert)+"\n")
	ts, err := NewTrustStore(rootsFile, denyFile, testr.New(t))
	require.NoError(t, err)

	chain := func(certs ...*x509.Certificate) []*x509.Certificate { return certs }

	tests := []struct {
		name    string
		chains  [][]*x509.Certificate
		wantErr string
	}{
		{
			name:   "allowed intermediate",
			chains: [][]*x509.Certificate{chain(globexLeaf, globex.Cert, root.Cert)},
		},
		{
			name:   "allowed intermediate for same org as a denied one",
			chains: [][]*x509.Certificate{chain(acmeLeaf, acme.Cert, root.Cert)},
		},
		{
			name:    "denied intermediate",
			chains:  [][]*x509.Certificate{chain(acmeOldLeaf, acmeOld.Cert, root.Cert)},
			wantErr: "issued by denied intermediate " + pkitest.Fingerprint(acmeOld.Cert),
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
			err := ts.VerifyConnection(tls.ConnectionState{VerifiedChains: tt.chains})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfigForClient(t *testing.T) {
	root := pkitest.NewRoot(t, "root")
	newRoot := pkitest.NewRoot(t, "new root")

	rootsFile := filepath.Join(t.TempDir(), "roots.pem")
	pkitest.WriteCAs(t, rootsFile, root)
	ts, err := NewTrustStore(rootsFile, "", testr.New(t))
	require.NoError(t, err)

	base := &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert}
	hook := ts.ConfigForClient(base)

	cfg, err := hook(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	require.True(t, cfg.ClientCAs.Equal(pkitest.Pool(root)), "should use the loaded roots")
	require.Equal(t, base.MinVersion, cfg.MinVersion)
	require.Equal(t, base.ClientAuth, cfg.ClientAuth)

	pkitest.WriteCAs(t, rootsFile, root, newRoot)
	changed, err := ts.reloadRoots()
	require.NoError(t, err)
	require.True(t, changed)

	cfg, err = hook(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	require.True(t, cfg.ClientCAs.Equal(pkitest.Pool(root, newRoot)), "should use the reloaded roots")
	require.Nil(t, base.ClientCAs, "base config must not be modified")
}

func TestTrustStoreReload(t *testing.T) {
	root := pkitest.NewRoot(t, "root")
	acme := root.NewIntermediate(t, "acme", pkitest.OrgURI("acme"))
	acmeFP := pkitest.Fingerprint(acme.Cert)

	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	pkitest.WriteCAs(t, rootsFile, root)
	denyFile := writeTestFile(t, dir, "denied.txt", "")
	ts, err := NewTrustStore(rootsFile, denyFile, testr.New(t))
	require.NoError(t, err)

	t.Run("unchanged files report no change", func(t *testing.T) {
		changed, err := ts.reloadRoots()
		require.NoError(t, err)
		require.False(t, changed)

		changed, err = ts.reloadDenylist()
		require.NoError(t, err)
		require.False(t, changed)
	})

	t.Run("a corrupt root bundle keeps the previous roots", func(t *testing.T) {
		writeTestFile(t, dir, "roots.pem", "corrupted")

		changed, err := ts.reloadRoots()
		require.ErrorContains(t, err, "no PEM certificates found")
		require.False(t, changed)
		require.True(t, ts.roots.Load().pool.Equal(pkitest.Pool(root)))
	})

	t.Run("the denylist reloads while the root bundle is broken", func(t *testing.T) {
		writeTestFile(t, dir, "denied.txt", acmeFP+"\n")

		changed, err := ts.reloadDenylist()
		require.NoError(t, err)
		require.True(t, changed)
		require.Contains(t, ts.denied.Load().fingerprints, acmeFP)
	})

	t.Run("a corrupt denylist keeps the previous denylist", func(t *testing.T) {
		writeTestFile(t, dir, "denied.txt", "not a fingerprint\n")

		changed, err := ts.reloadDenylist()
		require.ErrorContains(t, err, "parsing intermediate denylist")
		require.False(t, changed)
		require.Contains(t, ts.denied.Load().fingerprints, acmeFP)
	})

	t.Run("without a denylist file nothing is denied", func(t *testing.T) {
		rootsFile := filepath.Join(t.TempDir(), "roots.pem")
		pkitest.WriteCAs(t, rootsFile, root)

		noDeny, err := NewTrustStore(rootsFile, "", testr.New(t))
		require.NoError(t, err)
		require.Empty(t, noDeny.denied.Load().fingerprints)

		changed, err := noDeny.reloadDenylist()
		require.NoError(t, err)
		require.False(t, changed)
	})
}

func TestLogReload(t *testing.T) {
	var logs []string
	ts := &TrustStore{logger: funcr.New(func(_, args string) { logs = append(logs, args) }, funcr.Options{})}

	steps := []struct {
		name     string
		changed  bool
		err      error
		prevErr  string
		wantErr  string
		wantLogs []string
	}{
		{name: "change is logged", changed: true, wantLogs: []string{"reloaded root CAs"}},
		{name: "no change is quiet"},
		{name: "new error is logged", err: errors.New("boom"), wantErr: "boom", wantLogs: []string{"still using the previous version", "boom"}},
		{name: "persistent error is logged once", err: errors.New("boom"), prevErr: "boom", wantErr: "boom"},
		{name: "different error is logged", err: errors.New("bang"), prevErr: "boom", wantErr: "bang", wantLogs: []string{"bang"}},
		{name: "recovery is logged", prevErr: "bang", wantLogs: []string{"root CAs is valid again"}},
		{name: "recovery with a change logs the change", changed: true, prevErr: "bang", wantLogs: []string{"reloaded root CAs"}},
	}

	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			logs = nil

			got := ts.logReload("root CAs", s.prevErr, func() (bool, error) { return s.changed, s.err })

			require.Equal(t, s.wantErr, got)
			if len(s.wantLogs) == 0 {
				require.Empty(t, logs)
				return
			}
			require.Len(t, logs, 1)
			for _, want := range s.wantLogs {
				require.Contains(t, logs[0], want)
			}
		})
	}
}

func TestRun(t *testing.T) {
	root := pkitest.NewRoot(t, "root")
	newRoot := pkitest.NewRoot(t, "new root")

	rootsFile := filepath.Join(t.TempDir(), "roots.pem")
	pkitest.WriteCAs(t, rootsFile, root)
	ts, err := NewTrustStore(rootsFile, "", testr.New(t))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ts.Run(ctx, 10*time.Millisecond)
	}()

	pkitest.WriteCAs(t, rootsFile, root, newRoot)
	require.Eventually(t, func() bool {
		return ts.roots.Load().pool.Equal(pkitest.Pool(root, newRoot))
	}, 2*time.Second, 10*time.Millisecond, "rotated roots should be picked up")

	cancel()
	require.Eventually(t, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, 2*time.Second, 10*time.Millisecond, "Run should return once ctx is canceled")
}
