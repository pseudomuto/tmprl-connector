package identity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
)

const (
	// Denylist identity entry keywords.
	denyAccountKeyword        = "account"
	denyServiceAccountKeyword = "service-account"
)

type (
	// Denylist holds the revocation list and reloads it from disk.
	//
	// It revokes by certificate fingerprint (a leaf or an issuing CA), by
	// account, or by service account. Identity entries matter because service
	// accounts renew their own certificates: denying only a stolen leaf's
	// fingerprint wouldn't stop the certificates it renews into.
	//
	// A reload that fails keeps the last good version, so a broken edit can
	// never turn into "deny nothing". A TrustStore owns one for checking
	// client chains; a server that only issues certificates can use one on
	// its own.
	Denylist struct {
		file   string // optional; with none, nothing is denied
		logger logr.Logger

		snap atomic.Pointer[denySnapshot]

		// Last reload error, so a persistent failure is logged once rather
		// than every interval. Only touched by tick, which runs on one
		// goroutine (Run, or the owning TrustStore's Run).
		err string
	}

	denySnapshot struct {
		fingerprints    map[string]struct{} // lowercase hex SHA-256 fingerprints of any cert in a chain
		accounts        map[string]struct{} // account IDs
		serviceAccounts map[string]struct{} // "<account-id>/<name>"
		raw             []byte              // file contents, to detect changes
	}
)

// NewDenylist loads the denylist from file, or denies nothing when file is
// empty. Unlike later reloads, any error here is fatal: there's no previous
// version to fall back to.
func NewDenylist(file string, logger logr.Logger) (*Denylist, error) {
	d := &Denylist{file: file, logger: logger}
	if _, err := d.reload(); err != nil {
		return nil, err
	}
	return d, nil
}

// Run reloads the denylist every interval until ctx is canceled. Don't call
// it on a Denylist a TrustStore owns; TrustStore.Run reloads that one.
func (d *Denylist) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.tick()
		}
	}
}

// IsDenied reports whether the denylist blocks the named service account,
// either directly or through its account. Issuance uses it to refuse
// certificates for revoked identities.
func (d *Denylist) IsDenied(accountID, name string) bool {
	return d.current().checkIdentity(accountID, name) != nil
}

// tick reloads the denylist once and logs the outcome.
func (d *Denylist) tick() {
	d.err = logReload(d.logger, "denylist", d.err, d.reload)
}

func (d *Denylist) current() *denySnapshot {
	return d.snap.Load()
}

// reload re-reads the denylist and swaps it in if it parses. It reports
// whether it changed. On error the previous denylist stays in place. With no
// file configured, nothing is denied.
func (d *Denylist) reload() (bool, error) {
	var raw []byte
	if d.file != "" {
		var err error
		if raw, err = os.ReadFile(d.file); err != nil {
			return false, fmt.Errorf("reading denylist: %w", err)
		}
	}
	if prev := d.snap.Load(); prev != nil && bytes.Equal(prev.raw, raw) {
		return false, nil
	}

	snap, err := parseDenylist(raw)
	if err != nil {
		return false, fmt.Errorf("parsing denylist %s: %w", d.file, err)
	}

	snap.raw = raw
	d.snap.Store(snap)
	return true, nil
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
