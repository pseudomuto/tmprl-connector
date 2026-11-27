package identity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
)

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
	}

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
)

// NewBrokerVerifier loads the registrations from source for the broker at
// issuer. Unlike later reloads, any error here is fatal: there's no previous
// version to fall back to. The broker's discovery document isn't fetched
// until the first token is verified.
//
// client fetches the broker's discovery document and keys. When nil, it's
// NewOIDCHTTPClient with the system roots and no private hosts allowed, so a
// broker inside the cluster needs a client that allows its host.
func NewBrokerVerifier(
	ctx context.Context, issuer string, source BrokerSource, client *http.Client, logger logr.Logger,
) (*BrokerVerifier, error) {
	if err := ValidateIssuerURL(issuer); err != nil {
		return nil, fmt.Errorf("broker issuer: %w", err)
	}
	if client == nil {
		client = NewOIDCHTTPClient(OIDCClientConfig{})
	}

	v := &BrokerVerifier{issuer: issuer, source: source, client: client, logger: logger}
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

// Verify checks rawToken and returns the tenant it identifies.
func (v *BrokerVerifier) Verify(context.Context, string) (Tenant, error) {
	return Tenant{}, errors.New("not implemented")
}

// reload loads the registrations and swaps them in if they're valid. It
// reports whether they changed.
func (v *BrokerVerifier) reload(ctx context.Context) (bool, error) {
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
