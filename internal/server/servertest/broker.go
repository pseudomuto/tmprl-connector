package servertest

import (
	"context"
	"maps"
	"net/http"
	"testing"

	"google.golang.org/grpc/metadata"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

const (
	// AcmeAccountID is the account Broker's account tokens belong to.
	AcmeAccountID = "acmeco"

	// PlatformClientID and AcmeClientID are the broker clients Broker
	// registers for identity.PlatformAccountID and AcmeAccountID, the IDs
	// the control plane gives them in Dex.
	PlatformClientID = "acct-" + identity.PlatformAccountID
	AcmeClientID     = "acct-" + AcmeAccountID

	// PlatformConnectorID and AcmeConnectorID are the connectors Broker
	// registers, one per account.
	PlatformConnectorID = identity.PlatformAccountID + ".sso"
	AcmeConnectorID     = AcmeAccountID + ".okta"
)

// Broker stands in for the Dex broker: an OIDC issuer playing Dex, and the
// registrations it holds, one client and one connector for each of the
// platform account and AcmeAccountID. Its tokens carry the aud and
// federated_claims Dex would set for them.
type Broker struct {
	issuer *identitytest.Issuer
	source *identitytest.StaticBrokerSource
}

// NewBroker starts the issuer playing Dex. Global admins sign in through
// PlatformConnectorID with groups tmprl-platform-admins, which the connector
// requires; acmeco's account admins sign in through AcmeConnectorID with
// groups tmprl-owners.
func NewBroker(t testing.TB) *Broker {
	t.Helper()

	return &Broker{
		issuer: identitytest.NewIssuer(t),
		source: identitytest.NewStaticBrokerSource(identity.BrokerRegistrations{
			Clients: []identity.BrokerClient{
				{
					ID:                PlatformClientID,
					AccountID:         identity.PlatformAccountID,
					AllowedConnectors: []string{PlatformConnectorID},
				},
				{ID: AcmeClientID, AccountID: AcmeAccountID, AllowedConnectors: []string{AcmeConnectorID}},
			},
			Connectors: []identity.BrokerConnector{
				{
					ID:               PlatformConnectorID,
					AccountID:        identity.PlatformAccountID,
					RequireRoleClaim: true,
					RoleClaims: []identity.RoleClaim{
						{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin},
					},
				},
				{
					ID:         AcmeConnectorID,
					AccountID:  AcmeAccountID,
					RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin}},
				},
			},
		}),
	}
}

// TokenContext returns a context that sends token as a bearer token.
func TokenContext(t testing.TB, token string) context.Context {
	t.Helper()

	return metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+token)
}

// Source returns the broker's registrations, for a server to verify the
// tokens it mints against. A test can change them while the server runs.
func (b *Broker) Source() *identitytest.StaticBrokerSource {
	return b.source
}

// Issuer returns the broker's issuer URL.
func (b *Broker) Issuer() string {
	return b.issuer.URL
}

// HTTPClient returns an HTTP client that trusts the broker, for the server
// to fetch its discovery document and keys.
func (b *Broker) HTTPClient() *http.Client {
	return identitytest.HTTPClient(b.issuer)
}

// CAFile writes the broker's TLS certificate to a PEM file and returns its
// path, for a server that loads its OIDC CAs from a file rather than taking
// HTTPClient.
func (b *Broker) CAFile(t testing.TB) string {
	t.Helper()

	return identitytest.CAFile(t, b.issuer)
}

// Mint returns a token the broker issued to client clientID for a user who
// signed in through connectorID. claims are added on top, so they can set
// sub (which defaults to "user"), groups, or override aud.
func (b *Broker) Mint(t testing.TB, clientID, connectorID string, claims map[string]any) string {
	t.Helper()

	all := map[string]any{
		"aud":              clientID,
		"sub":              "user",
		"federated_claims": map[string]any{"connector_id": connectorID},
	}
	maps.Copy(all, claims)

	return b.issuer.Mint(t, all)
}

// AccountAdmin mints a token for an acmeco account admin.
func (b *Broker) AccountAdmin(t testing.TB) string {
	t.Helper()

	return b.Mint(t, AcmeClientID, AcmeConnectorID, map[string]any{"sub": "owner", "groups": []string{"tmprl-owners"}})
}

// AccountUser mints a token for an acmeco user who isn't an account admin.
func (b *Broker) AccountUser(t testing.TB) string {
	t.Helper()

	return b.Mint(t, AcmeClientID, AcmeConnectorID, nil)
}

// GlobalAdmin mints a token for a global admin: an admin of the platform
// account.
func (b *Broker) GlobalAdmin(t testing.TB) string {
	t.Helper()

	return b.Mint(t, PlatformClientID, PlatformConnectorID,
		map[string]any{"sub": "op", "groups": []string{"tmprl-platform-admins"}})
}
