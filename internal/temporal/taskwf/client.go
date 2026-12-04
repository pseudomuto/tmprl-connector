package taskwf

import (
	"context"
	"errors"
	"fmt"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	sdktemporal "go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

// Client starts, nudges, and sends reports to task workflows.
type Client struct {
	c client.Client
}

// NewClient returns a Client that calls Temporal through c. The caller still
// owns c and closes it.
func NewClient(c client.Client) *Client {
	return &Client{c: c}
}

// Start starts accountID's task taskID's workflow on temporal.TaskQueue,
// with no input. Starting a task whose workflow is already running isn't an
// error, and one whose workflow has completed starts it again, which is how
// a lost workflow is recovered: it picks up from the task's row.
func (c *Client) Start(ctx context.Context, accountID, taskID string) error {
	id := WorkflowID(accountID, taskID)
	if _, err := c.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       id,
		TaskQueue:                temporal.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, WorkflowType); err != nil {
		return fmt.Errorf("starting workflow %s: %w", id, err)
	}

	return nil
}

// Nudge sends NudgeSignal, with no payload, to accountID's task taskID's
// workflow, so it re-reads the task. A workflow that doesn't exist or has
// already completed isn't an error: it has nothing left to re-read.
func (c *Client) Nudge(ctx context.Context, accountID, taskID string) error {
	id := WorkflowID(accountID, taskID)
	if err := c.c.SignalWorkflow(ctx, id, "", NudgeSignal, nil); err != nil {
		if _, ok := errors.AsType[*serviceerror.NotFound](err); ok {
			return nil
		}

		return fmt.Errorf("nudging workflow %s: %w", id, err)
	}

	return nil
}

// Report delivers r to accountID's task taskID's workflow as a ReportUpdate,
// starting the workflow on temporal.TaskQueue if none is running, and waits
// for the update to complete. It returns ErrUnknownTask,
// ErrInvalidTransition, or ErrInvalidReport when the workflow rejects the
// report for that reason.
func (c *Client) Report(ctx context.Context, accountID, taskID string, r Report) error {
	id := WorkflowID(accountID, taskID)
	start := c.c.NewWithStartWorkflowOperation(client.StartWorkflowOptions{
		ID:                       id,
		TaskQueue:                temporal.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, WorkflowType)

	handle, err := c.c.UpdateWithStartWorkflow(ctx, client.UpdateWithStartWorkflowOptions{
		StartWorkflowOperation: start,
		UpdateOptions: client.UpdateWorkflowOptions{
			UpdateName:   ReportUpdate,
			Args:         []any{r},
			WaitForStage: client.WorkflowUpdateStageCompleted,
		},
	})
	if err != nil {
		return reportError(id, err)
	}

	if err := handle.Get(ctx, nil); err != nil {
		return reportError(id, err)
	}

	return nil
}

// reportError maps a failed report to the sentinel for the application
// error type the workflow rejected it with, and wraps anything else.
func reportError(id string, err error) error {
	if appErr, ok := errors.AsType[*sdktemporal.ApplicationError](err); ok {
		switch appErr.Type() {
		case ErrTypeUnknownTask:
			return ErrUnknownTask
		case ErrTypeInvalidTransition:
			return ErrInvalidTransition
		case ErrTypeInvalidReport:
			return ErrInvalidReport
		}
	}

	return fmt.Errorf("sending report to workflow %s: %w", id, err)
}
