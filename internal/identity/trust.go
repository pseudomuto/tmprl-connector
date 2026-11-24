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
	// DefaultTrustReloadInterval is how often the root CA bundle and
	// intermediate denylist are re-read.
	DefaultTrustReloadInterval = 10 * time.Second

	tmprlURIScheme        = "tmprl"
	accountURIHost        = "accounts"
	roleURIHost           = "roles"
	serviceAccountURIHost = "service-accounts"
)

type (
	// TrustStore holds the client trust configuration (root CAs and denied
	// intermediates) and reloads it from disk.
	//
	// Client certificates must chain leaf -> account intermediate -> root. The
	// intermediate is issued by us and carries the account's identity as a
	// tmprl://accounts/<account-id> URI SAN, so the account can't be spoofed by
	// whoever holds a leaf.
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

	rootsSnapshot struct {
		pool *x509.CertPool
		raw  []byte // file contents, to detect changes
	}

	denySnapshot struct {
		fingerprints map[string]struct{} // lowercase hex SHA-256 fingerprints of intermediates
		raw          []byte              // file contents, to detect changes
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
			ts.denyErr = ts.logReload("intermediate denylist", ts.denyErr, ts.reloadDenylist)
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

	if _, err := tenantFromChains(cs.VerifiedChains); err != nil {
		return err
	}

	denied := ts.denied.Load().fingerprints
	for _, chain := range cs.VerifiedChains {
		if fp := fingerprint(chain[1]); isDenied(denied, fp) {
			return fmt.Errorf("client certificate issued by denied intermediate %s", fp)
		}
	}
	return nil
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

// reloadDenylist re-reads the intermediate denylist and swaps it in if it
// parses. It reports whether it changed. On error the previous denylist stays
// in place. With no denylist file configured, nothing is denied.
func (ts *TrustStore) reloadDenylist() (bool, error) {
	var raw []byte
	if ts.denyFile != "" {
		var err error
		if raw, err = os.ReadFile(ts.denyFile); err != nil {
			return false, fmt.Errorf("reading intermediate denylist: %w", err)
		}
	}
	if prev := ts.denied.Load(); prev != nil && bytes.Equal(prev.raw, raw) {
		return false, nil
	}

	fingerprints, err := parseDenylist(raw)
	if err != nil {
		return false, fmt.Errorf("parsing intermediate denylist %s: %w", ts.denyFile, err)
	}

	ts.denied.Store(&denySnapshot{fingerprints: fingerprints, raw: raw})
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

func isDenied(denied map[string]struct{}, fp string) bool {
	_, ok := denied[fp]
	return ok
}

// tenantFromChains derives the client's tenant from its verified chains. Every
// chain must be exactly leaf -> account intermediate -> root, and all of them
// must agree on the account. The principal is always a service account, named
// by the leaf.
func tenantFromChains(chains [][]*x509.Certificate) (Tenant, error) {
	if len(chains) == 0 {
		return Tenant{}, errors.New("no verified client certificate chain")
	}

	var accountID string
	for _, chain := range chains {
		if len(chain) != 3 {
			return Tenant{}, fmt.Errorf(
				"client certificate must be issued by an account intermediate (leaf -> intermediate -> root), got a chain of %d",
				len(chain))
		}

		id, err := accountFromIntermediate(chain[1])
		if err != nil {
			return Tenant{}, err
		}
		if accountID != "" && id != accountID {
			return Tenant{}, fmt.Errorf("client certificate chains to multiple accounts (%q and %q)", accountID, id)
		}
		accountID = id
	}

	// Every verified chain starts at the peer's leaf, so it only needs
	// parsing once.
	name, err := serviceAccountFromLeaf(chains[0][0])
	if err != nil {
		return Tenant{}, err
	}

	return Tenant{
		AccountID: accountID,
		Principal: Principal{Kind: PrincipalServiceAccount, Name: name},
	}, nil
}

// accountFromIntermediate returns the account ID from an intermediate's
// tmprl://accounts/<account-id> URI SAN. Exactly one account URI is required.
//
// Role URIs are rejected rather than ignored: service accounts are never
// admins, so an intermediate that claims a role was issued under the old
// model and should fail loudly instead of silently losing its access.
func accountFromIntermediate(cert *x509.Certificate) (string, error) {
	var ids []string
	for _, u := range cert.URIs {
		if u.Scheme != tmprlURIScheme {
			continue
		}
		if u.Hostname() == roleURIHost {
			return "", fmt.Errorf(
				"intermediate %q has role URI %q, but certificates can't grant roles",
				cert.Subject.CommonName, u)
		}
		id, err := parseAccountURI(u)
		if err != nil {
			return "", fmt.Errorf("intermediate %q: %w", cert.Subject.CommonName, err)
		}
		ids = append(ids, id)
	}

	switch len(ids) {
	case 0:
		return "", fmt.Errorf("intermediate %q has no %s://%s/<account-id> URI SAN",
			cert.Subject.CommonName, tmprlURIScheme, accountURIHost)
	case 1:
		return ids[0], nil
	default:
		return "", fmt.Errorf("intermediate %q has %d account URI SANs, want exactly 1",
			cert.Subject.CommonName, len(ids))
	}
}

// serviceAccountFromLeaf returns the service account name from a leaf's
// tmprl://service-accounts/<name> URI SAN. Exactly one is required, and any
// other tmprl URI on the leaf is rejected so a leaf can't appear to claim an
// account or role. Other schemes (e.g. SPIFFE IDs) are ignored.
func serviceAccountFromLeaf(cert *x509.Certificate) (string, error) {
	var names []string
	for _, u := range cert.URIs {
		if u.Scheme != tmprlURIScheme {
			continue
		}
		if u.Hostname() != serviceAccountURIHost {
			return "", fmt.Errorf("client certificate %q has unexpected URI SAN %q", cert.Subject.CommonName, u)
		}
		name, err := parseServiceAccountURI(u)
		if err != nil {
			return "", fmt.Errorf("client certificate %q: %w", cert.Subject.CommonName, err)
		}
		names = append(names, name)
	}

	switch len(names) {
	case 0:
		return "", fmt.Errorf("client certificate %q has no %s://%s/<name> URI SAN",
			cert.Subject.CommonName, tmprlURIScheme, serviceAccountURIHost)
	case 1:
		return names[0], nil
	default:
		return "", fmt.Errorf("client certificate %q has %d service account URI SANs, want exactly 1",
			cert.Subject.CommonName, len(names))
	}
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

// parseDenylist parses one SHA-256 fingerprint per line. Colons, case, and a
// leading "<label>=" are ignored, so `openssl x509 -noout -fingerprint -sha256`
// output can be pasted as-is. Blank lines and anything after '#' are skipped.
func parseDenylist(data []byte) (map[string]struct{}, error) {
	denied := make(map[string]struct{})

	for i, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, "#")
		if _, after, found := strings.Cut(line, "="); found {
			line = after
		}
		line = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(line), ":", ""))
		if line == "" {
			continue
		}

		if b, err := hex.DecodeString(line); err != nil || len(b) != sha256.Size {
			return nil, fmt.Errorf("line %d: %q is not a SHA-256 fingerprint", i+1, line)
		}
		denied[line] = struct{}{}
	}

	return denied, nil
}

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}
