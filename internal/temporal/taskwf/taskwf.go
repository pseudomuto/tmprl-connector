package taskwf

import (
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	sdktemporal "go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
)

const (
	// WorkflowType is the name the task workflow is registered under.
	WorkflowType = "Task"

	// NudgeSignal tells a task workflow to re-read its task. It carries no
	// payload, and the workflow never decodes one.
	NudgeSignal = "nudge"

	// ReportUpdate is the update a site's report on a task is delivered as.
	// Its one argument is a Report and it has no result.
	ReportUpdate = "report"

	// ErrTypeUnknownTask, ErrTypeInvalidTransition, and ErrTypeInvalidReport
	// are the temporal.ApplicationError types a report is rejected with when
	// the reporting site has no such task, the task can't move to the
	// reported state, or the report is malformed. Client maps them to
	// ErrUnknownTask, ErrInvalidTransition, and ErrInvalidReport.
	ErrTypeUnknownTask       = "UnknownTask"
	ErrTypeInvalidTransition = "InvalidTransition"
	ErrTypeInvalidReport     = "InvalidReport"

	// workflowIDPrefix starts every task workflow ID.
	workflowIDPrefix = "task"
)

var (
	// ErrUnknownTask is returned by Client.Report when the task doesn't
	// exist or belongs to another site.
	ErrUnknownTask = errors.New("task not found")

	// ErrInvalidTransition is returned by Client.Report when the task can't
	// move from its current state to the reported one. It's the sentinel
	// the store refuses with.
	ErrInvalidTransition = taskstate.ErrInvalidTransition

	// ErrInvalidReport is returned by Client.Report when the report is
	// malformed whatever the task's state. It's the sentinel the store
	// refuses with.
	ErrInvalidReport = taskstate.ErrInvalidReport

	// rejections is the one table pairing each refusal's application error
	// type with its sentinel. Reject and Rejection both read it.
	rejections = []struct {
		typ string
		err error
	}{
		{ErrTypeUnknownTask, ErrUnknownTask},
		{ErrTypeInvalidTransition, ErrInvalidTransition},
		{ErrTypeInvalidReport, ErrInvalidReport},
	}
)

// Report is what a site reports about a task it was delivered. It carries
// the reporting site, which the caller takes from the site's authenticated
// identity, never from the request; the task workflow's ID names the task.
type Report struct {
	SiteID string
	// State is the state the site reports: Accepted, Running, Succeeded,
	// Failed, or Cancelled.
	State  taskstate.State
	Reason string
	// Result is a JSON object, allowed only with SUCCEEDED or FAILED. It's
	// []byte rather than json.RawMessage so a payload carries its exact
	// bytes (as base64): Temporal's JSON converter would re-encode a
	// RawMessage with HTML escaping, turning each '&', '<', and '>' into
	// six bytes, so a result the operator accepted could arrive over the
	// store's size limit. It's left out of the payload when empty.
	Result []byte `json:",omitempty"`
}

// Reject returns a non-retryable temporal.ApplicationError of the type for
// the refusal err wraps (ErrTypeUnknownTask, ErrTypeInvalidTransition, or
// ErrTypeInvalidReport), since retrying a refused report would only be
// refused again. It returns nil when err isn't one of those refusals.
func Reject(err error) error {
	for _, r := range rejections {
		if errors.Is(err, r.err) {
			return sdktemporal.NewNonRetryableApplicationError(err.Error(), r.typ, err)
		}
	}

	return nil
}

// Rejection returns the sentinel (ErrUnknownTask, ErrInvalidTransition, or
// ErrInvalidReport) for the refusal err holds, as an application error
// Reject made, and nil when it holds none.
func Rejection(err error) error {
	appErr, ok := errors.AsType[*sdktemporal.ApplicationError](err)
	if !ok {
		return nil
	}

	for _, r := range rejections {
		if appErr.Type() == r.typ {
			return r.err
		}
	}

	return nil
}

// WorkflowID returns the ID of the task workflow for accountID's task taskID:
// "task/<account>/<task>". Callers pass IDs that have already been validated.
func WorkflowID(accountID, taskID string) string {
	return workflowIDPrefix + "/" + accountID + "/" + taskID
}

// ParseWorkflowID splits a task workflow ID into its account and task IDs. It
// fails unless id has exactly the form WorkflowID produces, the account ID
// passes identity.ValidateAccountID, and the task ID is a UUID in the
// canonical lowercase hyphenated form the store uses.
func ParseWorkflowID(id string) (accountID, taskID string, err error) {
	parts := strings.Split(id, "/")
	if len(parts) != 3 || parts[0] != workflowIDPrefix {
		return "", "", fmt.Errorf("%q is not a task workflow ID: want %s/<account>/<task>", id, workflowIDPrefix)
	}

	if err := identity.ValidateAccountID(parts[1]); err != nil {
		return "", "", fmt.Errorf("parsing task workflow ID: %w", err)
	}

	if u, err := uuid.Parse(parts[2]); err != nil || u.String() != parts[2] {
		return "", "", fmt.Errorf("parsing task workflow ID: invalid task ID %q: want a lowercase hyphenated UUID",
			parts[2])
	}

	return parts[1], parts[2], nil
}
