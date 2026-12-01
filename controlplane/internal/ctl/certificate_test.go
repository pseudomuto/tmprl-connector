package ctl_test

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// issuer returns a fake IssueCertificate that signs the request's CSR public
// key with an issuing CA, answering with the leaf then the CA, as PEM.
func issuer(t *testing.T) (fn func(*sitesv1.IssueCertificateRequest) (*sitesv1.IssueCertificateResponse, error), notAfter time.Time) {
	t.Helper()

	ca := identitytest.NewRoot(t, "ctl test root").NewIssuingCA(t, "ctl test issuing CA")
	notAfter = time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)

	return func(req *sitesv1.IssueCertificateRequest) (*sitesv1.IssueCertificateResponse, error) {
		block, _ := pem.Decode(req.GetCsr())
		require.NotNil(t, block, "the CSR isn't PEM")
		require.Equal(t, "CERTIFICATE REQUEST", block.Type)
		csr, err := x509.ParseCertificateRequest(block.Bytes)
		require.NoError(t, err)
		require.NoError(t, csr.CheckSignature())

		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      pkix.Name{CommonName: req.GetSiteId()},
			NotBefore:    time.Now().Add(-time.Minute),
			NotAfter:     notAfter,
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, csr.PublicKey, ca.Key)
		require.NoError(t, err)

		chain := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})...)

		return sitesv1.IssueCertificateResponse_builder{
			Certificate: sitesv1.Certificate_builder{Chain: chain, NotAfter: timestamppb.New(notAfter)}.Build(),
		}.Build(), nil
	}, notAfter
}

func readChain(t *testing.T, path string) []*x509.Certificate {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var certs []*x509.Certificate
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		require.Equal(t, "CERTIFICATE", block.Type)
		c, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		certs = append(certs, c)
	}
	return certs
}

func TestIssueCertificate(t *testing.T) {
	t.Parallel()

	t.Run("a generated key signs a CSR and both files are written", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		fn, notAfter := issuer(t)
		h.Sites.Issue.RespondWith(fn)
		dir := t.TempDir()

		out, _, err := h.run("sites", "issue-certificate", "berlin", "--out-dir", dir)
		require.NoError(t, err)

		certPath, keyPath := filepath.Join(dir, "site.pem"), filepath.Join(dir, "site-key.pem")
		require.Contains(t, out, notAfter.Format(time.RFC3339))
		require.Contains(t, out, certPath)
		require.Contains(t, out, keyPath)

		reqs := h.Sites.Issue.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "berlin", reqs[0].GetSiteId())

		chain := readChain(t, certPath)
		require.Len(t, chain, 2)
		require.Equal(t, "berlin", chain[0].Subject.CommonName)
		require.True(t, chain[1].IsCA)

		info, err := os.Stat(keyPath)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		keyPEM, err := os.ReadFile(keyPath)
		require.NoError(t, err)
		block, _ := pem.Decode(keyPEM)
		require.NotNil(t, block)
		require.Equal(t, "PRIVATE KEY", block.Type)
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		require.NoError(t, err)
		key, ok := parsed.(*ecdsa.PrivateKey)
		require.True(t, ok, "the key isn't ECDSA")
		require.Equal(t, "P-256", key.Curve.Params().Name)
		require.True(t, key.PublicKey.Equal(chain[0].PublicKey))
	})

	t.Run("--csr sends that CSR and writes only the certificate", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		fn, _ := issuer(t)
		h.Sites.Issue.RespondWith(fn)
		dir := t.TempDir()

		key := identitytest.NewRoot(t, "unused").Key
		der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
		require.NoError(t, err)
		csrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
		csrPath := filepath.Join(t.TempDir(), "site.csr")
		require.NoError(t, os.WriteFile(csrPath, csrPEM, 0o600))

		_, _, err = h.run("sites", "issue-certificate", "berlin", "--out-dir", dir, "--csr", csrPath)
		require.NoError(t, err)

		require.Equal(t, csrPEM, h.Sites.Issue.Requests()[0].GetCsr())
		require.True(t, key.PublicKey.Equal(readChain(t, filepath.Join(dir, "site.pem"))[0].PublicKey))
		require.NoFileExists(t, filepath.Join(dir, "site-key.pem"))
	})

	t.Run("a file that isn't a PEM CSR fails before the RPC", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		dir := t.TempDir()
		csrPath := filepath.Join(dir, "bad.csr")
		require.NoError(t, os.WriteFile(csrPath, []byte("not pem"), 0o600))

		_, _, err := h.run("sites", "issue-certificate", "berlin", "--out-dir", dir, "--csr", csrPath)
		require.ErrorContains(t, err, "CERTIFICATE REQUEST")
		require.Empty(t, h.Sites.Issue.Requests())
	})

	for _, name := range []string{"site.pem", "site-key.pem"} {
		t.Run("an existing "+name+" without --force fails before the RPC", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))

			_, _, err := h.run("sites", "issue-certificate", "berlin", "--out-dir", dir)
			require.ErrorContains(t, err, "--force")
			require.ErrorContains(t, err, path)
			require.Empty(t, h.Sites.Issue.Requests())

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, "old", string(data))
		})
	}

	t.Run("--force replaces existing files", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		fn, _ := issuer(t)
		h.Sites.Issue.RespondWith(fn)
		dir := t.TempDir()
		for _, name := range []string{"site.pem", "site-key.pem"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o644))
		}

		_, _, err := h.run("sites", "issue-certificate", "berlin", "--out-dir", dir, "--force")
		require.NoError(t, err)
		require.Len(t, readChain(t, filepath.Join(dir, "site.pem")), 2)

		info, err := os.Stat(filepath.Join(dir, "site-key.pem"))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("an RPC error writes nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Issue.Fail(codes.NotFound, "no such site")
		dir := t.TempDir()

		_, _, err := h.run("sites", "issue-certificate", "berlin", "--out-dir", dir)
		require.ErrorContains(t, err, "no such site")
		require.NoFileExists(t, filepath.Join(dir, "site.pem"))
		require.NoFileExists(t, filepath.Join(dir, "site-key.pem"))
	})

	t.Run("a garbage chain writes nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Issue.RespondWith(func(*sitesv1.IssueCertificateRequest) (*sitesv1.IssueCertificateResponse, error) {
			return sitesv1.IssueCertificateResponse_builder{
				Certificate: sitesv1.Certificate_builder{Chain: []byte("not a chain")}.Build(),
			}.Build(), nil
		})
		dir := t.TempDir()

		_, _, err := h.run("sites", "issue-certificate", "berlin", "--out-dir", dir)
		require.ErrorContains(t, err, "nothing was written")
		require.Empty(t, dirEntries(t, dir))
	})

	t.Run("a leaf that doesn't match the key writes nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		fn, _ := issuer(t)
		h.Sites.Issue.RespondWith(func(req *sitesv1.IssueCertificateRequest) (*sitesv1.IssueCertificateResponse, error) {
			// Sign another key's CSR, so the leaf isn't for the generated key.
			der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{},
				identitytest.NewRoot(t, "other").Key)
			require.NoError(t, err)
			return fn(sitesv1.IssueCertificateRequest_builder{
				SiteId: new(req.GetSiteId()),
				Csr:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}),
			}.Build())
		})
		dir := t.TempDir()

		_, _, err := h.run("sites", "issue-certificate", "berlin", "--out-dir", dir)
		require.ErrorContains(t, err, "isn't for the generated key")
		require.Empty(t, dirEntries(t, dir))
	})

	t.Run("a failure replacing a file leaves the old files and no temp files", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		fn, _ := issuer(t)
		h.Sites.Issue.RespondWith(fn)
		dir := t.TempDir()

		// A non-empty directory can't be replaced by a rename, so the
		// certificate fails to land after both files were staged.
		certPath, keyPath := filepath.Join(dir, "site.pem"), filepath.Join(dir, "site-key.pem")
		require.NoError(t, os.Mkdir(certPath, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(certPath, "keep"), nil, 0o600))
		require.NoError(t, os.WriteFile(keyPath, []byte("old key"), 0o600))

		_, _, err := h.run("sites", "issue-certificate", "berlin", "--out-dir", dir, "--force")
		require.Error(t, err)

		data, err := os.ReadFile(keyPath)
		require.NoError(t, err)
		require.Equal(t, "old key", string(data))
		require.ElementsMatch(t, []string{"site.pem", "site-key.pem"}, dirEntries(t, dir))
	})

	t.Run("without a site ID fails before the RPC", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("sites", "issue-certificate")
		require.ErrorContains(t, err, "site ID")
		require.Empty(t, h.Sites.Issue.Requests())
	})
}

// dirEntries returns the names in dir.
func dirEntries(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}
