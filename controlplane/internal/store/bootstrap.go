package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// Bootstrap creates the platform account if it doesn't exist and sets its
// identity provider to spec, updating the provider already registered for
// the same issuer and audience. It's safe to run repeatedly. It returns
// ErrInvalidProvider if the issuer store couldn't load spec,
// ErrAccountDeleted if the platform account is deleted, and ErrProviderTaken
// if another account registers the issuer and audience.
//
// It doesn't check that spec can grant admin; callers decide what a usable
// platform provider looks like.
func (s *Store) Bootstrap(ctx context.Context, spec IdentityProviderSpec) (*IdentityProvider, error) {
	if err := validateProvider(identity.PlatformAccountID, spec); err != nil {
		return nil, fmt.Errorf("bootstrapping the platform account: %w", err)
	}

	claims, err := encodeRoleClaims(spec.RoleClaims)
	if err != nil {
		return nil, fmt.Errorf("bootstrapping the platform account: %w", err)
	}

	var row dbq.IdentityProvider
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		if err := q.CreatePlatformAccount(ctx); err != nil {
			return err
		}

		if err := requireActiveAccount(ctx, q, identity.PlatformAccountID); err != nil {
			return err
		}

		if err := lockIssuer(ctx, q, identity.PlatformAccountID, spec.Issuer, false); err != nil {
			return err
		}

		var err error
		row, err = q.UpsertPlatformIdentityProvider(ctx, dbq.UpsertPlatformIdentityProviderParams{
			Issuer:           spec.Issuer,
			Audience:         spec.Audience,
			RequireRoleClaim: spec.RequireRoleClaim,
			RoleClaims:       claims,
		})
		return err
	}); err != nil {
		// The upsert returns no row when another account owns the pair.
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrProviderTaken
		}

		return nil, fmt.Errorf("bootstrapping the platform account: %w", mapProviderError(err))
	}

	return identityProviderFromRow(row)
}

// CheckBootstrapped returns an error wrapping ErrNotBootstrapped unless the
// platform account exists, is active, and has an identity provider. Without
// one nobody can become a global admin.
func (s *Store) CheckBootstrapped(ctx context.Context) error {
	// There's no plain read query for accounts; outside a transaction the
	// FOR UPDATE lock is released as soon as the statement ends.
	acct, err := s.q.GetAccountForUpdate(ctx, identity.PlatformAccountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: the platform account doesn't exist; run `controlplane bootstrap`", ErrNotBootstrapped)
	}

	if err != nil {
		return fmt.Errorf("checking the platform account: %w", err)
	}

	if acct.DeletedAt != nil {
		return fmt.Errorf("%w: the platform account is deleted", ErrNotBootstrapped)
	}

	n, err := s.q.CountIdentityProviders(ctx, identity.PlatformAccountID)
	if err != nil {
		return fmt.Errorf("counting the platform account's identity providers: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("%w: the platform account has no identity provider; run `controlplane bootstrap`",
			ErrNotBootstrapped)
	}

	return nil
}
