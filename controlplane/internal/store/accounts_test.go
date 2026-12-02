package store_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestCreateAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)

	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	require.NoError(t, identity.ValidateAccountID(acct.ID))
	require.Equal(t, "Acme", acct.Name)
	require.False(t, acct.CreatedAt.IsZero())
	require.Equal(t, acct.CreatedAt, acct.UpdatedAt)
	require.Nil(t, acct.DeletedAt)

	other, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err, "names aren't unique")
	require.NotEqual(t, acct.ID, other.ID)
}

func TestDeleteAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	deleted, err := s.DeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err)
	require.Equal(t, acct.ID, deleted.ID)
	require.NotNil(t, deleted.DeletedAt)
	require.Equal(t, *deleted.DeletedAt, deleted.UpdatedAt)

	again, err := s.DeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err, "deleting a deleted account is a no-op")
	require.Equal(t, deleted, again)

	_, err = s.DeleteAccount(t.Context(), "nosuchacct")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestUndeleteAccount(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	same, err := s.UndeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err, "undeleting an active account is a no-op")
	require.Equal(t, acct, same)

	deleted, err := s.DeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err)

	restored, err := s.UndeleteAccount(t.Context(), acct.ID)
	require.NoError(t, err)
	require.Nil(t, restored.DeletedAt)
	require.False(t, restored.UpdatedAt.Before(deleted.UpdatedAt))
	require.Equal(t, acct.CreatedAt, restored.CreatedAt)

	_, err = s.UndeleteAccount(t.Context(), "nosuchacct")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestUpdateAccountName(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)

	t.Run("an active account is renamed", func(t *testing.T) {
		updated, err := s.UpdateAccountName(t.Context(), acct.ID, "Acme Corp")
		require.NoError(t, err)
		require.Equal(t, acct.ID, updated.ID)
		require.Equal(t, "Acme Corp", updated.Name)
		require.Equal(t, acct.CreatedAt, updated.CreatedAt)
		require.False(t, updated.UpdatedAt.Before(acct.UpdatedAt))
	})

	t.Run("a deleted account can't be renamed", func(t *testing.T) {
		gone, err := s.CreateAccount(t.Context(), "Gone")
		require.NoError(t, err)
		_, err = s.DeleteAccount(t.Context(), gone.ID)
		require.NoError(t, err)

		_, err = s.UpdateAccountName(t.Context(), gone.ID, "Back")
		require.ErrorIs(t, err, store.ErrAccountDeleted)
	})

	t.Run("an unknown account isn't found", func(t *testing.T) {
		_, err := s.UpdateAccountName(t.Context(), "nosuchacct", "Nope")
		require.ErrorIs(t, err, store.ErrNotFound)
	})
}

func TestAccountChangesRacingAnotherChange(t *testing.T) {
	t.Parallel()

	// Each case's change blocks on the row lock another transaction holds
	// while it makes the same change, then must report the row as that
	// transaction left it.
	tests := []struct {
		name    string
		deleted bool   // whether the account starts deleted
		other   string // the competing change, with the account ID as $1
		change  func(context.Context, *store.Store, string) (*store.Account, error)
		wantErr error                            // set when the change must fail
		check   func(*testing.T, *store.Account) // when it must succeed
	}{
		{
			name:  "a delete racing another delete returns the account deleted",
			other: "UPDATE accounts SET deleted_at = now(), updated_at = now() WHERE id = $1",
			change: func(ctx context.Context, s *store.Store, id string) (*store.Account, error) {
				return s.DeleteAccount(ctx, id)
			},
			check: func(t *testing.T, a *store.Account) {
				require.NotNil(t, a.DeletedAt, "returned the account as active, but it's deleted")
			},
		},
		{
			name:    "an undelete racing another undelete returns the account active",
			deleted: true,
			other:   "UPDATE accounts SET deleted_at = NULL, updated_at = now() WHERE id = $1",
			change: func(ctx context.Context, s *store.Store, id string) (*store.Account, error) {
				return s.UndeleteAccount(ctx, id)
			},
			check: func(t *testing.T, a *store.Account) {
				require.Nil(t, a.DeletedAt, "returned the account as deleted, but it's active")
			},
		},
		{
			name:  "a rename racing a delete is refused because the account is deleted",
			other: "UPDATE accounts SET deleted_at = now(), updated_at = now() WHERE id = $1",
			change: func(ctx context.Context, s *store.Store, id string) (*store.Account, error) {
				return s.UpdateAccountName(ctx, id, "Acme Corp")
			},
			wantErr: store.ErrAccountDeleted,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			url := storetest.NewDatabase(t)
			s := storetest.OpenStore(t, url)
			_, err := s.Migrate(t.Context())
			require.NoError(t, err)
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)
			if tt.deleted {
				_, err = s.DeleteAccount(t.Context(), acct.ID)
				require.NoError(t, err)
			}

			tx, err := connect(t, url).Begin(t.Context())
			require.NoError(t, err)
			_, err = tx.Exec(t.Context(), tt.other, acct.ID)
			require.NoError(t, err)

			type result struct {
				acct *store.Account
				err  error
			}
			done := make(chan result, 1)
			go func() {
				a, err := tt.change(t.Context(), s, acct.ID)
				done <- result{a, err}
			}()

			// Commit only once the change is blocked on the row lock, so it's
			// racing the other transaction rather than running after it.
			waitForLockWaiter(t, url)
			require.NoError(t, tx.Commit(t.Context()))

			res := <-done
			if tt.wantErr != nil {
				require.ErrorIs(t, res.err, tt.wantErr)
				return
			}
			require.NoError(t, res.err)
			tt.check(t, res.acct)
		})
	}
}

func TestWithAccount(t *testing.T) {
	t.Parallel()

	t.Run("runs fn for an active account", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)

		called := false
		require.NoError(t, s.WithAccount(t.Context(), acct.ID, true, func(context.Context) error {
			called = true
			return nil
		}))
		require.True(t, called)
	})

	t.Run("an unknown account is not found", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)

		called := false
		err := s.WithAccount(t.Context(), "nosuchacct", false, func(context.Context) error {
			called = true
			return nil
		})
		require.ErrorIs(t, err, store.ErrNotFound)
		require.False(t, called)
	})

	t.Run("a deleted account is refused when it must be active", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		_, err = s.DeleteAccount(t.Context(), acct.ID)
		require.NoError(t, err)

		called := false
		err = s.WithAccount(t.Context(), acct.ID, true, func(context.Context) error {
			called = true
			return nil
		})
		require.ErrorIs(t, err, store.ErrAccountDeleted)
		require.False(t, called)
	})

	t.Run("a deleted account is allowed for reads", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)
		_, err = s.DeleteAccount(t.Context(), acct.ID)
		require.NoError(t, err)

		called := false
		require.NoError(t, s.WithAccount(t.Context(), acct.ID, false, func(context.Context) error {
			called = true
			return nil
		}))
		require.True(t, called)
	})

	t.Run("fn's error is returned", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)

		boom := errors.New("boom")
		err = s.WithAccount(t.Context(), acct.ID, true, func(context.Context) error { return boom })
		require.Equal(t, boom, err)
	})

	// This uses wall-clock intervals rather than testing/synctest because
	// pgx does network I/O, which synctest bubbles don't support.
	t.Run("writes for one account are serialized", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		acct, err := s.CreateAccount(t.Context(), "Acme")
		require.NoError(t, err)

		type interval struct{ start, end time.Time }

		var (
			mu        sync.Mutex
			intervals []interval
			wg        sync.WaitGroup
		)

		for range 2 {
			wg.Go(func() {
				err := s.WithAccount(t.Context(), acct.ID, true, func(context.Context) error {
					start := time.Now()
					time.Sleep(50 * time.Millisecond)

					mu.Lock()
					defer mu.Unlock()
					intervals = append(intervals, interval{start, time.Now()})

					return nil
				})
				require.NoError(t, err)
			})
		}

		wg.Wait()

		require.Len(t, intervals, 2)
		first, second := intervals[0], intervals[1]
		if second.start.Before(first.start) {
			first, second = second, first
		}
		require.False(t, second.start.Before(first.end), "the second fn started before the first finished")
	})
}

func TestListActiveAccountIDs(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	storetest.Bootstrap(t, s)

	keep, err := s.CreateAccount(t.Context(), "Keep")
	require.NoError(t, err)
	gone, err := s.CreateAccount(t.Context(), "Gone")
	require.NoError(t, err)
	other, err := s.CreateAccount(t.Context(), "Other")
	require.NoError(t, err)
	_, err = s.DeleteAccount(t.Context(), gone.ID)
	require.NoError(t, err)

	ids, err := s.ListActiveAccountIDs(t.Context())
	require.NoError(t, err)

	want := []string{identity.PlatformAccountID, keep.ID, other.ID}
	slices.Sort(want)
	require.Equal(t, want, ids)
}

func TestGetAccount(t *testing.T) {
	t.Parallel()

	t.Run("GetAccount returns active and deleted accounts", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		active, err := s.CreateAccount(t.Context(), "Active")
		require.NoError(t, err)
		gone, err := s.CreateAccount(t.Context(), "Gone")
		require.NoError(t, err)
		gone, err = s.DeleteAccount(t.Context(), gone.ID)
		require.NoError(t, err)

		got, err := s.GetAccount(t.Context(), active.ID)
		require.NoError(t, err)
		require.Equal(t, active, got)

		got, err = s.GetAccount(t.Context(), gone.ID)
		require.NoError(t, err)
		require.Equal(t, gone, got)
		require.NotNil(t, got.DeletedAt)
	})

	t.Run("GetAccount of an unknown ID is ErrNotFound", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)

		_, err := s.GetAccount(t.Context(), "nosuchacct")
		require.ErrorIs(t, err, store.ErrNotFound)
	})
}

func TestListAccounts(t *testing.T) {
	t.Parallel()

	// createAccounts makes n accounts and returns their IDs, sorted.
	createAccounts := func(t *testing.T, s *store.Store, n int) []string {
		t.Helper()

		ids := make([]string, 0, n)
		for range n {
			acct, err := s.CreateAccount(t.Context(), "Acme")
			require.NoError(t, err)
			ids = append(ids, acct.ID)
		}

		slices.Sort(ids)
		return ids
	}

	idsOf := func(accts []*store.Account) []string {
		ids := make([]string, 0, len(accts))
		for _, a := range accts {
			ids = append(ids, a.ID)
		}

		return ids
	}

	t.Run("ListAccounts pages in ID order", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		want := createAccounts(t, s, 5)

		var got [][]string
		after := ""
		for {
			page, err := s.ListAccounts(t.Context(), store.ListAccountsParams{After: after, Limit: 2})
			require.NoError(t, err)
			if len(page) == 0 {
				break
			}

			got = append(got, idsOf(page))
			after = page[len(page)-1].ID
		}

		require.Equal(t, [][]string{want[0:2], want[2:4], want[4:5]}, got)
	})

	t.Run("ListAccounts skips deleted accounts unless asked", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)
		storetest.Bootstrap(t, s)
		ids := createAccounts(t, s, 2)
		_, err := s.DeleteAccount(t.Context(), ids[0])
		require.NoError(t, err)

		active, err := s.ListAccounts(t.Context(), store.ListAccountsParams{Limit: 10})
		require.NoError(t, err)
		wantActive := []string{identity.PlatformAccountID, ids[1]}
		slices.Sort(wantActive)
		require.Equal(t, wantActive, idsOf(active))

		all, err := s.ListAccounts(t.Context(), store.ListAccountsParams{Limit: 10, IncludeDeleted: true})
		require.NoError(t, err)
		wantAll := []string{identity.PlatformAccountID, ids[0], ids[1]}
		slices.Sort(wantAll)
		require.Equal(t, wantAll, idsOf(all))
	})

	t.Run("ListAccounts rejects a non-positive limit", func(t *testing.T) {
		t.Parallel()

		s := storetest.NewStore(t)

		for _, limit := range []int{0, -1} {
			_, err := s.ListAccounts(t.Context(), store.ListAccountsParams{Limit: limit})
			require.Error(t, err, "limit %d", limit)
		}
	})
}

// connect opens a connection to databaseURL that's closed when t finishes.
func connect(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	return conn
}

// waitForLockWaiter waits until some session on databaseURL's database is
// blocked waiting for a lock.
func waitForLockWaiter(t *testing.T, databaseURL string) {
	t.Helper()

	conn := connect(t, databaseURL)
	require.Eventually(t, func() bool {
		var waiting bool
		err := conn.QueryRow(t.Context(), `
			SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'
			)`).Scan(&waiting)
		require.NoError(t, err)
		return waiting
	}, 5*time.Second, 10*time.Millisecond, "nothing ever blocked on the row lock")
}
