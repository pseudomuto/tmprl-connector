package servertest

import (
	"context"
	"net/http"
	"testing"

	"google.golang.org/grpc/metadata"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// Audience is the audience Source registers for every issuer.
const Audience = "tmprl-connector"

// Issuers is a platform issuer and an issuer for the "acmeco" account.
type Issuers struct {
	Platform, Acme *identitytest.Issuer
}

// NewIssuers starts both issuers. The platform issuer's global admins need
// groups tmprl-platform-admins, and acmeco's account admins need groups
// tmprl-owners.
func NewIssuers(t testing.TB) *Issuers {
	t.Helper()

	return &Issuers{Platform: identitytest.NewIssuer(t), Acme: identitytest.NewIssuer(t)}
}

// TokenContext returns a context that sends token as a bearer token.
func TokenContext(t testing.TB, token string) context.Context {
	t.Helper()

	return metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+token)
}

// Source returns an issuer source registering both issuers: the platform
// issuer for identity.PlatformAccountID, where users in the
// tmprl-platform-admins group are admins (so global admins), and the other
// for "acmeco", where users in the tmprl-owners group are admins.
func (e *Issuers) Source() *identitytest.StaticIssuerSource {
	return identitytest.NewStaticIssuerSource(
		identity.IssuerRegistration{
			Issuer:           e.Platform.URL,
			Audience:         Audience,
			AccountID:        identity.PlatformAccountID,
			RequireRoleClaim: true,
			RoleClaims: []identity.RoleClaim{
				{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin},
			},
		},
		identity.IssuerRegistration{
			Issuer:     e.Acme.URL,
			Audience:   Audience,
			AccountID:  "acmeco",
			RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin}},
		},
	)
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
