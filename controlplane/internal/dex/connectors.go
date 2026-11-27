package dex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	dexapi "github.com/dexidp/dex/api/v2"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// connectorType is the Dex connector type of every connector we create.
	connectorType = "oidc"

	// connectorSuffixLen is how many random characters follow the account
	// prefix in a connector ID.
	connectorSuffixLen = 10
)

// ErrNotFound means the connector doesn't exist, or belongs to another
// account: the two look the same, so a caller can't probe other accounts'
// connector IDs.
var ErrNotFound = errors.New("connector not found")

// CreateConnector validates spec, checks its issuer, and adds it to Dex as a
// new connector of accountID's, then allows it on the account's client
// (creating the client for the account's first connector). If allowing it
// fails, the connector is deleted again. The returned connector has no
// client secret.
func (c *Client) CreateConnector(ctx context.Context, accountID string, spec ConnectorSpec) (Connector, error) {
	if err := c.checkWrite(ctx, accountID, spec, true); err != nil {
		return Connector{}, err
	}

	id := ConnectorID(accountID, strings.ToLower(rand.Text()[:connectorSuffixLen]))
	config, err := encodeConfig(spec, c.redirectURI())
	if err != nil {
		return Connector{}, err
	}

	resp, err := c.api.CreateConnector(ctx, &dexapi.CreateConnectorReq{Connector: &dexapi.Connector{
		Id:     id,
		Type:   connectorType,
		Name:   spec.Name,
		Config: config,
	}})
	if err != nil {
		return Connector{}, fmt.Errorf("creating connector %s in Dex: %w", id, err)
	}
	if resp.GetAlreadyExists() {
		return Connector{}, fmt.Errorf("creating connector %s in Dex: it already exists", id)
	}

	if err := c.allow(ctx, accountID, id); err != nil {
		_, cleanupErr := c.api.DeleteConnector(ctx, &dexapi.DeleteConnectorReq{Id: id})
		if cleanupErr != nil {
			cleanupErr = fmt.Errorf("deleting connector %s after the failure: %w", id, cleanupErr)
		}
		return Connector{}, errors.Join(err, cleanupErr)
	}

	return withoutSecret(id, accountID, spec), nil
}

// GetConnector returns accountID's connector id, without its client secret.
func (c *Client) GetConnector(ctx context.Context, accountID, id string) (Connector, error) {
	raw, err := c.findConnector(ctx, accountID, id)
	if err != nil {
		return Connector{}, err
	}

	return decodeConnector(raw.GetId(), raw.GetName(), raw.GetConfig())
}

// ListConnectors returns accountID's connectors, sorted by ID, without their
// client secrets. One connector that can't be decoded fails the whole call,
// rather than being skipped.
func (c *Client) ListConnectors(ctx context.Context, accountID string) ([]Connector, error) {
	if err := identity.ValidateAccountID(accountID); err != nil {
		return nil, err
	}

	resp, err := c.api.ListConnectors(ctx, &dexapi.ListConnectorReq{})
	if err != nil {
		return nil, fmt.Errorf("listing Dex connectors: %w", err)
	}

	var out []Connector
	for _, raw := range resp.GetConnectors() {
		if !strings.HasPrefix(raw.GetId(), accountID+".") {
			continue
		}

		conn, err := decodeConnector(raw.GetId(), raw.GetName(), raw.GetConfig())
		if err != nil {
			return nil, err
		}
		out = append(out, conn)
	}
	slices.SortFunc(out, func(a, b Connector) int { return strings.Compare(a.ID, b.ID) })

	return out, nil
}

// UpdateConnector replaces accountID's connector id with spec. An empty
// client secret keeps the one Dex has. The account's client is unchanged.
func (c *Client) UpdateConnector(ctx context.Context, accountID, id string, spec ConnectorSpec) (Connector, error) {
	if err := c.checkWrite(ctx, accountID, spec, false); err != nil {
		return Connector{}, err
	}

	raw, err := c.findConnector(ctx, accountID, id)
	if err != nil {
		return Connector{}, err
	}

	if spec.OIDC.ClientSecret == "" {
		var stored oidcConfig
		if err := json.Unmarshal(raw.GetConfig(), &stored); err != nil {
			return Connector{}, fmt.Errorf("decoding connector %s config: %w", id, err)
		}
		spec.OIDC.ClientSecret = stored.ClientSecret
	}

	config, err := encodeConfig(spec, c.redirectURI())
	if err != nil {
		return Connector{}, err
	}

	resp, err := c.api.UpdateConnector(ctx, &dexapi.UpdateConnectorReq{Id: id, NewName: spec.Name, NewConfig: config})
	if err != nil {
		return Connector{}, fmt.Errorf("updating connector %s in Dex: %w", id, err)
	}
	if resp.GetNotFound() {
		return Connector{}, ErrNotFound
	}

	return withoutSecret(id, accountID, spec), nil
}

// DeleteConnector removes accountID's connector id: first from the account's
// client (deleting the client if it was the last one), then from Dex.
func (c *Client) DeleteConnector(ctx context.Context, accountID, id string) error {
	if _, err := c.findConnector(ctx, accountID, id); err != nil {
		return err
	}

	if err := c.disallow(ctx, accountID, id); err != nil {
		return err
	}

	resp, err := c.api.DeleteConnector(ctx, &dexapi.DeleteConnectorReq{Id: id})
	if err != nil {
		return fmt.Errorf("deleting connector %s from Dex: %w", id, err)
	}
	if resp.GetNotFound() {
		return ErrNotFound
	}

	return nil
}

// AllowedConnectors returns the connectors accountID's client allows. It
// reports false when the account has no client, i.e. no connectors.
func (c *Client) AllowedConnectors(ctx context.Context, accountID string) ([]string, bool, error) {
	if err := identity.ValidateAccountID(accountID); err != nil {
		return nil, false, err
	}

	client, err := c.findClient(ctx, accountID)
	if err != nil || client == nil {
		return nil, false, err
	}

	return slices.Clone(client.GetAllowedConnectors()), true, nil
}

// checkWrite validates everything a write needs before it touches Dex.
func (c *Client) checkWrite(ctx context.Context, accountID string, spec ConnectorSpec, create bool) error {
	if err := identity.ValidateAccountID(accountID); err != nil {
		return err
	}
	if err := spec.validate(create); err != nil {
		return err
	}

	return checkIssuerHost(ctx, c.cfg.Resolver, spec.OIDC.Issuer, c.cfg.AllowedPrivateHosts)
}

// allow adds connector id to accountID's client, creating the client if the
// account has none yet.
func (c *Client) allow(ctx context.Context, accountID, id string) error {
	client, err := c.findClient(ctx, accountID)
	if err != nil {
		return err
	}

	clientID := ClientID(accountID)
	if client == nil {
		resp, err := c.api.CreateClient(ctx, &dexapi.CreateClientReq{Client: &dexapi.Client{
			Id:                clientID,
			Name:              "account " + accountID,
			Public:            true,
			AllowedConnectors: []string{id},
		}})
		if err != nil {
			return fmt.Errorf("creating Dex client %s: %w", clientID, err)
		}
		if resp.GetAlreadyExists() {
			return fmt.Errorf("creating Dex client %s: it already exists", clientID)
		}
		return nil
	}

	allowed := append(slices.Clone(client.GetAllowedConnectors()), id)
	resp, err := c.api.UpdateClient(ctx, &dexapi.UpdateClientReq{Id: clientID, AllowedConnectors: allowed})
	if err != nil {
		return fmt.Errorf("allowing connector %s on Dex client %s: %w", id, clientID, err)
	}
	if resp.GetNotFound() {
		return fmt.Errorf("allowing connector %s on Dex client %s: the client is gone", id, clientID)
	}

	return nil
}

// disallow removes connector id from accountID's client. The client is
// deleted rather than left with an empty list, which Dex reads as "every
// connector".
func (c *Client) disallow(ctx context.Context, accountID, id string) error {
	client, err := c.findClient(ctx, accountID)
	if err != nil || client == nil {
		return err
	}

	clientID := ClientID(accountID)
	rest := slices.DeleteFunc(slices.Clone(client.GetAllowedConnectors()), func(a string) bool { return a == id })
	if len(rest) == 0 {
		if _, err := c.api.DeleteClient(ctx, &dexapi.DeleteClientReq{Id: clientID}); err != nil {
			return fmt.Errorf("deleting Dex client %s: %w", clientID, err)
		}
		return nil
	}

	if len(rest) == len(client.GetAllowedConnectors()) {
		return nil
	}

	if _, err := c.api.UpdateClient(ctx, &dexapi.UpdateClientReq{Id: clientID, AllowedConnectors: rest}); err != nil {
		return fmt.Errorf("removing connector %s from Dex client %s: %w", id, clientID, err)
	}

	return nil
}

// findClient returns accountID's client, or nil if it has none. Dex's
// GetClient doesn't report a missing client distinctly, so this lists.
func (c *Client) findClient(ctx context.Context, accountID string) (*dexapi.ClientInfo, error) {
	resp, err := c.api.ListClients(ctx, &dexapi.ListClientReq{})
	if err != nil {
		return nil, fmt.Errorf("listing Dex clients: %w", err)
	}

	clientID := ClientID(accountID)
	for _, client := range resp.GetClients() {
		if client.GetId() == clientID {
			return client, nil
		}
	}

	return nil, nil
}

// findConnector returns connector id if it's accountID's. Dex has no
// GetConnector, so this lists.
func (c *Client) findConnector(ctx context.Context, accountID, id string) (*dexapi.Connector, error) {
	if err := identity.ValidateAccountID(accountID); err != nil {
		return nil, err
	}
	if owner, ok := AccountFromConnectorID(id); !ok || owner != accountID {
		return nil, ErrNotFound
	}

	resp, err := c.api.ListConnectors(ctx, &dexapi.ListConnectorReq{})
	if err != nil {
		return nil, fmt.Errorf("listing Dex connectors: %w", err)
	}
	for _, raw := range resp.GetConnectors() {
		if raw.GetId() == id {
			return raw, nil
		}
	}

	return nil, ErrNotFound
}

// redirectURI is where upstream identity providers send users back to Dex.
func (c *Client) redirectURI() string {
	return strings.TrimSuffix(c.cfg.Issuer, "/") + "/callback"
}

// withoutSecret is the connector a write returns: spec with its client
// secret dropped.
func withoutSecret(id, accountID string, spec ConnectorSpec) Connector {
	spec.OIDC.ClientSecret = ""
	return Connector{ID: id, AccountID: accountID, Spec: spec}
}
