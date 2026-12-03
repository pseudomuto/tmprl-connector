package taskwf

import (
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// WorkflowType is the name the task workflow is registered under.
	WorkflowType = "Task"

	// NudgeSignal tells a task workflow to re-read its task. It carries no
	// payload, and the workflow never decodes one.
	NudgeSignal = "nudge"

	// workflowIDPrefix starts every task workflow ID.
	workflowIDPrefix = "task"
)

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
