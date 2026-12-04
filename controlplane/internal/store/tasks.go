package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
)

const (
	// TaskDeliveryDeadline is how long a task may wait for its site to
	// accept it. ExpireTask refuses to expire a task sooner.
	TaskDeliveryDeadline = 7 * 24 * time.Hour

	// TaskReportTimeout is how long an ACCEPTED or RUNNING task may go
	// without a report from its site before TimeOutTask fails it.
	TaskReportTimeout = 24 * time.Hour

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

	// taskTimedOutReason is the reason TimeOutTask records.
	taskTimedOutReason = "site stopped reporting"

	// maxTaskResultBytes and maxTaskReasonChars bound what a site's report
	// can store.
	maxTaskResultBytes = 256 * 1024
	maxTaskReasonChars = 1024

	// maxTaskResultDepth bounds how deeply a result's objects and arrays
	// nest, the top-level object counting as one, far below what protobuf
	// clients decoding the result as a Struct allow.
	maxTaskResultDepth = 64

	// foreignKeyViolation is Postgres's SQLSTATE for a foreign key violation.
	foreignKeyViolation = "23503"
)

var (
	// ErrInvalidReport means a TaskReport can't be recorded whatever the
	// task's state: its result isn't a JSON object of at most 256 KiB, it has
	// a result without a final state, or its reason is over 1024 characters.
	ErrInvalidReport = errors.New("invalid task report")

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

		// Result is nil until a final report with one.
		Result json.RawMessage

		// CancelRequestedAt is nil unless cancelling the task was requested
		// after the site was delivered it.
		CancelRequestedAt *time.Time

		// LastReportedAt is when the site last sent an accepted report for
		// the task, a repeat of its current state included. It's set on
		// every delivered task, and TimeOutTask counts silence from it.
		LastReportedAt *time.Time
	}

	// TaskReport is what a site reports about a task it was delivered.
	TaskReport struct {
		// State is the state the site reports: ACCEPTED, RUNNING,
		// SUCCEEDED, FAILED, or CANCELLED.
		State  TaskState
		Reason string

		// Result is optional: a JSON object, allowed only with SUCCEEDED or
		// FAILED.
		Result json.RawMessage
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

// CancelTask cancels accountID's task. A BLOCKED or PENDING task becomes
// CANCELLED. An ACCEPTED or RUNNING task keeps its state and gets
// CancelRequestedAt, which the site sees on its next heartbeat and answers
// by reporting CANCELLED; asking again keeps the first time. It returns
// ErrInvalidTransition for a finished task, and ErrNotFound if the account
// has no such task.
func (s *Store) CancelTask(ctx context.Context, accountID, id string) (*Task, error) {
	return s.transitionTask(ctx, "cancelling", accountID, id, func(q *dbq.Queries, cur dbq.Task) (dbq.Task, error) {
		switch state := TaskState(cur.State); {
		case isWaiting(state):
			return q.SetTaskFinished(ctx, dbq.SetTaskFinishedParams{
				AccountID: accountID, ID: id, State: string(TaskCancelled),
			})
		case isDelivered(state):
			if cur.CancelRequestedAt != nil {
				return cur, nil
			}

			return q.SetTaskCancelRequested(ctx, dbq.SetTaskCancelRequestedParams{AccountID: accountID, ID: id})
		default:
			return dbq.Task{}, invalidTransition(cur.State, TaskCancelled)
		}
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

// ListCancellations returns the IDs of up to limit of accountID's tasks for
// the site that were delivered (ACCEPTED or RUNNING) and have a cancel
// request, oldest request first.
func (s *Store) ListCancellations(ctx context.Context, accountID, siteID string, limit int) ([]string, error) {
	if limit <= 0 || limit > math.MaxInt32 {
		return nil, fmt.Errorf("listing cancellations: limit must be from 1 to %d, got %d", math.MaxInt32, limit)
	}

	ids, err := s.q.ListCancellations(ctx, dbq.ListCancellationsParams{
		AccountID: accountID, SiteID: siteID, Lim: int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("listing cancellations of site %q: %w", siteID, err)
	}

	if ids == nil {
		ids = []string{}
	}

	return ids, nil
}

// ListDeliveries returns up to limit of accountID's PENDING tasks for the
// site, oldest first: the tasks it should be told about.
func (s *Store) ListDeliveries(ctx context.Context, accountID, siteID string, limit int) ([]*Task, error) {
	if limit <= 0 || limit > math.MaxInt32 {
		return nil, fmt.Errorf("listing deliveries: limit must be from 1 to %d, got %d", math.MaxInt32, limit)
	}

	rows, err := s.q.ListDeliveries(ctx, dbq.ListDeliveriesParams{
		AccountID: accountID, SiteID: siteID, Lim: int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("listing deliveries of site %q: %w", siteID, err)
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

// ReportTask records siteID's report on accountID's task. The store is the
// authority here: callers pass whatever the site said, and a task another
// site owns is ErrNotFound, so a site learns nothing about it. The moves
// allowed are BLOCKED or PENDING to ACCEPTED, ACCEPTED to RUNNING,
// SUCCEEDED, or FAILED, RUNNING to SUCCEEDED or FAILED, and ACCEPTED or
// RUNNING to CANCELLED once cancelling was requested; anything else is
// ErrInvalidTransition. Reporting the state the task is already in changes
// nothing but LastReportedAt, so a site retrying a report whose response was
// lost succeeds. That also means success doesn't prove the report was used:
// repeating the state of a finished task is ignored, so a late FAILED with a
// result after a timeout keeps the first outcome. The result is kept only
// with SUCCEEDED or FAILED. It returns ErrInvalidReport for a report that's
// malformed whatever the task's state (a result that isn't a JSON object or
// holds a NUL, a reason that isn't valid text, or either one too big).
func (s *Store) ReportTask(ctx context.Context, accountID, id, siteID string, r TaskReport) (*Task, error) {
	result, err := validateReport(r)
	if err != nil {
		return nil, fmt.Errorf("reporting task %q: %w", id, err)
	}

	r.Result = result

	return s.transitionTask(ctx, "reporting", accountID, id, func(q *dbq.Queries, cur dbq.Task) (dbq.Task, error) {
		if cur.SiteID != siteID {
			return dbq.Task{}, pgx.ErrNoRows
		}

		from := TaskState(cur.State)
		if !reportable(r.State) || !canReport(from, r.State, cur.CancelRequestedAt != nil) {
			return dbq.Task{}, invalidTransition(cur.State, r.State)
		}

		if from == r.State {
			return q.SetTaskReportedAgain(ctx, dbq.SetTaskReportedAgainParams{AccountID: accountID, ID: id})
		}

		if !r.State.Finished() {
			return q.SetTaskState(ctx, dbq.SetTaskStateParams{
				AccountID: accountID, ID: id, State: string(r.State), StateReason: r.Reason,
			})
		}

		return q.SetTaskReported(ctx, dbq.SetTaskReportedParams{
			AccountID: accountID, ID: id, State: string(r.State), StateReason: r.Reason, Result: r.Result,
		})
	})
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

// TimeOutTask fails accountID's ACCEPTED or RUNNING task once
// TaskReportTimeout has passed since its site last reported on it
// (LastReportedAt, which any accepted report moves, repeats included), judged
// by now, with the reason "site stopped reporting". It returns
// ErrInvalidTransition otherwise, and ErrNotFound if the account has no such
// task.
func (s *Store) TimeOutTask(ctx context.Context, accountID, id string, now time.Time) (*Task, error) {
	return s.transitionTask(ctx, "timing out", accountID, id, func(q *dbq.Queries, cur dbq.Task) (dbq.Task, error) {
		if !isDelivered(TaskState(cur.State)) {
			return dbq.Task{}, invalidTransition(cur.State, TaskFailed)
		}

		if cur.LastReportedAt == nil {
			return dbq.Task{}, fmt.Errorf("%s task has no report time", cur.State)
		}

		if due := cur.LastReportedAt.Add(TaskReportTimeout); now.Before(due) {
			return dbq.Task{}, fmt.Errorf("%w: %s task isn't due to time out until %s",
				ErrInvalidTransition, cur.State, due.UTC().Format(time.RFC3339))
		}

		return q.SetTaskFinished(ctx, dbq.SetTaskFinishedParams{
			AccountID: accountID, ID: id, State: string(TaskFailed), StateReason: taskTimedOutReason,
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

// isDelivered reports whether s is ACCEPTED or RUNNING, the states a task is
// in while its site has it.
func isDelivered(s TaskState) bool {
	return s == TaskAccepted || s == TaskRunning
}

// reportable reports whether s is a state a site may report.
func reportable(s TaskState) bool {
	return isDelivered(s) || s == TaskSucceeded || s == TaskFailed || s == TaskCancelled
}

// canReport reports whether a site may report to from a task in state from,
// or the task is already in to. Cancelling needs a request.
func canReport(from, to TaskState, cancelRequested bool) bool {
	switch {
	case from == to:
		return true
	case to == TaskAccepted:
		return isWaiting(from)
	case to == TaskRunning:
		return from == TaskAccepted
	case to == TaskSucceeded || to == TaskFailed:
		return isDelivered(from)
	case to == TaskCancelled:
		return isDelivered(from) && cancelRequested
	default:
		return false
	}
}

// validateReport checks what ReportTask can check without the task. It
// returns the result to store: nil for none, otherwise the decoded result
// encoded again. Go turns a lone UTF-16 surrogate escape into U+FFFD, which
// jsonb accepts; the raw escape it rejects, as a retryable internal error.
func validateReport(r TaskReport) (json.RawMessage, error) {
	if utf8.RuneCountInString(r.Reason) > maxTaskReasonChars {
		return nil, fmt.Errorf("%w: reason is over %d characters", ErrInvalidReport, maxTaskReasonChars)
	}

	// Postgres's text type rejects NUL and invalid UTF-8.
	if strings.ContainsRune(r.Reason, 0) || !utf8.ValidString(r.Reason) {
		return nil, fmt.Errorf("%w: reason isn't valid text", ErrInvalidReport)
	}

	// An empty result is no result; Postgres rejects empty bytes as JSON.
	if len(r.Result) == 0 {
		return nil, nil
	}

	if r.State != TaskSucceeded && r.State != TaskFailed {
		return nil, fmt.Errorf("%w: a %s report can't have a result", ErrInvalidReport, r.State)
	}

	tooBig := fmt.Errorf("%w: result is over %d bytes", ErrInvalidReport, maxTaskResultBytes)
	if len(r.Result) > maxTaskResultBytes {
		return nil, tooBig
	}

	// UseNumber keeps numbers as their text, so re-encoding never rounds
	// one. checkResult still rejects any past float64's range.
	var object map[string]any

	dec := json.NewDecoder(bytes.NewReader(r.Result))
	dec.UseNumber()

	if err := dec.Decode(&object); err != nil || object == nil {
		return nil, fmt.Errorf("%w: result isn't a JSON object", ErrInvalidReport)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: result has data after the object", ErrInvalidReport)
	}

	if err := checkResult(object, 1); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidReport, err)
	}

	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(object); err != nil {
		return nil, fmt.Errorf("%w: encoding result: %w", ErrInvalidReport, err)
	}

	encoded := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(encoded) > maxTaskResultBytes {
		return nil, tooBig
	}

	return encoded, nil
}

// checkResult checks a decoded result value at depth (the top-level object
// is 1) for what the store or the API can't hold. jsonb can't hold a NUL
// (JSON's \u0000 escape) in a string or key, which would otherwise come back
// from the database as a retryable internal error. The API returns results
// as Structs, whose numbers are float64s, so a number past float64's range
// would make the task unreadable; protobuf clients limit nesting too.
func checkResult(v any, depth int) error {
	switch v := v.(type) {
	case string:
		if strings.ContainsRune(v, 0) {
			return errors.New("result contains a NUL character")
		}
	case json.Number:
		if _, err := v.Float64(); err != nil {
			return errors.New("result has a number out of range")
		}
	case []any:
		if depth > maxTaskResultDepth {
			return fmt.Errorf("result nests over %d levels", maxTaskResultDepth)
		}

		for _, e := range v {
			if err := checkResult(e, depth+1); err != nil {
				return err
			}
		}
	case map[string]any:
		if depth > maxTaskResultDepth {
			return fmt.Errorf("result nests over %d levels", maxTaskResultDepth)
		}

		for k, e := range v {
			if strings.ContainsRune(k, 0) {
				return errors.New("result contains a NUL character")
			}

			if err := checkResult(e, depth+1); err != nil {
				return err
			}
		}
	}

	return nil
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

		Result:            row.Result,
		CancelRequestedAt: row.CancelRequestedAt,
		LastReportedAt:    row.LastReportedAt,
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
