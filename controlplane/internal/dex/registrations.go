package dex

import (
	"context"
	"fmt"
	"slices"
	"strings"

	dexapi "github.com/dexidp/dex/api/v2"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

type (
	// ActiveAccounts returns the IDs of the accounts that aren't deleted.
	ActiveAccounts func(ctx context.Context) ([]string, error)

	// source is an identity.BrokerSource over Dex that only keeps active
	// accounts.
	source struct {
		client *Client
		active ActiveAccounts
	}
)

// NewSource returns an identity.BrokerSource that reads registrations from
// Dex (see Client.Registrations) and keeps only the accounts active reports,
// so a deleted account's users stop authenticating on the next load.
func NewSource(c *Client, active ActiveAccounts) identity.BrokerSource {
	return &source{client: c, active: active}
}

// Registrations reads every account's client and connectors from Dex. It's
// all or nothing: a client that isn't an account's, a client allowing an
// ignored connector, or a connector that isn't ignored and doesn't decode as
// one of ours (wrong type, no account prefix, a bad tmprl block) fails the
// whole load, so anything edited in Dex outside the control plane is loud.
// An allowed connector ID that names no connector is passed through; the
// verifier drops it.
func (c *Client) Registrations(ctx context.Context) (identity.BrokerRegistrations, error) {
	connResp, err := c.api.ListConnectors(ctx, &dexapi.ListConnectorReq{})
	if err != nil {
		return identity.BrokerRegistrations{}, fmt.Errorf("listing Dex connectors: %w", err)
	}
	clientResp, err := c.api.ListClients(ctx, &dexapi.ListClientReq{})
	if err != nil {
		return identity.BrokerRegistrations{}, fmt.Errorf("listing Dex clients: %w", err)
	}

	var regs identity.BrokerRegistrations
	for _, raw := range connResp.GetConnectors() {
		if slices.Contains(c.cfg.IgnoredConnectors, raw.GetId()) {
			continue
		}

		conn, err := decodeConnector(raw.GetId(), raw.GetType(), raw.GetName(), raw.GetConfig())
		if err != nil {
			return identity.BrokerRegistrations{}, err
		}
		regs.Connectors = append(regs.Connectors, identity.BrokerConnector{
			ID:               conn.ID,
			AccountID:        conn.AccountID,
			RequireRoleClaim: conn.Spec.RequireRoleClaim,
			RoleClaims:       conn.Spec.RoleClaims,
		})
	}

	for _, client := range clientResp.GetClients() {
		account, ok := strings.CutPrefix(client.GetId(), clientIDPrefix)
		if !ok || identity.ValidateAccountID(account) != nil {
			return identity.BrokerRegistrations{}, fmt.Errorf("dex client %q isn't an account's client", client.GetId())
		}

		for _, id := range client.GetAllowedConnectors() {
			if slices.Contains(c.cfg.IgnoredConnectors, id) {
				return identity.BrokerRegistrations{}, fmt.Errorf("dex client %q allows ignored connector %q", client.GetId(), id)
			}
		}
		regs.Clients = append(regs.Clients, identity.BrokerClient{
			ID:                client.GetId(),
			AccountID:         account,
			AllowedConnectors: slices.Clone(client.GetAllowedConnectors()),
		})
	}

	return regs, nil
}

// BrokerRegistrations is Registrations without the accounts that aren't
// active.
func (s *source) BrokerRegistrations(ctx context.Context) (identity.BrokerRegistrations, error) {
	regs, err := s.client.Registrations(ctx)
	if err != nil {
		return identity.BrokerRegistrations{}, err
	}

	ids, err := s.active(ctx)
	if err != nil {
		return identity.BrokerRegistrations{}, fmt.Errorf("loading active accounts: %w", err)
	}

	active := make(map[string]bool, len(ids))
	for _, id := range ids {
		active[id] = true
	}
	regs.Clients = slices.DeleteFunc(regs.Clients, func(c identity.BrokerClient) bool { return !active[c.AccountID] })
	regs.Connectors = slices.DeleteFunc(regs.Connectors, func(c identity.BrokerConnector) bool { return !active[c.AccountID] })

	return regs, nil
}
