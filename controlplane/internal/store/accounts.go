package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// accountIDAttempts bounds how many random IDs CreateAccount tries.
	// identity.NewAccountID's IDs are short, so collisions are possible but
	// several in a row mean something else is wrong.
	accountIDAttempts = 5

	// accountsPkey is the accounts primary key constraint, whose violation
	// means a generated ID collided.
	accountsPkey = "accounts_pkey"

	// uniqueViolation is Postgres's SQLSTATE for a unique constraint
	// violation.
	uniqueViolation = "23505"

	accountColumns = "id, name, created_at, updated_at, deleted_at"
)

// Account is a tenant: the control plane's record of an account.
type Account struct {
	// ID never changes; it appears in service account certificates.
	ID string

	// Name is for display; it isn't unique.
	Name string

	CreatedAt time.Time
	UpdatedAt time.Time

	// DeletedAt is nil while the account is active.
	DeletedAt *time.Time
}

// CreateAccount creates an active account named name with a new random ID.
func (s *Store) CreateAccount(ctx context.Context, name string) (*Account, error) {
	for range accountIDAttempts {
		id := identity.NewAccountID()
		acct, err := scanAccount(s.pool.QueryRow(ctx,
			`INSERT INTO accounts (id, name) VALUES ($1, $2) RETURNING `+accountColumns, id, name))

		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == accountsPkey {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("creating account: %w", err)
		}

		return acct, nil
	}

	return nil, fmt.Errorf("creating account: %d generated IDs were all taken", accountIDAttempts)
}

// DeleteAccount marks the account with the given ID deleted and returns it.
// Deleting a deleted account changes nothing and returns it as it is. It
// returns ErrNotFound if there's no such account.
func (s *Store) DeleteAccount(ctx context.Context, id string) (*Account, error) {
	// One statement, so a concurrent undelete can't land between "it's
	// already deleted" and reading the row back.
	acct, err := scanAccount(s.pool.QueryRow(ctx, `
		WITH deleted AS (
			UPDATE accounts SET deleted_at = now(), updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL
			RETURNING `+accountColumns+`
		)
		SELECT `+accountColumns+` FROM deleted
		UNION ALL
		SELECT `+accountColumns+` FROM accounts WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM deleted)`,
		id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("deleting account %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("deleting account %q: %w", id, err)
	}

	return acct, nil
}

// UpdateAccountName renames the active account with the given ID and returns
// it. It returns ErrAccountDeleted if the account is deleted, and ErrNotFound
// if there's no such account.
func (s *Store) UpdateAccountName(ctx context.Context, id, name string) (*Account, error) {
	var (
		acct    Account
		updated bool
	)
	// One statement, so the account can't be deleted or undeleted between the
	// update missing and reading back why.
	err := s.pool.QueryRow(ctx, `
		WITH updated AS (
			UPDATE accounts SET name = $2, updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL
			RETURNING `+accountColumns+`
		)
		SELECT `+accountColumns+`, true FROM updated
		UNION ALL
		SELECT `+accountColumns+`, false FROM accounts WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM updated)`,
		id, name).Scan(&acct.ID, &acct.Name, &acct.CreatedAt, &acct.UpdatedAt, &acct.DeletedAt, &updated)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, fmt.Errorf("updating account %q: %w", id, ErrNotFound)
	case err != nil:
		return nil, fmt.Errorf("updating account %q: %w", id, err)
	case !updated:
		return nil, fmt.Errorf("updating account %q: %w", id, ErrAccountDeleted)
	}

	return &acct, nil
}

// UndeleteAccount restores the deleted account with the given ID and returns
// it. Undeleting an active account changes nothing and returns it as it is.
// It returns ErrNotFound if there's no such account.
func (s *Store) UndeleteAccount(ctx context.Context, id string) (*Account, error) {
	// One statement for the same reason as DeleteAccount.
	acct, err := scanAccount(s.pool.QueryRow(ctx, `
		WITH restored AS (
			UPDATE accounts SET deleted_at = NULL, updated_at = now()
			WHERE id = $1 AND deleted_at IS NOT NULL
			RETURNING `+accountColumns+`
		)
		SELECT `+accountColumns+` FROM restored
		UNION ALL
		SELECT `+accountColumns+` FROM accounts WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM restored)`,
		id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("undeleting account %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("undeleting account %q: %w", id, err)
	}

	return acct, nil
}

// scanAccount reads one account row, selected as accountColumns.
func scanAccount(row pgx.Row) (*Account, error) {
	var a Account
	if err := row.Scan(&a.ID, &a.Name, &a.CreatedAt, &a.UpdatedAt, &a.DeletedAt); err != nil {
		return nil, err
	}

	return &a, nil
}
