package dex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// clientIDPrefix starts every account's Dex client ID.
	clientIDPrefix = "acct-"

	// connectorType is the Dex connector type of every connector we create.
	connectorType = "oidc"

	// Role names in the tmprl block, the same as the store's role claims.
	roleNameMember = "member"
	roleNameAdmin  = "admin"
)

type (
	// Connector is a connector as read back from Dex. Spec.OIDC.ClientSecret
	// is always empty.
	Connector struct {
		ID        string
		AccountID string
		Spec      ConnectorSpec
	}

	// ConnectorSpec is the part of a connector callers choose.
	ConnectorSpec struct {
		// Name is shown on Dex's login page, 1 to 100 characters.
		Name string

		// OIDC is the upstream identity provider.
		OIDC OIDCConnector

		// RequireRoleClaim rejects users whose token matches none of
		// RoleClaims.
		RequireRoleClaim bool

		// RoleClaims grant roles on top of RoleMember. Names are limited to
		// the claims Dex emits: groups, email, and email_verified.
		RoleClaims []identity.RoleClaim
	}

	// OIDCConnector configures Dex's OIDC connector for one upstream
	// identity provider.
	OIDCConnector struct {
		// Issuer is the upstream's https issuer URL.
		Issuer string

		// ClientID is the OAuth client Dex signs in through at the upstream.
		ClientID string

		// ClientSecret is write-only: required on create, kept when empty on
		// update, and never returned by a read.
		ClientSecret string

		// Scopes Dex requests from the upstream. Dex's default when empty.
		Scopes []string

		// InsecureEnableGroups passes the upstream's groups claim through.
		InsecureEnableGroups bool

		// GroupsFromClaims adds groups built from other upstream claims,
		// e.g. hd for a Google Workspace domain.
		GroupsFromClaims []GroupFromClaims
	}

	// GroupFromClaims is one of Dex's newGroupFromClaims entries: a group
	// made by joining Prefix and the named claims' values with Delimiter.
	GroupFromClaims struct {
		Claims         []string
		Delimiter      string
		ClearDelimiter bool
		Prefix         string
	}

	// oidcConfig is the connector config Dex stores: its OIDC connector's
	// keys plus our tmprl block.
	oidcConfig struct {
		Issuer               string              `json:"issuer"`
		ClientID             string              `json:"clientID"`
		ClientSecret         string              `json:"clientSecret,omitempty"`
		RedirectURI          string              `json:"redirectURI"`
		Scopes               []string            `json:"scopes,omitempty"`
		InsecureEnableGroups bool                `json:"insecureEnableGroups,omitempty"`
		ClaimModifications   *claimModifications `json:"claimModifications,omitempty"`
		Tmprl                json.RawMessage     `json:"tmprl"`
	}

	claimModifications struct {
		NewGroupFromClaims []newGroupFromClaims `json:"newGroupFromClaims"`
	}

	newGroupFromClaims struct {
		Claims         []string `json:"claims"`
		Delimiter      string   `json:"delimiter"`
		ClearDelimiter bool     `json:"clearDelimiter"`
		Prefix         string   `json:"prefix"`
	}

	// tmprlBlock is our role mapping, stored in the connector's config.
	tmprlBlock struct {
		RequireRoleClaim bool            `json:"requireRoleClaim"`
		RoleClaims       []roleClaimJSON `json:"roleClaims"`
	}

	roleClaimJSON struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		Role  string `json:"role"`
	}
)

// ConnectorID returns the ID of an account's connector: the account ID, a
// dot, and suffix. Account IDs have no dots, so the prefix is unambiguous.
func ConnectorID(accountID, suffix string) string {
	return accountID + "." + suffix
}

// ClientID returns the ID of an account's Dex client, which tokens carry as
// their aud.
func ClientID(accountID string) string {
	return clientIDPrefix + accountID
}

// AccountFromConnectorID returns the account a connector ID belongs to. It
// reports false for an ID that isn't a valid account ID, a dot, and a
// non-empty suffix, such as Dex's placeholder "local" connector.
func AccountFromConnectorID(id string) (string, bool) {
	account, suffix, ok := strings.Cut(id, ".")
	if !ok || suffix == "" || identity.ValidateAccountID(account) != nil {
		return "", false
	}

	return account, true
}

// encodeConfig builds the config Dex stores for spec. redirectURI is Dex's
// callback, where the upstream sends users back.
func encodeConfig(spec ConnectorSpec, redirectURI string) ([]byte, error) {
	block := tmprlBlock{
		RequireRoleClaim: spec.RequireRoleClaim,
		RoleClaims:       make([]roleClaimJSON, 0, len(spec.RoleClaims)),
	}
	for _, c := range spec.RoleClaims {
		role, err := roleName(c.Role)
		if err != nil {
			return nil, fmt.Errorf("encoding role claim %q=%q: %w", c.Name, c.Value, err)
		}
		block.RoleClaims = append(block.RoleClaims, roleClaimJSON{Name: c.Name, Value: c.Value, Role: role})
	}

	tmprl, err := json.Marshal(block)
	if err != nil {
		return nil, fmt.Errorf("encoding tmprl block: %w", err)
	}

	cfg := oidcConfig{
		Issuer:               spec.OIDC.Issuer,
		ClientID:             spec.OIDC.ClientID,
		ClientSecret:         spec.OIDC.ClientSecret,
		RedirectURI:          redirectURI,
		Scopes:               spec.OIDC.Scopes,
		InsecureEnableGroups: spec.OIDC.InsecureEnableGroups,
		Tmprl:                tmprl,
	}
	if len(spec.OIDC.GroupsFromClaims) > 0 {
		cfg.ClaimModifications = &claimModifications{}
		for _, g := range spec.OIDC.GroupsFromClaims {
			cfg.ClaimModifications.NewGroupFromClaims = append(cfg.ClaimModifications.NewGroupFromClaims,
				newGroupFromClaims(g))
		}
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("encoding connector config: %w", err)
	}

	return data, nil
}

// decodeConnector reads back the connector Dex stores under id, of type typ,
// with the display name name and config config. The client secret is dropped.
// It fails closed: a type other than oidc, no tmprl block, an unknown key in
// it, or an unknown role is an error, so a connector edited outside the
// control plane is never mistaken for one of ours or given default roles.
func decodeConnector(id, typ, name string, config []byte) (Connector, error) {
	account, ok := AccountFromConnectorID(id)
	if !ok {
		return Connector{}, fmt.Errorf("connector %q has no account prefix", id)
	}
	if typ != connectorType {
		return Connector{}, fmt.Errorf("connector %q has type %q, not %q", id, typ, connectorType)
	}

	var cfg oidcConfig
	if err := json.Unmarshal(config, &cfg); err != nil {
		return Connector{}, fmt.Errorf("decoding connector %q config: %w", id, err)
	}
	if len(cfg.Tmprl) == 0 || bytes.Equal(cfg.Tmprl, []byte("null")) {
		return Connector{}, fmt.Errorf("connector %q has no tmprl block", id)
	}

	var block tmprlBlock
	dec := json.NewDecoder(bytes.NewReader(cfg.Tmprl))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&block); err != nil {
		return Connector{}, fmt.Errorf("decoding connector %q tmprl block: %w", id, err)
	}

	spec := ConnectorSpec{
		Name: name,
		OIDC: OIDCConnector{
			Issuer:               cfg.Issuer,
			ClientID:             cfg.ClientID,
			Scopes:               cfg.Scopes,
			InsecureEnableGroups: cfg.InsecureEnableGroups,
		},
		RequireRoleClaim: block.RequireRoleClaim,
	}
	if cfg.ClaimModifications != nil {
		for _, g := range cfg.ClaimModifications.NewGroupFromClaims {
			spec.OIDC.GroupsFromClaims = append(spec.OIDC.GroupsFromClaims, GroupFromClaims(g))
		}
	}
	for _, c := range block.RoleClaims {
		role, err := parseRoleName(c.Role)
		if err != nil {
			return Connector{}, fmt.Errorf("connector %q role claim %q=%q: %w", id, c.Name, c.Value, err)
		}
		spec.RoleClaims = append(spec.RoleClaims, identity.RoleClaim{Name: c.Name, Value: c.Value, Role: role})
	}

	return Connector{ID: id, AccountID: account, Spec: spec}, nil
}

// roleName is the tmprl block's name for a role a claim may grant.
func roleName(r identity.Role) (string, error) {
	switch r {
	case identity.RoleMember:
		return roleNameMember, nil
	case identity.RoleAdmin:
		return roleNameAdmin, nil
	default:
		return "", fmt.Errorf("role %v can't be granted by a claim", r)
	}
}

// parseRoleName is the inverse of roleName. Anything else is an error, never
// a default.
func parseRoleName(name string) (identity.Role, error) {
	switch name {
	case roleNameMember:
		return identity.RoleMember, nil
	case roleNameAdmin:
		return identity.RoleAdmin, nil
	default:
		return 0, fmt.Errorf("unknown role %q", name)
	}
}
