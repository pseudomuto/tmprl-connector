package identity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-logr/logr"
)

const (
	// discoveryTimeout bounds fetching the broker's discovery document.
	discoveryTimeout = 10 * time.Second

	// discoveryRetryDelay is how long a failed discovery is reported to
	// every request before the next one tries again.
	discoveryRetryDelay = 2 * time.Second

	// issuerReloadTimeout bounds each reload Run does, so a hung source
	// fails that reload instead of stopping every later one.
	issuerReloadTimeout = 30 * time.Second
)

// keysURLSigningAlgs are the algorithms accepted for tokens verified with
// keys from a keys URL: asymmetric only, never "none" or an HMAC.
var keysURLSigningAlgs = []string{
	"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "PS256", "PS384", "PS512", "EdDSA",
}

type (
	// BrokerSource supplies what a BrokerVerifier trusts, e.g. the control
	// plane's view of the Dex broker. An error keeps the verifier's previous
	// registrations.
	BrokerSource interface {
		BrokerRegistrations(ctx context.Context) (BrokerRegistrations, error)
	}

	// BrokerRegistrations is everything a BrokerVerifier trusts: each
	// account's client at the broker and each account's connectors (its
	// upstream identity providers).
	BrokerRegistrations struct {
		Clients    []BrokerClient
		Connectors []BrokerConnector
	}

	// BrokerClient is one account's client at the broker. Tokens the broker
	// issues for it carry its ID as their aud, which alone decides their
	// account.
	BrokerClient struct {
		// ID is the client ID, which tokens carry as aud.
		ID string

		// AccountID is the account every user of this client belongs to.
		AccountID string

		// AllowedConnectors are the connectors the client's users may sign
		// in through. Each must be AccountID's own; an ID that names no
		// connector is ignored.
		AllowedConnectors []string
	}

	// BrokerConnector is one upstream identity provider of an account, as
	// the broker names it in a token's federated_claims.connector_id.
	BrokerConnector struct {
		// ID is the connector ID.
		ID string

		// AccountID is the account the connector belongs to.
		AccountID string

		// RequireRoleClaim rejects users whose token matches none of
		// RoleClaims.
		RequireRoleClaim bool

		// RoleClaims grant roles on top of RoleMember. They're read from
		// the broker's token, so they can only match claims it emits.
		RoleClaims []RoleClaim
	}

	// BrokerVerifier verifies users' bearer tokens from one identity broker
	// (Dex) and maps them to tenants. It loads what it trusts from a
	// BrokerSource, and Run polls it for changes.
	//
	// A token's account comes only from the broker client in its aud. The
	// connector that signed the user in (federated_claims.connector_id, set
	// by the broker itself) must be one the client allows and the client's
	// own account's, and only that connector's role claims grant roles.
	BrokerVerifier struct {
		issuer string
		source BrokerSource
		client *http.Client
		logger logr.Logger

		snapshot atomic.Pointer[brokerSnapshot]
		err      string // last reload error, so a persistent one is logged once. Only touched by Run.

		// discovering lets one request at a time discover the broker; a
		// waiting request gives up when its context ends. retryAt and
		// discoverErr, which hold back retries after a failure, are only
		// touched while holding it.
		discovering chan struct{}
		retryAt     time.Time
		discoverErr error
		provider    atomic.Pointer[oidc.Provider] // the broker's discovery and keys, once discovered

		// keysURL is set by WithBrokerKeysURL. NewBrokerVerifier then builds
		// keySet from it, which replaces discovery: tokens are checked
		// against issuer, with keys fetched from the keys URL.
		keysURL string
		keySet  *oidc.RemoteKeySet

		// reloadMu serializes loads, so a slow load that started earlier
		// can't store its older registrations over a newer one's.
		reloadMu sync.Mutex
	}

	// BrokerVerifierOption configures a BrokerVerifier.
	BrokerVerifierOption func(*BrokerVerifier)

	// brokerSnapshot is one load's registrations, indexed for Verify. It's
	// never mutated after it's stored.
	brokerSnapshot struct {
		clients    map[string]brokerClient
		connectors map[string]BrokerConnector

		// regs is the load, sorted, to detect changes.
		regs BrokerRegistrations
	}

	// brokerClient is a loaded BrokerClient: its account and the connectors
	// it allows that exist and are the account's.
	brokerClient struct {
		accountID string
		allowed   map[string]bool
	}

	// brokerClaims are the claims Verify reads from a verified token.
	brokerClaims struct {
		Subject   string `json:"sub"`
		Email     string `json:"email"`
		Federated struct {
			ConnectorID string `json:"connector_id"`
		} `json:"federated_claims"`
	}
)

// WithBrokerKeysURL makes the verifier fetch the broker's signing keys from
// keysURL instead of discovering them from the issuer. It's for a broker
// whose public issuer URL the verifier can't reach, e.g. one served behind
// the control plane itself: tokens still must carry the public issuer, but
// the keys come from the broker's internal address. Discovery is skipped.
// keysURL must be https, which NewBrokerVerifier checks.
func WithBrokerKeysURL(keysURL string) BrokerVerifierOption {
	return func(v *BrokerVerifier) { v.keysURL = keysURL }
}

// NewBrokerVerifier loads the registrations from source for the broker at
// issuer. Unlike later reloads, any error here is fatal: there's no previous
// version to fall back to. The broker's discovery document isn't fetched
// until the first token is verified.
//
// client fetches the broker's discovery document and keys (or only keys, with
// WithBrokerKeysURL). When nil, it's NewOIDCHTTPClient with the system roots
// and no private hosts allowed, so a broker inside the cluster needs a client
// that allows its host.
func NewBrokerVerifier(
	ctx context.Context, issuer string, source BrokerSource, client *http.Client, logger logr.Logger,
	opts ...BrokerVerifierOption,
) (*BrokerVerifier, error) {
	if err := ValidateIssuerURL(issuer); err != nil {
		return nil, fmt.Errorf("broker issuer: %w", err)
	}
	if client == nil {
		client = NewOIDCHTTPClient(OIDCClientConfig{})
	}

	v := &BrokerVerifier{
		issuer:      issuer,
		source:      source,
		client:      client,
		logger:      logger,
		discovering: make(chan struct{}, 1),
	}
	for _, opt := range opts {
		opt(v)
	}
	if v.keysURL != "" {
		u, err := url.Parse(v.keysURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, errors.New("broker keys URL: must be an https URL")
		}
		// The key set keeps ctx's values but not its cancellation, so it
		// outlives the startup context.
		v.keySet = oidc.NewRemoteKeySet(oidc.ClientContext(ctx, client), v.keysURL)
	}
	if _, err := v.reload(ctx); err != nil {
		return nil, err
	}

	return v, nil
}

// Run reloads the registrations every interval until ctx is done. A load
// that fails, takes longer than 30 seconds, or is invalid keeps the previous
// registrations; the failure is logged once until it changes or clears.
func (v *BrokerVerifier) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			v.err = v.logReload(ctx, v.err)
		}
	}
}

// Reload loads the registrations now, e.g. right after the control plane
// changed them at the broker. On error the previous registrations stay in
// place.
func (v *BrokerVerifier) Reload(ctx context.Context) error {
	_, err := v.reload(ctx)
	return err
}

// Verify checks rawToken and returns the tenant it identifies: always a user
// principal, in the account of the broker client the token was issued to.
// The token must:
//
//   - come from the broker (iss) and be signed by one of its keys with an
//     asymmetric algorithm, unexpired, with a subject;
//   - have exactly one aud, a known client's ID;
//   - name, in federated_claims.connector_id, a connector that client allows
//     and its own account owns. Dex only sets federated_claims when the
//     client requests the federated:id scope.
//
// Roles come only from that connector's role claims (see grantRoles).
func (v *BrokerVerifier) Verify(ctx context.Context, rawToken string) (Tenant, error) {
	issuer, audiences, err := unverifiedIssuerAndAudience(rawToken)
	if err != nil {
		return Tenant{}, err
	}
	if issuer != v.issuer {
		return Tenant{}, fmt.Errorf("token from %q, not the broker", issuer)
	}
	// aud is unverified here; it only picks the client, and the full
	// verification below checks it again.
	if len(audiences) != 1 {
		return Tenant{}, fmt.Errorf("token must have exactly one audience, has %d", len(audiences))
	}

	snap := v.snapshot.Load()
	client, ok := snap.clients[audiences[0]]
	if !ok {
		return Tenant{}, fmt.Errorf("token for unknown broker client %q", audiences[0])
	}

	verifier, err := v.idTokenVerifier(ctx, audiences[0])
	if err != nil {
		return Tenant{}, err
	}
	token, err := verifier.Verify(ctx, rawToken)
	if err != nil {
		return Tenant{}, fmt.Errorf("verifying broker token: %w", err)
	}

	var claims brokerClaims
	if err := token.Claims(&claims); err != nil {
		return Tenant{}, fmt.Errorf("reading broker token claims: %w", err)
	}
	if claims.Subject == "" {
		return Tenant{}, errors.New("broker token has no sub claim")
	}
	connectorID := claims.Federated.ConnectorID
	if connectorID == "" {
		return Tenant{}, errors.New("broker token has no federated_claims.connector_id")
	}

	// The client must allow the connector, and the connector must be the
	// client's account's. Loading only keeps allowed connectors that are,
	// but check both here too, so Dex failing open can't widen access.
	conn, ok := snap.connectors[connectorID]
	if !client.allowed[connectorID] || !ok || conn.AccountID != client.accountID {
		return Tenant{}, fmt.Errorf("broker client %q doesn't allow connector %q", audiences[0], connectorID)
	}

	roles, err := grantRoles(client.accountID, conn.RequireRoleClaim, conn.RoleClaims, token, "connector "+connectorID)
	if err != nil {
		return Tenant{}, err
	}

	return Tenant{
		AccountID: client.accountID,
		Roles:     roles,
		Principal: Principal{Kind: PrincipalUser, Name: claims.Subject, Email: claims.Email},
	}, nil
}

// idTokenVerifier returns the verifier for tokens issued to clientID: from
// the keys URL when there is one, else from the discovered provider.
func (v *BrokerVerifier) idTokenVerifier(ctx context.Context, clientID string) (*oidc.IDTokenVerifier, error) {
	if v.keySet != nil {
		// Without a discovery document there's no list of the broker's
		// algorithms, and go-oidc would assume RS256. Allow only asymmetric
		// ones, as discovery does.
		return oidc.NewVerifier(v.issuer, v.keySet, &oidc.Config{
			ClientID:             clientID,
			SupportedSigningAlgs: keysURLSigningAlgs,
		}), nil
	}
	cfg := &oidc.Config{ClientID: clientID}

	provider, err := v.discover(ctx)
	if err != nil {
		return nil, err
	}

	return provider.Verifier(cfg), nil
}

// discover returns the broker's provider, fetching its discovery document on
// first use. One request discovers at a time, on a deadline of its own, and
// others wait only as long as their own context allows. A failure is
// remembered for discoveryRetryDelay, so a broker that's down isn't asked
// again by every request. The provider is never rebuilt once it's cached:
// its key set refetches the broker's keys when a token names one it hasn't
// seen, which is how rotated keys arrive.
func (v *BrokerVerifier) discover(ctx context.Context) (*oidc.Provider, error) {
	if p := v.provider.Load(); p != nil {
		return p, nil
	}

	select {
	case v.discovering <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting to discover the broker: %w", ctx.Err())
	}
	defer func() { <-v.discovering }()

	if p := v.provider.Load(); p != nil {
		return p, nil
	}
	if time.Now().Before(v.retryAt) {
		return nil, v.discoverErr
	}

	// Not the request's context: a request about to time out shouldn't
	// fail discovery for the requests behind it.
	discoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discoveryTimeout)
	defer cancel()

	p, err := oidc.NewProvider(oidc.ClientContext(discoverCtx, v.client), v.issuer)
	if err == nil {
		err = requireHTTPSKeySet(p)
	}
	if err != nil {
		v.discoverErr = fmt.Errorf("discovering the broker at %q: %w", v.issuer, err)
		v.retryAt = time.Now().Add(discoveryRetryDelay)
		return nil, v.discoverErr
	}

	v.provider.Store(p)
	return p, nil
}

// reload loads the registrations and swaps them in if they're valid. It
// reports whether they changed.
func (v *BrokerVerifier) reload(ctx context.Context) (bool, error) {
	v.reloadMu.Lock()
	defer v.reloadMu.Unlock()

	regs, err := v.source.BrokerRegistrations(ctx)
	if err != nil {
		return false, fmt.Errorf("loading broker registrations: %w", err)
	}

	snap, err := newBrokerSnapshot(regs)
	if err != nil {
		return false, fmt.Errorf("validating broker registrations: %w", err)
	}
	if prev := v.snapshot.Load(); prev != nil && reflect.DeepEqual(prev.regs, snap.regs) {
		return false, nil
	}

	v.snapshot.Store(snap)
	return true, nil
}

func (v *BrokerVerifier) logReload(ctx context.Context, prevErr string) string {
	reloadCtx, cancel := context.WithTimeout(ctx, issuerReloadTimeout)
	defer cancel()

	changed, err := v.reload(reloadCtx)
	if err != nil {
		if ctx.Err() != nil {
			// Shutting down; the failure is the cancellation, not the source.
			return prevErr
		}
		if err.Error() != prevErr {
			v.logger.Error(err, "reloading broker registrations failed; still using the previous version")
		}
		return err.Error()
	}

	switch {
	case changed:
		v.logger.Info("reloaded broker registrations")
	case prevErr != "":
		v.logger.Info("broker registrations are valid again")
	}
	return ""
}

// newBrokerSnapshot validates regs, all or nothing, and indexes them:
//
//   - client and connector IDs are unique, and every account ID is valid;
//   - an account has at most one client;
//   - role claims have a name and a value and grant RoleMember or RoleAdmin;
//   - a client may only allow its own account's connectors.
//
// An allowed connector ID that names no connector is dropped, not an error:
// the control plane can leave one behind when a write fails halfway.
func newBrokerSnapshot(regs BrokerRegistrations) (*brokerSnapshot, error) {
	regs = cloneBrokerRegistrations(regs)

	connectors := make(map[string]BrokerConnector, len(regs.Connectors))
	for _, c := range regs.Connectors {
		if _, dup := connectors[c.ID]; dup {
			return nil, fmt.Errorf("connector %q is registered more than once", c.ID)
		}
		if err := ValidateAccountID(c.AccountID); err != nil {
			return nil, fmt.Errorf("connector %q: %w", c.ID, err)
		}
		for i, rc := range c.RoleClaims {
			if rc.Name == "" || rc.Value == "" {
				return nil, fmt.Errorf("connector %q role claim %d needs a name and a value", c.ID, i)
			}
			// Never RoleGlobalAdmin: only Verify grants that, from admin on
			// the platform account.
			if rc.Role != RoleMember && rc.Role != RoleAdmin {
				return nil, fmt.Errorf("connector %q role claim %d must grant member or admin, not %v", c.ID, i, rc.Role)
			}
		}
		connectors[c.ID] = c
	}

	clients := make(map[string]brokerClient, len(regs.Clients))
	accounts := make(map[string]string, len(regs.Clients)) // account ID -> client ID
	for _, c := range regs.Clients {
		if _, dup := clients[c.ID]; dup {
			return nil, fmt.Errorf("client %q is registered more than once", c.ID)
		}
		if err := ValidateAccountID(c.AccountID); err != nil {
			return nil, fmt.Errorf("client %q: %w", c.ID, err)
		}
		if other, dup := accounts[c.AccountID]; dup {
			return nil, fmt.Errorf("account %q has two clients, %q and %q", c.AccountID, other, c.ID)
		}
		accounts[c.AccountID] = c.ID

		allowed := make(map[string]bool, len(c.AllowedConnectors))
		for _, id := range c.AllowedConnectors {
			conn, ok := connectors[id]
			if !ok {
				continue
			}
			if conn.AccountID != c.AccountID {
				return nil, fmt.Errorf("client %q of account %q allows connector %q of account %q",
					c.ID, c.AccountID, id, conn.AccountID)
			}
			allowed[id] = true
		}
		clients[c.ID] = brokerClient{accountID: c.AccountID, allowed: allowed}
	}

	return &brokerSnapshot{clients: clients, connectors: connectors, regs: regs}, nil
}

// cloneBrokerRegistrations deep-copies regs and sorts it, so a snapshot
// never shares memory with its source and equal loads compare equal.
func cloneBrokerRegistrations(regs BrokerRegistrations) BrokerRegistrations {
	out := BrokerRegistrations{
		Clients:    slices.Clone(regs.Clients),
		Connectors: slices.Clone(regs.Connectors),
	}
	for i := range out.Clients {
		out.Clients[i].AllowedConnectors = slices.Sorted(slices.Values(out.Clients[i].AllowedConnectors))
	}
	for i := range out.Connectors {
		out.Connectors[i].RoleClaims = slices.Clone(out.Connectors[i].RoleClaims)
	}
	slices.SortFunc(out.Clients, func(a, b BrokerClient) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(out.Connectors, func(a, b BrokerConnector) int { return cmp.Compare(a.ID, b.ID) })

	return out
}
