package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// Bootstrap creates the platform account if it doesn't exist. It's safe to
// run repeatedly. It returns ErrAccountDeleted if the platform account is
// deleted. The platform's identity provider lives in Dex, so callers put it
// there themselves.
func (s *Store) Bootstrap(ctx context.Context) error {
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		if err := q.CreatePlatformAccount(ctx); err != nil {
			return err
		}

		acct, err := q.GetAccountForUpdate(ctx, identity.PlatformAccountID)
		if err != nil {
			return err
		}

		if acct.DeletedAt != nil {
			return ErrAccountDeleted
		}

		return nil
	}); err != nil {
		return fmt.Errorf("bootstrapping the platform account: %w", err)
	}

	return nil
}

// CheckBootstrapped returns an error wrapping ErrNotBootstrapped unless the
// platform account exists and is active.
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

	return nil
}
