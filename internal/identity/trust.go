package identity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
)

const (
	// DefaultTrustReloadInterval is how often the root CA bundle and denylist
	// are re-read.
	DefaultTrustReloadInterval = 10 * time.Second

	tmprlURIScheme        = "tmprl"
	accountURIHost        = "accounts"
	serviceAccountURIHost = "service-accounts"

	// Denylist identity entry keywords.
	denyAccountKeyword        = "account"
	denyServiceAccountKeyword = "service-account"
)

type (
	// TrustStore holds the client trust configuration (root CAs and the
	// denylist) and reloads it from disk.
	//
	// Client certificates must chain leaf -> issuing CA -> root. We hold every
	// key, so the leaf carries the identity: its account in a
	// tmprl://accounts/<account-id> URI SAN and its service account in a
	// tmprl://service-accounts/<name> URI SAN. Intermediates carry none.
	//
	// The denylist revokes by certificate fingerprint (a leaf or an issuing
	// CA), by account, or by service account. Identity entries matter because
	// service accounts renew their own certificates: denying only a stolen
	// leaf's fingerprint wouldn't stop the certificates it renews into.
	//
	// The root bundle and denylist reload independently, each keeping its own
	// last good version, so a broken root bundle can't block a revocation and a
	// broken denylist can't block a root rotation.
	TrustStore struct {
		rootsFile string
		denyFile  string // optional
		logger    logr.Logger

		roots  atomic.Pointer[rootsSnapshot]
		denied atomic.Pointer[denySnapshot]

		// Last reload error per file, so a persistent failure is logged once
		// rather than every interval. Only touched by Run.
		rootsErr string
		denyErr  string
	}

	// CertificateRejectedError is the error VerifyConnection returns when it
	// rejects a client certificate: an identity it can't derive, or one the
	// denylist blocks. It mirrors tls.CertificateVerificationError, which
	// covers failures in the standard chain verification that runs first, so
	// a caller can describe either kind of rejection.
	CertificateRejectedError struct {
		// Leaf is the client's certificate, when one was presented.
		Leaf *x509.Certificate

		// Err says why it was rejected.
		Err error
	}

	rootsSnapshot struct {
		pool *x509.CertPool
		raw  []byte // file contents, to detect changes
	}

	denySnapshot struct {
		fingerprints    map[string]struct{} // lowercase hex SHA-256 fingerprints of any cert in a chain
		accounts        map[string]struct{} // account IDs
		serviceAccounts map[string]struct{} // "<account-id>/<name>"
		raw             []byte              // file contents, to detect changes
	}
)

// NewTrustStore loads both trust files. Unlike later reloads, any error here is
// fatal: there's no previous version to fall back to.
func NewTrustStore(rootsFile, denyFile string, logger logr.Logger) (*TrustStore, error) {
	ts := &TrustStore{rootsFile: rootsFile, denyFile: denyFile, logger: logger}
	if _, err := ts.reloadRoots(); err != nil {
		return nil, err
	}

	if _, err := ts.reloadDenylist(); err != nil {
		return nil, err
	}

	return ts, nil
}

// Error describes why the certificate was rejected.
func (e *CertificateRejectedError) Error() string {
	return "client certificate rejected: " + e.Err.Error()
}

// Unwrap returns the reason, for errors.Is and errors.As.
func (e *CertificateRejectedError) Unwrap() error {
	return e.Err
}

// Run reloads the trust files every interval until ctx is canceled.
func (ts *TrustStore) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ts.rootsErr = ts.logReload("root CAs", ts.rootsErr, ts.reloadRoots)
			ts.denyErr = ts.logReload("denylist", ts.denyErr, ts.reloadDenylist)
		}
	}
}

// ConfigForClient returns a GetConfigForClient hook that applies the current
// root CAs to each handshake.
func (ts *TrustStore) ConfigForClient(base *tls.Config) func(*tls.ClientHelloInfo) (*tls.Config, error) {
	return func(*tls.ClientHelloInfo) (*tls.Config, error) {
		cfg := base.Clone()
		cfg.ClientCAs = ts.roots.Load().pool
		return cfg, nil
	}
}

// VerifyConnection enforces the chain shape, identity, and denylist after the
// standard chain verification.
//
// A connection with no client certificate passes: whether one is required is
// the tls.Config's ClientAuth decision (RequireAndVerifyClientCert when only
// mTLS is accepted, VerifyClientCertIfGiven when bearer tokens are too), and
// such a caller still has to authenticate per RPC. If there's any sign of a
// certificate (peer certificates or verified chains), every check here runs.
func (ts *TrustStore) VerifyConnection(cs tls.ConnectionState) error {
	if len(cs.PeerCertificates) == 0 && len(cs.VerifiedChains) == 0 {
		return nil
	}

	if err := ts.verifyConnection(cs); err != nil {
		rejected := &CertificateRejectedError{Err: err}
		switch {
		case len(cs.PeerCertificates) > 0:
			rejected.Leaf = cs.PeerCertificates[0]
		case len(cs.VerifiedChains) > 0 && len(cs.VerifiedChains[0]) > 0:
			rejected.Leaf = cs.VerifiedChains[0][0]
		}
		return rejected
	}
	return nil
}

func (ts *TrustStore) verifyConnection(cs tls.ConnectionState) error {
	tenant, err := tenantFromChains(cs.VerifiedChains)
	if err != nil {
		return err
	}
	return ts.denied.Load().checkChains(tenant, cs.VerifiedChains)
}

// verifyClientChain gives a client chain presented outside a TLS handshake
// (a service account assertion's x5c) the checks a TLS client chain gets:
// verification against the current roots for client auth, the chain shape and
// identity rules, and the denylist. issuing is the only intermediate
// considered. It reads the current roots and denylist on every call, so a
// reload applies to the next request.
func (ts *TrustStore) verifyClientChain(leaf, issuing *x509.Certificate, now time.Time) (Tenant, error) {
	intermediates := x509.NewCertPool()
	intermediates.AddCert(issuing)

	chains, err := leaf.Verify(x509.VerifyOptions{
		Roots:         ts.roots.Load().pool,
		Intermediates: intermediates,
		CurrentTime:   now,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return Tenant{}, fmt.Errorf("verifying client certificate chain: %w", err)
	}

	tenant, err := tenantFromChains(chains)
	if err != nil {
		return Tenant{}, err
	}
	if err := ts.denied.Load().checkChains(tenant, chains); err != nil {
		return Tenant{}, err
	}
	return tenant, nil
}

// IsDenied reports whether the denylist blocks the named service account,
// either directly or through its account. Issuance uses it to refuse
// certificates for revoked identities.
func (ts *TrustStore) IsDenied(accountID, name string) bool {
	return ts.denied.Load().checkIdentity(accountID, name) != nil
}

// reloadRoots re-reads the root CA bundle and swaps it in if it parses. It
// reports whether it changed. On error the previous bundle stays in place.
func (ts *TrustStore) reloadRoots() (bool, error) {
	raw, err := os.ReadFile(ts.rootsFile)
	if err != nil {
		return false, fmt.Errorf("reading root CAs: %w", err)
	}
	if prev := ts.roots.Load(); prev != nil && bytes.Equal(prev.raw, raw) {
		return false, nil
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		return false, fmt.Errorf("no PEM certificates found in %s", ts.rootsFile)
	}

	ts.roots.Store(&rootsSnapshot{pool: pool, raw: raw})
	return true, nil
}

// reloadDenylist re-reads the denylist and swaps it in if it parses. It reports whether it changed. On error the previous denylist stays
// in place. With no denylist file configured, nothing is denied.
func (ts *TrustStore) reloadDenylist() (bool, error) {
	var raw []byte
	if ts.denyFile != "" {
		var err error
		if raw, err = os.ReadFile(ts.denyFile); err != nil {
			return false, fmt.Errorf("reading denylist: %w", err)
		}
	}
	if prev := ts.denied.Load(); prev != nil && bytes.Equal(prev.raw, raw) {
		return false, nil
	}

	snap, err := parseDenylist(raw)
	if err != nil {
		return false, fmt.Errorf("parsing denylist %s: %w", ts.denyFile, err)
	}

	snap.raw = raw
	ts.denied.Store(snap)
	return true, nil
}

// logReload runs reload and logs the outcome: changes, a new error (once, not
// every interval while it persists), and recovery from an earlier error. It
// returns the current error message, or "" if the reload succeeded.
func (ts *TrustStore) logReload(what, prevErr string, reload func() (bool, error)) string {
	changed, err := reload()
	if err != nil {
		if err.Error() != prevErr {
			ts.logger.Error(err, "reloading "+what+" failed; still using the previous version")
		}
		return err.Error()
	}

	switch {
	case changed:
		ts.logger.Info("reloaded " + what)
	case prevErr != "":
		ts.logger.Info(what + " is valid again")
	}
	return ""
}

// checkChains returns an error if any certificate in chains is denied by
// fingerprint, or if t's service account or account is denied.
func (d *denySnapshot) checkChains(t Tenant, chains [][]*x509.Certificate) error {
	for _, chain := range chains {
		for _, cert := range chain {
			if fp := fingerprint(cert); contains(d.fingerprints, fp) {
				return fmt.Errorf("client certificate chain includes denied certificate %s (%q)", fp, cert.Subject.CommonName)
			}
		}
	}
	return d.checkIdentity(t.AccountID, t.Principal.Name)
}

// checkIdentity returns an error if the service account, or its whole
// account, is denied.
func (d *denySnapshot) checkIdentity(accountID, name string) error {
	if contains(d.accounts, accountID) {
		return fmt.Errorf("account %q is denied", accountID)
	}
	if id := accountID + "/" + name; contains(d.serviceAccounts, id) {
		return fmt.Errorf("service account %q is denied", id)
	}
	return nil
}

// tenantFromChains derives the client's tenant from its verified chains. Every
// chain must be exactly leaf -> issuing CA -> root, and no intermediate may
// carry identity. The identity comes from the leaf, which every verified chain
// shares, and the principal is always a service account.
func tenantFromChains(chains [][]*x509.Certificate) (Tenant, error) {
	if len(chains) == 0 {
		return Tenant{}, errors.New("no verified client certificate chain")
	}

	for _, chain := range chains {
		if len(chain) != 3 {
			return Tenant{}, fmt.Errorf(
				"client certificate must be issued by an issuing CA (leaf -> issuing CA -> root), got a chain of %d",
				len(chain))
		}
		if err := checkNoIdentity(chain[1]); err != nil {
			return Tenant{}, err
		}
	}

	accountID, name, err := identityFromLeaf(chains[0][0])
	if err != nil {
		return Tenant{}, err
	}

	return Tenant{
		AccountID: accountID,
		Principal: Principal{Kind: PrincipalServiceAccount, Name: name},
	}, nil
}

// checkNoIdentity rejects an intermediate with any tmprl URI SAN. Only leaves
// carry identity, so an intermediate that claims an account or role was
// issued under an older model and fails loudly instead of being silently
// ignored.
func checkNoIdentity(cert *x509.Certificate) error {
	for _, u := range cert.URIs {
		if u.Scheme == tmprlURIScheme {
			return fmt.Errorf("intermediate %q has identity URI %q, but only leaves carry identity",
				cert.Subject.CommonName, u)
		}
	}
	return nil
}

// identityFromLeaf returns the account ID and service account name from a
// leaf's tmprl://accounts/<account-id> and tmprl://service-accounts/<name> URI
// SANs. Exactly one of each is required, and any other tmprl URI is rejected.
// Other schemes (e.g. SPIFFE IDs) are ignored.
func identityFromLeaf(cert *x509.Certificate) (string, string, error) {
	var accounts, names []string
	for _, u := range cert.URIs {
		if u.Scheme != tmprlURIScheme {
			continue
		}

		switch u.Hostname() {
		case accountURIHost:
			id, err := parseAccountURI(u)
			if err != nil {
				return "", "", fmt.Errorf("client certificate %q: %w", cert.Subject.CommonName, err)
			}
			accounts = append(accounts, id)
		case serviceAccountURIHost:
			name, err := parseServiceAccountURI(u)
			if err != nil {
				return "", "", fmt.Errorf("client certificate %q: %w", cert.Subject.CommonName, err)
			}
			names = append(names, name)
		default:
			return "", "", fmt.Errorf("client certificate %q has unexpected URI SAN %q", cert.Subject.CommonName, u)
		}
	}

	if len(accounts) != 1 {
		if len(accounts) == 0 {
			return "", "", fmt.Errorf("client certificate %q has no %s://%s/<account-id> URI SAN",
				cert.Subject.CommonName, tmprlURIScheme, accountURIHost)
		}
		return "", "", fmt.Errorf("client certificate %q has %d account URI SANs, want exactly 1",
			cert.Subject.CommonName, len(accounts))
	}
	if len(names) != 1 {
		if len(names) == 0 {
			return "", "", fmt.Errorf("client certificate %q has no %s://%s/<name> URI SAN",
				cert.Subject.CommonName, tmprlURIScheme, serviceAccountURIHost)
		}
		return "", "", fmt.Errorf("client certificate %q has %d service account URI SANs, want exactly 1",
			cert.Subject.CommonName, len(names))
	}

	return accounts[0], names[0], nil
}

func parseAccountURI(u *url.URL) (string, error) {
	id, ok := singleSegmentPath(u, accountURIHost)
	if !ok {
		return "", fmt.Errorf("malformed account URI %q, want %s://%s/<account-id>", u, tmprlURIScheme, accountURIHost)
	}
	if err := ValidateAccountID(id); err != nil {
		return "", fmt.Errorf("account URI %q: %w", u, err)
	}
	return id, nil
}

func parseServiceAccountURI(u *url.URL) (string, error) {
	name, ok := singleSegmentPath(u, serviceAccountURIHost)
	if !ok {
		return "", fmt.Errorf("malformed service account URI %q, want %s://%s/<name>",
			u, tmprlURIScheme, serviceAccountURIHost)
	}
	if err := ValidateServiceAccountName(name); err != nil {
		return "", fmt.Errorf("service account URI %q: %w", u, err)
	}
	return name, nil
}

// singleSegmentPath returns the one path segment of a tmprl://<host>/<segment>
// URI, and whether u has exactly that shape: the given host, no user info,
// port, query, or fragment, and a single non-empty segment.
func singleSegmentPath(u *url.URL, host string) (string, bool) {
	seg := strings.TrimPrefix(u.Path, "/")
	if u.Host != host || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		seg == "" || strings.Contains(seg, "/") {
		return "", false
	}
	return seg, true
}

// parseDenylist parses one entry per line. Blank lines and anything after '#'
// are skipped. An entry is one of:
//
//   - account <account-id>
//   - service-account <account-id>/<name>
//   - a SHA-256 certificate fingerprint. Colons, case, and a leading
//     "<label>=" are ignored, so `openssl x509 -noout -fingerprint -sha256`
//     output can be pasted as-is.
func parseDenylist(data []byte) (*denySnapshot, error) {
	d := &denySnapshot{
		fingerprints:    make(map[string]struct{}),
		accounts:        make(map[string]struct{}),
		serviceAccounts: make(map[string]struct{}),
	}

	for i, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}

		switch fields[0] {
		case denyAccountKeyword:
			if len(fields) != 2 {
				return nil, fmt.Errorf("line %d: want `account <account-id>`", i+1)
			}
			if err := ValidateAccountID(fields[1]); err != nil {
				return nil, fmt.Errorf("line %d: %w", i+1, err)
			}
			d.accounts[fields[1]] = struct{}{}
		case denyServiceAccountKeyword:
			accountID, name, ok := strings.Cut(fieldAt(fields, 1), "/")
			if len(fields) != 2 || !ok {
				return nil, fmt.Errorf("line %d: want `service-account <account-id>/<name>`", i+1)
			}
			if err := ValidateAccountID(accountID); err != nil {
				return nil, fmt.Errorf("line %d: %w", i+1, err)
			}
			if err := ValidateServiceAccountName(name); err != nil {
				return nil, fmt.Errorf("line %d: %w", i+1, err)
			}
			d.serviceAccounts[accountID+"/"+name] = struct{}{}
		default:
			fp, err := parseFingerprint(line)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", i+1, err)
			}
			d.fingerprints[fp] = struct{}{}
		}
	}

	return d, nil
}

// parseFingerprint normalizes a SHA-256 fingerprint to lowercase hex,
// dropping colons and a leading "<label>=".
func parseFingerprint(s string) (string, error) {
	if _, after, found := strings.Cut(s, "="); found {
		s = after
	}
	s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), ":", ""))

	if b, err := hex.DecodeString(s); err != nil || len(b) != sha256.Size {
		return "", fmt.Errorf("%q is not a SHA-256 fingerprint", s)
	}
	return s, nil
}

func fieldAt(fields []string, i int) string {
	if i < len(fields) {
		return fields[i]
	}
	return ""
}

func contains(set map[string]struct{}, key string) bool {
	_, ok := set[key]
	return ok
}

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}
