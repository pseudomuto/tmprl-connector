package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// providerIssuerAudienceKey is the constraint that makes an issuer and
	// audience pair unique across identity providers.
	providerIssuerAudienceKey = "identity_providers_issuer_audience_key"

	roleNameMember = "member"
	roleNameAdmin  = "admin"
)

type (
	// IdentityProviderSpec is what an account sets on an identity provider.
	IdentityProviderSpec struct {
		// Issuer is the provider's https:// issuer URL.
		Issuer string

		// Audience is the audience its tokens must carry.
		Audience string

		// RequireRoleClaim rejects tokens that match none of RoleClaims.
		RequireRoleClaim bool

		// RoleClaims grant roles to tokens that carry the claim.
		RoleClaims []identity.RoleClaim
	}

	// IdentityProvider is an OIDC issuer an account's users sign in with.
	IdentityProvider struct {
		// ID is generated and never changes.
		ID        int64
		AccountID string

		IdentityProviderSpec

		CreatedAt time.Time
		UpdatedAt time.Time
	}

	// ProviderOption changes how CreateIdentityProvider and
	// UpdateIdentityProvider write a provider.
	ProviderOption func(*providerOptions)

	providerOptions struct {
		exclusiveIssuer bool
	}

	// roleClaimJSON is how a role claim is stored in role_claims. Roles are
	// stored by name so the stored form doesn't depend on Role's bit values.
	roleClaimJSON struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		Role  string `json:"role"`
	}
)

// ExclusiveIssuer makes a create, or an update that changes the provider's
// issuer, fail with ErrIssuerInUse if the new issuer is registered to any
// other account, deleted accounts included. Writes an account makes for
// itself use it, so one account can't attach to an issuer another
// registered; a shared issuer, such as Google, can only be registered for
// several accounts by a write without it. An update that keeps the issuer
// always passes, so an account can still edit its provider after a global
// admin shares the issuer.
func ExclusiveIssuer() ProviderOption {
	return func(o *providerOptions) { o.exclusiveIssuer = true }
}

// CreateIdentityProvider adds an identity provider to the active account.
// It returns ErrInvalidProvider if the issuer store couldn't load it,
// ErrAccountDeleted if the account is deleted, ErrNotFound if there's no such
// account, ErrProviderTaken if another provider has the same issuer and
// audience, and, with ExclusiveIssuer, ErrIssuerInUse.
func (s *Store) CreateIdentityProvider(
	ctx context.Context, accountID string, spec IdentityProviderSpec, opts ...ProviderOption,
) (*IdentityProvider, error) {
	if err := validateProvider(accountID, spec); err != nil {
		return nil, fmt.Errorf("creating identity provider in account %q: %w", accountID, err)
	}

	claims, err := encodeRoleClaims(spec.RoleClaims)
	if err != nil {
		return nil, fmt.Errorf("creating identity provider in account %q: %w", accountID, err)
	}

	var row dbq.IdentityProvider
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		if err := requireActiveAccount(ctx, q, accountID); err != nil {
			return err
		}

		if err := lockIssuer(ctx, q, accountID, spec.Issuer, resolveOptions(opts).exclusiveIssuer); err != nil {
			return err
		}

		var err error
		row, err = q.CreateIdentityProvider(ctx, dbq.CreateIdentityProviderParams{
			AccountID:        accountID,
			Issuer:           spec.Issuer,
			Audience:         spec.Audience,
			RequireRoleClaim: spec.RequireRoleClaim,
			RoleClaims:       claims,
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("creating identity provider in account %q: %w", accountID, mapProviderError(err))
	}

	return identityProviderFromRow(row)
}

// DeleteIdentityProvider deletes the account's identity provider with the
// given ID and returns it. It works on a deleted account's providers, so they
// can be cleaned up. It returns ErrNotFound if the account has no such
// provider, and ErrLastPlatformAdmin if it would leave the platform account
// with no provider that can grant admin.
func (s *Store) DeleteIdentityProvider(ctx context.Context, accountID string, id int64) (*IdentityProvider, error) {
	var row dbq.IdentityProvider
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		if accountID == identity.PlatformAccountID {
			// Serializes platform provider changes, so two deletes can't
			// each leave the other's provider as the last admin.
			if _, err := q.GetAccountForUpdate(ctx, accountID); err != nil {
				return err
			}
		}

		var err error
		if row, err = q.DeleteIdentityProvider(ctx, dbq.DeleteIdentityProviderParams{AccountID: accountID, ID: id}); err != nil {
			return err
		}

		return requirePlatformAdmin(ctx, q, accountID)
	}); err != nil {
		return nil, fmt.Errorf("deleting identity provider %d in account %q: %w", id, accountID, mapProviderError(err))
	}

	return identityProviderFromRow(row)
}

// GetIdentityProvider returns the account's identity provider with the given
// ID. It returns ErrNotFound if the account has no such provider, including
// when the ID belongs to another account.
func (s *Store) GetIdentityProvider(ctx context.Context, accountID string, id int64) (*IdentityProvider, error) {
	row, err := s.q.GetIdentityProvider(ctx, dbq.GetIdentityProviderParams{AccountID: accountID, ID: id})
	if err != nil {
		return nil, fmt.Errorf("getting identity provider %d in account %q: %w", id, accountID, mapProviderError(err))
	}

	return identityProviderFromRow(row)
}

// ListIdentityProviders returns the account's identity providers, oldest
// first. An account with none gets an empty slice.
func (s *Store) ListIdentityProviders(ctx context.Context, accountID string) ([]*IdentityProvider, error) {
	rows, err := s.q.ListIdentityProviders(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("listing identity providers in account %q: %w", accountID, err)
	}

	providers := make([]*IdentityProvider, 0, len(rows))
	for _, row := range rows {
		p, err := identityProviderFromRow(row)
		if err != nil {
			return nil, err
		}

		providers = append(providers, p)
	}

	return providers, nil
}

// UpdateIdentityProvider replaces every field of the active account's identity
// provider with the given ID and returns it. It returns ErrInvalidProvider if
// the issuer store couldn't load the new spec, ErrAccountDeleted if the
// account is deleted, ErrNotFound if the account has no such provider,
// ErrProviderTaken if another provider has the new issuer and audience,
// ErrLastPlatformAdmin if it would leave the platform account with no
// provider that can grant admin, and, with ExclusiveIssuer, ErrIssuerInUse.
func (s *Store) UpdateIdentityProvider(
	ctx context.Context, accountID string, id int64, spec IdentityProviderSpec, opts ...ProviderOption,
) (*IdentityProvider, error) {
	if err := validateProvider(accountID, spec); err != nil {
		return nil, fmt.Errorf("updating identity provider %d in account %q: %w", id, accountID, err)
	}

	claims, err := encodeRoleClaims(spec.RoleClaims)
	if err != nil {
		return nil, fmt.Errorf("updating identity provider %d in account %q: %w", id, accountID, err)
	}

	var row dbq.IdentityProvider
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		if err := requireActiveAccount(ctx, q, accountID); err != nil {
			return err
		}

		cur, err := q.GetIdentityProviderForUpdate(ctx, dbq.GetIdentityProviderForUpdateParams{AccountID: accountID, ID: id})
		if err != nil {
			return err
		}

		// Only moving to a new issuer can attach the account to another's.
		exclusive := resolveOptions(opts).exclusiveIssuer && spec.Issuer != cur.Issuer
		if err := lockIssuer(ctx, q, accountID, spec.Issuer, exclusive); err != nil {
			return err
		}

		row, err = q.UpdateIdentityProvider(ctx, dbq.UpdateIdentityProviderParams{
			AccountID:        accountID,
			ID:               id,
			Issuer:           spec.Issuer,
			Audience:         spec.Audience,
			RequireRoleClaim: spec.RequireRoleClaim,
			RoleClaims:       claims,
		})
		if err != nil {
			return err
		}

		return requirePlatformAdmin(ctx, q, accountID)
	}); err != nil {
		return nil, fmt.Errorf("updating identity provider %d in account %q: %w", id, accountID, mapProviderError(err))
	}

	return identityProviderFromRow(row)
}

// IssuerRegistrations returns a registration for every identity provider of
// an active account, so the Store can be an identity.IssuerSource. A provider
// whose stored role claims can't be decoded fails the whole call, so a bad row
// is never half-loaded.
func (s *Store) IssuerRegistrations(ctx context.Context) ([]identity.IssuerRegistration, error) {
	rows, err := s.q.ListActiveIdentityProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing issuer registrations: %w", err)
	}

	regs := make([]identity.IssuerRegistration, 0, len(rows))
	for _, row := range rows {
		p, err := identityProviderFromRow(row)
		if err != nil {
			return nil, fmt.Errorf("listing issuer registrations: %w", err)
		}

		regs = append(regs, identity.IssuerRegistration{
			Issuer:           p.Issuer,
			Audience:         p.Audience,
			AccountID:        p.AccountID,
			RequireRoleClaim: p.RequireRoleClaim,
			RoleClaims:       p.RoleClaims,
		})
	}

	return regs, nil
}

// requirePlatformAdmin returns ErrLastPlatformAdmin if accountID is the
// platform account and, as of q's transaction, none of its providers has a
// role claim granting RoleAdmin. Callers lock the platform account's row
// first, so concurrent changes can't each leave the other's provider as the
// last admin. Any other account passes.
func requirePlatformAdmin(ctx context.Context, q *dbq.Queries, accountID string) error {
	if accountID != identity.PlatformAccountID {
		return nil
	}

	rows, err := q.ListIdentityProviders(ctx, accountID)
	if err != nil {
		return fmt.Errorf("listing the platform account's identity providers: %w", err)
	}

	for _, row := range rows {
		claims, err := decodeRoleClaims(row.RoleClaims)
		if err != nil {
			return fmt.Errorf("reading identity provider %d: %w", row.ID, err)
		}

		for _, c := range claims {
			if c.Role == identity.RoleAdmin {
				return nil
			}
		}
	}

	return ErrLastPlatformAdmin
}

// requireActiveAccount locks the account and returns pgx.ErrNoRows if it
// doesn't exist or ErrAccountDeleted if it's deleted.
func requireActiveAccount(ctx context.Context, q *dbq.Queries, accountID string) error {
	acct, err := q.GetAccountForUpdate(ctx, accountID)
	if err != nil {
		return err
	}

	if acct.DeletedAt != nil {
		return ErrAccountDeleted
	}

	return nil
}

// lockIssuer takes the issuer's advisory lock for the rest of the
// transaction, so concurrent writes for one issuer run one at a time and a
// check made under it still holds when the write commits. Every provider
// write takes it, exclusive or not, so a write without ExclusiveIssuer can't
// slip in between an exclusive write's check and its insert. With
// exclusive it then returns ErrIssuerInUse if another account registers the
// issuer.
//
// Callers lock the account row first, so locks are always taken in the same
// order.
func lockIssuer(ctx context.Context, q *dbq.Queries, accountID, issuer string, exclusive bool) error {
	if err := q.LockIssuer(ctx, issuer); err != nil {
		return fmt.Errorf("locking issuer %q: %w", issuer, err)
	}

	if !exclusive {
		return nil
	}

	used, err := q.IssuerUsedByOtherAccount(ctx, dbq.IssuerUsedByOtherAccountParams{Issuer: issuer, AccountID: accountID})
	if err != nil {
		return fmt.Errorf("checking who registers issuer %q: %w", issuer, err)
	}

	if used {
		return ErrIssuerInUse
	}

	return nil
}

// resolveOptions applies opts to the defaults.
func resolveOptions(opts []ProviderOption) providerOptions {
	var o providerOptions
	for _, opt := range opts {
		opt(&o)
	}

	return o
}

// validateProvider returns an error wrapping ErrInvalidProvider unless the
// issuer store would load spec as a registration for accountID. Loads are all
// or nothing, so one bad row would stop every account's providers from
// reloading.
func validateProvider(accountID string, spec IdentityProviderSpec) error {
	err := identity.ValidateIssuerRegistration(identity.IssuerRegistration{
		Issuer:           spec.Issuer,
		Audience:         spec.Audience,
		AccountID:        accountID,
		RequireRoleClaim: spec.RequireRoleClaim,
		RoleClaims:       spec.RoleClaims,
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidProvider, err)
	}

	return nil
}

// mapProviderError converts the database errors callers care about to the
// store's sentinel errors, and returns anything else as it is.
func mapProviderError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == providerIssuerAudienceKey {
		return ErrProviderTaken
	}

	return err
}

// identityProviderFromRow converts a generated row to an IdentityProvider. It
// fails if the stored role claims can't be decoded.
func identityProviderFromRow(row dbq.IdentityProvider) (*IdentityProvider, error) {
	claims, err := decodeRoleClaims(row.RoleClaims)
	if err != nil {
		return nil, fmt.Errorf("reading identity provider %d: %w", row.ID, err)
	}

	return &IdentityProvider{
		ID:               row.ID,
		AccountID:        row.AccountID,
		Issuer:           row.Issuer,
		Audience:         row.Audience,
		RequireRoleClaim: row.RequireRoleClaim,
		RoleClaims:       claims,
		CreatedAt:        row.CreatedAt,
		UpdatedAt:        row.UpdatedAt,
	}, nil
}

// encodeRoleClaims encodes claims as the JSON array stored in role_claims.
// Only RoleMember and RoleAdmin can be granted by a claim.
func encodeRoleClaims(claims []identity.RoleClaim) ([]byte, error) {
	out := make([]roleClaimJSON, 0, len(claims))
	for _, c := range claims {
		var role string
		switch c.Role {
		case identity.RoleMember:
			role = roleNameMember
		case identity.RoleAdmin:
			role = roleNameAdmin
		default:
			return nil, fmt.Errorf("role claim %q=%q grants role %d, but claims can only grant member or admin",
				c.Name, c.Value, c.Role)
		}

		out = append(out, roleClaimJSON{Name: c.Name, Value: c.Value, Role: role})
	}

	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding role claims: %w", err)
	}

	return b, nil
}

// decodeRoleClaims is the inverse of encodeRoleClaims. An unknown role name is
// an error rather than a default, so a bad row can never grant a role by
// accident.
func decodeRoleClaims(data []byte) ([]identity.RoleClaim, error) {
	var stored []roleClaimJSON
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("decoding role claims: %w", err)
	}

	var claims []identity.RoleClaim
	for _, c := range stored {
		var role identity.Role
		switch c.Role {
		case roleNameMember:
			role = identity.RoleMember
		case roleNameAdmin:
			role = identity.RoleAdmin
		default:
			return nil, fmt.Errorf("role claim %q=%q has unknown role %q", c.Name, c.Value, c.Role)
		}

		claims = append(claims, identity.RoleClaim{Name: c.Name, Value: c.Value, Role: role})
	}

	return claims, nil
}
