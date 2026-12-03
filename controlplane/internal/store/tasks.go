package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
)

const (
	// TaskDeliveryDeadline is how long a task may wait for its site to
	// accept it. ExpireTask refuses to expire a task sooner.
	TaskDeliveryDeadline = 7 * 24 * time.Hour

	// The states a task moves through. BLOCKED and PENDING are the waiting
	// states: the task isn't with the site yet. The rest are set by the
	// site's workflow as the task progresses (see the transition methods for
	// what the store itself allows).
	TaskBlocked   TaskState = "BLOCKED"
	TaskPending   TaskState = "PENDING"
	TaskAccepted  TaskState = "ACCEPTED"
	TaskRunning   TaskState = "RUNNING"
	TaskSucceeded TaskState = "SUCCEEDED"
	TaskFailed    TaskState = "FAILED"
	TaskCancelled TaskState = "CANCELLED"
	TaskExpired   TaskState = "EXPIRED"

	// taskExpiredReason is the reason ExpireTask records.
	taskExpiredReason = "not accepted within 7 days"

	// foreignKeyViolation is Postgres's SQLSTATE for a foreign key violation.
	foreignKeyViolation = "23503"
)

var (
	// ErrInvalidCursor means a TaskCursor's ID isn't a task ID, so it can't
	// mark a position in ListTasks's order.
	ErrInvalidCursor = errors.New("invalid task cursor")

	// ErrInvalidTransition means a task isn't in a state the requested
	// change can start from, or the change isn't one the store allows. The
	// store is the authority on the task state machine, so callers can't
	// skip it.
	ErrInvalidTransition = errors.New("invalid task state transition")

	// taskIDPattern matches a canonical task ID.
	taskIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type (
	// TaskState is where a task is in its life.
	TaskState string

	// TaskPermission is one Kubernetes RBAC rule a task's Job needs. It's
	// stored as JSON, so the tags are part of the format.
	TaskPermission struct {
		Verb     string `json:"verb"`
		Group    string `json:"group,omitempty"`
		Resource string `json:"resource"`
		Name     string `json:"name,omitempty"`
	}

	// NewTask is what CreateTask needs to create a task.
	NewTask struct {
		AccountID, SiteID, Kind string
		Params, Manifest        json.RawMessage
		Images                  []string
		Permissions             []TaskPermission
		CreatedBy               string
		CreatedByEmail          string

		// Retention is how long the site keeps the finished Job, or nil for
		// the site's default.
		Retention *time.Duration
	}

	// Task is a Kubernetes Job an account's site has been asked to run.
	Task struct {
		AccountID, SiteID, ID, Kind string
		Params, Manifest            json.RawMessage
		Images                      []string
		Permissions                 []TaskPermission
		State                       TaskState
		StateReason                 string
		CreatedBy                   string
		CreatedByEmail              string

		// Retention is nil when the site's default applies.
		Retention *time.Duration

		CreatedAt time.Time
		UpdatedAt time.Time

		// FinishedAt is nil until the task reaches a finished state.
		FinishedAt *time.Time
	}

	// TaskFilter selects a page of tasks for ListTasks.
	TaskFilter struct {
		// SiteID limits the tasks to one site; empty means every site.
		SiteID string

		// State limits the tasks to one state; empty means every state.
		State TaskState

		// After is the last task of the previous page, or nil for the first
		// page.
		After *TaskCursor

		// Limit is the most tasks to return; it must be from 1 to
		// math.MaxInt32.
		Limit int
	}

	// TaskCursor marks a position in ListTasks's order: the CreatedAt and ID
	// of the last task on a page.
	TaskCursor struct {
		CreatedAt time.Time
		ID        string
	}
)

// Finished reports whether s is a final state: a task in it never changes
// again.
func (s TaskState) Finished() bool {
	switch s {
	case TaskSucceeded, TaskFailed, TaskCancelled, TaskExpired:
		return true
	default:
		return false
	}
}

// CancelTask moves accountID's task from BLOCKED or PENDING to CANCELLED. It
// returns ErrInvalidTransition from any other state, and ErrNotFound if the
// account has no such task.
func (s *Store) CancelTask(ctx context.Context, accountID, id string) (*Task, error) {
	return s.transitionTask(ctx, "cancelling", accountID, id, func(q *dbq.Queries, cur dbq.Task) (dbq.Task, error) {
		if !isWaiting(TaskState(cur.State)) {
			return dbq.Task{}, invalidTransition(cur.State, TaskCancelled)
		}

		return q.SetTaskFinished(ctx, dbq.SetTaskFinishedParams{
			AccountID: accountID, ID: id, State: string(TaskCancelled),
		})
	})
}

// CreateTask creates a BLOCKED task for a site of the active account
// t.AccountID. It returns ErrNotFound if there's no such account or site, and
// ErrAccountDeleted if the account is deleted.
func (s *Store) CreateTask(ctx context.Context, t NewTask) (*Task, error) {
	perms := t.Permissions
	if perms == nil {
		perms = []TaskPermission{}
	}

	permissions, err := json.Marshal(perms)
	if err != nil {
		return nil, fmt.Errorf("creating task: encoding permissions: %w", err)
	}

	images := t.Images
	if images == nil {
		images = []string{}
	}

	params := dbq.CreateTaskParams{
		AccountID:      t.AccountID,
		SiteID:         t.SiteID,
		Kind:           t.Kind,
		Params:         t.Params,
		Manifest:       t.Manifest,
		Images:         images,
		Permissions:    permissions,
		CreatedBy:      t.CreatedBy,
		CreatedByEmail: t.CreatedByEmail,
	}
	if t.Retention != nil {
		params.Retention = pgtype.Interval{Microseconds: t.Retention.Microseconds(), Valid: true}
	}

	var row dbq.Task
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		acct, err := q.GetAccountForUpdate(ctx, t.AccountID)
		if err != nil {
			return err
		}

		if acct.DeletedAt != nil {
			return ErrAccountDeleted
		}

		row, err = q.CreateTask(ctx, params)
		return err
	}); err != nil {
		var pgErr *pgconn.PgError
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, fmt.Errorf("creating task: account %q: %w", t.AccountID, ErrNotFound)
		case errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation:
			return nil, fmt.Errorf("creating task: site %q: %w", t.SiteID, ErrNotFound)
		default:
			return nil, fmt.Errorf("creating task: %w", err)
		}
	}

	return taskFromRow(row)
}

// ExpireTask moves accountID's task from BLOCKED or PENDING to EXPIRED, but
// only once TaskDeliveryDeadline has passed since it was created, judged by
// now. It returns ErrInvalidTransition otherwise, and ErrNotFound if the
// account has no such task.
func (s *Store) ExpireTask(ctx context.Context, accountID, id string, now time.Time) (*Task, error) {
	return s.transitionTask(ctx, "expiring", accountID, id, func(q *dbq.Queries, cur dbq.Task) (dbq.Task, error) {
		if !isWaiting(TaskState(cur.State)) {
			return dbq.Task{}, invalidTransition(cur.State, TaskExpired)
		}

		if due := cur.CreatedAt.Add(TaskDeliveryDeadline); now.Before(due) {
			return dbq.Task{}, fmt.Errorf("%w: %s task isn't due to expire until %s",
				ErrInvalidTransition, cur.State, due.UTC().Format(time.RFC3339))
		}

		return q.SetTaskFinished(ctx, dbq.SetTaskFinishedParams{
			AccountID: accountID, ID: id, State: string(TaskExpired), StateReason: taskExpiredReason,
		})
	})
}

// FailTask moves accountID's BLOCKED task to FAILED with the given reason,
// for a task whose workflow couldn't be started. It returns
// ErrInvalidTransition from any other state, and ErrNotFound if the account
// has no such task.
func (s *Store) FailTask(ctx context.Context, accountID, id, reason string) (*Task, error) {
	return s.transitionTask(ctx, "failing", accountID, id, func(q *dbq.Queries, cur dbq.Task) (dbq.Task, error) {
		if TaskState(cur.State) != TaskBlocked {
			return dbq.Task{}, invalidTransition(cur.State, TaskFailed)
		}

		return q.SetTaskFinished(ctx, dbq.SetTaskFinishedParams{
			AccountID: accountID, ID: id, State: string(TaskFailed), StateReason: reason,
		})
	})
}

// GetTask returns accountID's task with the given ID. It returns ErrNotFound
// if the account has no such task, which includes an ID that isn't a UUID.
func (s *Store) GetTask(ctx context.Context, accountID, id string) (*Task, error) {
	if !validTaskID(id) {
		return nil, fmt.Errorf("getting task %q: %w", id, ErrNotFound)
	}

	row, err := s.q.GetTask(ctx, dbq.GetTaskParams{AccountID: accountID, ID: id})
	if err != nil {
		return nil, taskError(err, "getting", id)
	}

	return taskFromRow(row)
}

// ListTasks returns up to f.Limit of accountID's tasks, newest first (by
// creation time, then ID, both descending), strictly after f.After. A page
// shorter than f.Limit is the last one.
func (s *Store) ListTasks(ctx context.Context, accountID string, f TaskFilter) ([]*Task, error) {
	if f.Limit <= 0 || f.Limit > math.MaxInt32 {
		return nil, fmt.Errorf("listing tasks: limit must be from 1 to %d, got %d", math.MaxInt32, f.Limit)
	}

	params := dbq.ListTasksParams{
		AccountID: accountID,
		SiteID:    f.SiteID,
		State:     string(f.State),
		Lim:       int32(f.Limit),
	}
	if f.After != nil {
		if !validTaskID(f.After.ID) {
			return nil, fmt.Errorf("listing tasks: cursor ID %q isn't a task ID: %w", f.After.ID, ErrInvalidCursor)
		}

		// The ID is already checked, so Scan can't fail.
		if err := params.AfterID.Scan(f.After.ID); err != nil {
			return nil, fmt.Errorf("listing tasks: cursor ID %q: %w", f.After.ID, ErrInvalidCursor)
		}

		params.HasAfter = true
		params.AfterCreatedAt = f.After.CreatedAt
	}

	rows, err := s.q.ListTasks(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("listing tasks: %w", err)
	}

	tasks := make([]*Task, 0, len(rows))
	for _, row := range rows {
		task, err := taskFromRow(row)
		if err != nil {
			return nil, err
		}

		tasks = append(tasks, task)
	}

	return tasks, nil
}

// ListUnfinishedTaskIDs returns the IDs of accountID's tasks for the site
// that aren't in a finished state.
func (s *Store) ListUnfinishedTaskIDs(ctx context.Context, accountID, siteID string) ([]string, error) {
	ids, err := s.q.ListUnfinishedTaskIDs(ctx, dbq.ListUnfinishedTaskIDsParams{AccountID: accountID, SiteID: siteID})
	if err != nil {
		return nil, fmt.Errorf("listing unfinished tasks of site %q: %w", siteID, err)
	}

	if ids == nil {
		ids = []string{}
	}

	return ids, nil
}

// SetTaskWaitState sets a BLOCKED or PENDING task of accountID to BLOCKED or
// PENDING, with the reason it's there. Writing the state and reason it
// already has changes nothing, not even UpdatedAt. It returns
// ErrInvalidTransition if state or the task's current state is anything
// else, and ErrNotFound if the account has no such task.
func (s *Store) SetTaskWaitState(ctx context.Context, accountID, id string, state TaskState,
	reason string) (*Task, error) {
	return s.transitionTask(ctx, "updating", accountID, id, func(q *dbq.Queries, cur dbq.Task) (dbq.Task, error) {
		if !isWaiting(state) || !isWaiting(TaskState(cur.State)) {
			return dbq.Task{}, invalidTransition(cur.State, state)
		}

		if cur.State == string(state) && cur.StateReason == reason {
			return cur, nil
		}

		return q.SetTaskWaitState(ctx, dbq.SetTaskWaitStateParams{
			AccountID: accountID, ID: id, State: string(state), StateReason: reason,
		})
	})
}

// transitionTask runs a state change on accountID's task in a transaction
// holding the task's row lock, so move decides from the state it then writes
// over. what says what's being done, for errors. move's errors are returned
// as they are, wrapped with what and the task ID.
func (s *Store) transitionTask(ctx context.Context, what, accountID, id string,
	move func(q *dbq.Queries, cur dbq.Task) (dbq.Task, error)) (*Task, error) {
	if !validTaskID(id) {
		return nil, fmt.Errorf("%s task %q: %w", what, id, ErrNotFound)
	}

	var row dbq.Task
	if err := s.inTx(ctx, func(q *dbq.Queries) error {
		cur, err := q.GetTaskForUpdate(ctx, dbq.GetTaskForUpdateParams{AccountID: accountID, ID: id})
		if err != nil {
			return err
		}

		row, err = move(q, cur)
		return err
	}); err != nil {
		return nil, taskError(err, what, id)
	}

	return taskFromRow(row)
}

// isWaiting reports whether s is BLOCKED or PENDING, the states a task can
// be cancelled, expired, or moved between by the control plane.
func isWaiting(s TaskState) bool {
	return s == TaskBlocked || s == TaskPending
}

// invalidTransition returns an ErrInvalidTransition naming both states.
func invalidTransition(from string, to TaskState) error {
	return fmt.Errorf("%w: %s to %s", ErrInvalidTransition, from, to)
}

// taskError wraps an error from doing what to task id, mapping a missing row
// to ErrNotFound.
func taskError(err error, what, id string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s task %q: %w", what, id, ErrNotFound)
	}

	return fmt.Errorf("%s task %q: %w", what, id, err)
}

// taskFromRow converts a generated task row to a Task.
func taskFromRow(row dbq.Task) (*Task, error) {
	task := &Task{
		AccountID:      row.AccountID,
		SiteID:         row.SiteID,
		ID:             row.ID,
		Kind:           row.Kind,
		Params:         row.Params,
		Manifest:       row.Manifest,
		Images:         row.Images,
		Permissions:    []TaskPermission{},
		State:          TaskState(row.State),
		StateReason:    row.StateReason,
		CreatedBy:      row.CreatedBy,
		CreatedByEmail: row.CreatedByEmail,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
		FinishedAt:     row.FinishedAt,
	}

	if err := json.Unmarshal(row.Permissions, &task.Permissions); err != nil {
		return nil, fmt.Errorf("decoding permissions of task %q: %w", row.ID, err)
	}

	if row.Retention.Valid {
		// Only microseconds are ever written; days and months are
		// converted (30 days to a month) just so any value decodes.
		d := time.Duration(row.Retention.Microseconds)*time.Microsecond +
			time.Duration(row.Retention.Days)*24*time.Hour +
			time.Duration(row.Retention.Months)*30*24*time.Hour
		task.Retention = &d
	}

	return task, nil
}

// validTaskID reports whether id is a UUID in the canonical lowercase
// hyphenated form Postgres returns, so a malformed one is answered as not
// found instead of reaching Postgres, which rejects it with an error.
// pgtype.UUID.Scan isn't strict enough: it doesn't check the separators.
func validTaskID(id string) bool {
	return taskIDPattern.MatchString(id)
}
