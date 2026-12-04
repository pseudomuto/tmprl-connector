package sweeper

import (
	"context"
	"fmt"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

// Client starts the sweeper.
type Client struct {
	c client.Client
}

// NewClient returns a Client that calls Temporal through c. The caller still
// owns c and closes it.
func NewClient(c client.Client) *Client {
	return &Client{c: c}
}

// Start starts the sweeper's workflow, WorkflowID, on temporal.TaskQueue
// with no input. Starting it while it runs isn't an error and leaves it be,
// so however many workers call Start, one sweeper runs per namespace; once
// it has ended (terminated by a deploy, say), Start starts it again.
func (c *Client) Start(ctx context.Context) error {
	if _, err := c.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       WorkflowID,
		TaskQueue:                temporal.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, WorkflowType); err != nil {
		return fmt.Errorf("starting workflow %s: %w", WorkflowID, err)
	}

	return nil
}
