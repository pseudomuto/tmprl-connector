package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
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
)

// Account is a tenant: the control plane's record of an account.
type Account struct {
	// ID never changes; it appears in site certificates.
	ID string

	// Name is for display; it isn't unique.
	Name string

	CreatedAt time.Time
	UpdatedAt time.Time

	// DeletedAt is nil while the account is active.
	DeletedAt *time.Time
}

// ListAccountsParams selects a page of accounts for ListAccounts.
type ListAccountsParams struct {
	// After is the last ID of the previous page; only IDs greater than it
	// are returned. Empty starts from the beginning.
	After string

	// Limit is the most accounts to return; it must be from 1 to
	// math.MaxInt32.
	Limit int

	// IncludeDeleted includes deleted accounts, which are skipped otherwise.
	IncludeDeleted bool
}

// CreateAccount creates an active account named name with a new random ID.
func (s *Store) CreateAccount(ctx context.Context, name string) (*Account, error) {
	for range accountIDAttempts {
		row, err := s.q.CreateAccount(ctx, dbq.CreateAccountParams{ID: identity.NewAccountID(), Name: name})

		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == accountsPkey {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("creating account: %w", err)
		}

		return accountFromRow(row), nil
	}

	return nil, fmt.Errorf("creating account: %d generated IDs were all taken", accountIDAttempts)
}

// DeleteAccount marks the account with the given ID deleted and returns it.
// Deleting a deleted account changes nothing and returns it as it is. It
// returns ErrNotFound if there's no such account, and ErrPlatformAccount for
// the platform account.
func (s *Store) DeleteAccount(ctx context.Context, id string) (*Account, error) {
	if id == identity.PlatformAccountID {
		return nil, fmt.Errorf("deleting account %q: %w", id, ErrPlatformAccount)
	}

	var acct dbq.Account
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		var err error
		if acct, err = q.GetAccountForUpdate(ctx, id); err != nil || acct.DeletedAt != nil {
			return err
		}

		acct, err = q.MarkAccountDeleted(ctx, id)
		return err
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("deleting account %q: %w", id, ErrNotFound)
		}

		return nil, fmt.Errorf("deleting account %q: %w", id, err)
	}

	return accountFromRow(acct), nil
}

// GetAccount returns the account with the given ID, deleted or not. It
// returns ErrNotFound if there's no such account.
func (s *Store) GetAccount(ctx context.Context, id string) (*Account, error) {
	row, err := s.q.GetAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("getting account %q: %w", id, ErrNotFound)
	}

	if err != nil {
		return nil, fmt.Errorf("getting account %q: %w", id, err)
	}

	return accountFromRow(row), nil
}

// ListAccounts returns up to p.Limit accounts with IDs greater than p.After,
// ordered by ID. Deleted accounts are included only if p.IncludeDeleted is
// set. A page shorter than p.Limit is the last one.
func (s *Store) ListAccounts(ctx context.Context, p ListAccountsParams) ([]*Account, error) {
	if p.Limit <= 0 || p.Limit > math.MaxInt32 {
		return nil, fmt.Errorf("listing accounts: limit must be from 1 to %d, got %d", math.MaxInt32, p.Limit)
	}

	rows, err := s.q.ListAccounts(ctx, dbq.ListAccountsParams{
		After:          p.After,
		IncludeDeleted: p.IncludeDeleted,
		Lim:            int32(p.Limit),
	})
	if err != nil {
		return nil, fmt.Errorf("listing accounts: %w", err)
	}

	accts := make([]*Account, 0, len(rows))
	for _, row := range rows {
		accts = append(accts, accountFromRow(row))
	}

	return accts, nil
}

// ListActiveAccountIDs returns the IDs of accounts that aren't deleted,
// sorted. It fits dex.ActiveAccounts.
func (s *Store) ListActiveAccountIDs(ctx context.Context) ([]string, error) {
	ids, err := s.q.ListActiveAccountIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing active accounts: %w", err)
	}

	return ids, nil
}

// UpdateAccountName renames the active account with the given ID and returns
// it. It returns ErrAccountDeleted if the account is deleted, and ErrNotFound
// if there's no such account.
func (s *Store) UpdateAccountName(ctx context.Context, id, name string) (*Account, error) {
	var acct dbq.Account
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		var err error
		if acct, err = q.GetAccountForUpdate(ctx, id); err != nil {
			return err
		}

		if acct.DeletedAt != nil {
			return ErrAccountDeleted
		}

		acct, err = q.SetAccountName(ctx, dbq.SetAccountNameParams{ID: id, Name: name})
		return err
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("updating account %q: %w", id, ErrNotFound)
		}

		return nil, fmt.Errorf("updating account %q: %w", id, err)
	}

	return accountFromRow(acct), nil
}

// UndeleteAccount restores the deleted account with the given ID and returns
// it. Undeleting an active account changes nothing and returns it as it is.
// It returns ErrNotFound if there's no such account.
func (s *Store) UndeleteAccount(ctx context.Context, id string) (*Account, error) {
	var acct dbq.Account
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		var err error
		if acct, err = q.GetAccountForUpdate(ctx, id); err != nil || acct.DeletedAt == nil {
			return err
		}

		acct, err = q.MarkAccountRestored(ctx, id)
		return err
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("undeleting account %q: %w", id, ErrNotFound)
		}

		return nil, fmt.Errorf("undeleting account %q: %w", id, err)
	}

	return accountFromRow(acct), nil
}

// WithAccount runs fn in a transaction holding accountID's row lock, so
// writes for one account are serialized, e.g. changes to its connectors in
// Dex. ErrNotFound if there's no such account; ErrAccountDeleted if it's
// deleted and requireActive is set. fn's error is returned as is.
func (s *Store) WithAccount(ctx context.Context, accountID string, requireActive bool,
	fn func(ctx context.Context) error) error {
	return s.inTx(ctx, func(q *dbq.Queries) error {
		acct, err := q.GetAccountForUpdate(ctx, accountID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("locking account %q: %w", accountID, ErrNotFound)
		}

		if err != nil {
			return fmt.Errorf("locking account %q: %w", accountID, err)
		}

		if requireActive && acct.DeletedAt != nil {
			return fmt.Errorf("locking account %q: %w", accountID, ErrAccountDeleted)
		}

		return fn(ctx)
	})
}

// accountFromRow converts a generated account row to an Account.
func accountFromRow(row dbq.Account) *Account {
	return &Account{
		ID:        row.ID,
		Name:      row.Name,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
		DeletedAt: row.DeletedAt,
	}
}
