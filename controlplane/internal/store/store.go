package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/pseudomuto/tmprl-connector/controlplane/db"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
)

// MigrationLockID is the Postgres advisory lock Migrate holds while it runs
// ("tmprlcp1" in ASCII). A migration job stuck waiting shows up in pg_locks
// as an advisory lock with this ID (split into classid/objid halves).
const MigrationLockID int64 = 0x746d70726c637031

var (
	// ErrAccountDeleted means the account exists but is deleted, so it can't
	// be changed until it's undeleted.
	ErrAccountDeleted = errors.New("account is deleted")

	// ErrInvalidProvider means an identity provider breaks a rule the
	// identity.IssuerStore enforces when it loads providers (see
	// identity.ValidateIssuerRegistration). The wrapped message says which.
	// Loads are all or nothing, so writing such a provider would stop every
	// account's providers from reloading.
	ErrInvalidProvider = errors.New("invalid identity provider")

	// ErrIssuerInUse means an exclusive write (see ExclusiveIssuer) named an
	// issuer that another account, deleted or not, already registers. Only
	// a write without that option, such as a global admin's, can share an
	// issuer across accounts.
	ErrIssuerInUse = errors.New("issuer is registered to another account")

	// ErrLastPlatformAdmin means a write would leave the platform account
	// with no identity provider that has an admin role claim, so nobody
	// could become a global admin again without `controlplane bootstrap`.
	ErrLastPlatformAdmin = errors.New("the platform account needs an identity provider that can grant admin")

	// ErrNotFound means the record asked for doesn't exist.
	ErrNotFound = errors.New("not found")

	// ErrNotBootstrapped means the platform account is missing, deleted, or
	// has no identity provider, so nobody can become a global admin. Run
	// `controlplane bootstrap`.
	ErrNotBootstrapped = errors.New("the platform account isn't bootstrapped")

	// ErrPlatformAccount means the operation isn't allowed on the platform
	// account, which holds the global admins' identity provider.
	ErrPlatformAccount = errors.New("the platform account can't be deleted")

	// ErrProviderTaken means another identity provider already uses the
	// issuer and audience. Tokens must match exactly one provider.
	ErrProviderTaken = errors.New("identity provider issuer and audience are already registered")

	// ErrSchemaOutdated means the database hasn't had every migration this
	// binary embeds applied. Run `controlplane migrate up`.
	ErrSchemaOutdated = errors.New("database schema is out of date")
)

// Store reads and writes the control plane's records. It's safe for
// concurrent use.
type Store struct {
	pool *pgxpool.Pool
	q    *dbq.Queries
}

// Open connects to the Postgres database at databaseURL (a postgres:// URL or
// key=value DSN) and checks it's reachable. It doesn't check or change the
// schema; see CheckSchema and Migrate.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("configuring database pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connecting to database: %w", err)
	}

	return &Store{pool: pool, q: dbq.New(pool)}, nil
}

// CheckSchema returns an error wrapping ErrSchemaOutdated unless every
// migration embedded in this binary has been applied. A database ahead of
// the binary (a newer release migrated it) passes, since migrations are
// meant to stay compatible with the release before them.
func (s *Store) CheckSchema(ctx context.Context) error {
	p, err := s.provider()
	if err != nil {
		return err
	}
	defer closeProvider(p)

	current, target, err := p.GetVersions(ctx)
	if err != nil {
		return fmt.Errorf("reading database schema version: %w", err)
	}

	if current < target {
		return fmt.Errorf("%w: database is at version %d, this binary needs %d; run `controlplane migrate up`",
			ErrSchemaOutdated, current, target)
	}

	return nil
}

// Close releases the store's connections. Calls in flight fail.
func (s *Store) Close() {
	s.pool.Close()
}

// Migrate applies every pending migration and returns the versions it
// applied, in order. It holds a Postgres advisory lock while it runs, so
// concurrent callers (several migration jobs, say) apply each migration once.
func (s *Store) Migrate(ctx context.Context) ([]int64, error) {
	p, err := s.provider()
	if err != nil {
		return nil, err
	}
	defer closeProvider(p)

	results, err := p.Up(ctx)
	if err != nil {
		return nil, fmt.Errorf("applying migrations: %w", err)
	}

	applied := make([]int64, 0, len(results))
	for _, r := range results {
		applied = append(applied, r.Source.Version)
	}

	return applied, nil
}

// inTx runs fn with queries in a new transaction, committing if fn returns
// nil and rolling back otherwise.
func (s *Store) inTx(ctx context.Context, fn func(q *dbq.Queries) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(s.q.WithTx(tx))
	})
}

// provider returns a goose provider over the embedded migrations. Closing it
// doesn't close the store's pool.
func (s *Store) provider() (*goose.Provider, error) {
	// Retry the lock every second for up to 5 minutes, so a job queued behind
	// another starts promptly once it finishes.
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(MigrationLockID), lock.WithLockTimeout(1, 300))
	if err != nil {
		return nil, fmt.Errorf("creating migration lock: %w", err)
	}

	p, err := goose.NewProvider(goose.DialectPostgres, stdlib.OpenDBFromPool(s.pool), db.Migrations,
		goose.WithSessionLocker(locker))
	if err != nil {
		return nil, fmt.Errorf("loading migrations: %w", err)
	}

	return p, nil
}

// closeProvider closes a provider from Store.provider. Its error is
// discarded: closing only releases the database/sql wrapper, which holds no
// connections of its own (they all belong to the store's pool).
func closeProvider(p *goose.Provider) {
	_ = p.Close()
}
