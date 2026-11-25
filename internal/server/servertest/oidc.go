package servertest

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"

	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// Audience is the audience the issuers file registers for every issuer.
const Audience = "tmprl-connector"

// Issuers is a platform issuer and an issuer for the "acmeco" account,
// registered in an issuers file.
type Issuers struct {
	Platform, Acme *identitytest.Issuer

	// File is the issuers file registering both.
	File string
}

// NewIssuers starts both issuers and writes the issuers file. The platform
// issuer's global admins need groups tmprl-platform-admins, and acmeco's
// account admins need groups tmprl-owners.
func NewIssuers(t testing.TB) *Issuers {
	t.Helper()

	e := &Issuers{Platform: identitytest.NewIssuer(t), Acme: identitytest.NewIssuer(t)}
	e.File = filepath.Join(t.TempDir(), "issuers.yaml")
	config := fmt.Sprintf(`platform:
  issuer: %[1]s
  audience: %[3]s
  requiredClaim: {name: groups, value: tmprl-platform-admins}
accounts:
  - issuer: %[2]s
    account: acmeco
    audience: %[3]s
    accountAdminClaim: {name: groups, value: tmprl-owners}
`, e.Platform.URL, e.Acme.URL, Audience)
	require.NoError(t, os.WriteFile(e.File, []byte(config), 0o600))

	return e
}

// TokenContext returns a context that sends token as a bearer token.
func TokenContext(t testing.TB, token string) context.Context {
	t.Helper()

	return metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+token)
}

// HTTPClient returns an HTTP client that trusts both issuers, for the server
// to fetch their discovery documents and keys.
func (e *Issuers) HTTPClient() *http.Client {
	return identitytest.HTTPClient(e.Platform, e.Acme)
}

// CAFile writes both issuers' TLS certificates to a PEM file and returns its
// path, for a server that loads its OIDC CAs from a file rather than taking
// HTTPClient.
func (e *Issuers) CAFile(t testing.TB) string {
	t.Helper()

	return identitytest.CAFile(t, e.Platform, e.Acme)
}

// AccountAdmin mints a token for an acmeco account admin.
func (e *Issuers) AccountAdmin(t testing.TB) string {
	t.Helper()

	return e.Acme.Mint(t, map[string]any{"aud": Audience, "sub": "owner", "groups": []string{"tmprl-owners"}})
}

// AccountUser mints a token for an acmeco user who isn't an account admin.
func (e *Issuers) AccountUser(t testing.TB) string {
	t.Helper()

	return e.Acme.Mint(t, map[string]any{"aud": Audience, "sub": "user"})
}

// GlobalAdmin mints a token for a global admin from the platform issuer.
func (e *Issuers) GlobalAdmin(t testing.TB) string {
	t.Helper()

	return e.Platform.Mint(t, map[string]any{"aud": Audience, "sub": "op", "groups": []string{"tmprl-platform-admins"}})
}
