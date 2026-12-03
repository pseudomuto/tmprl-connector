package taskwf

import (
	"context"
	"errors"
	"fmt"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

// Client starts and nudges task workflows.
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
