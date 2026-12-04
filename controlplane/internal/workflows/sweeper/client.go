package sweeper

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

// startTimeout bounds each of Run's starts.
const startTimeout = 10 * time.Second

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

// Run keeps the sweeper running until ctx is done: it calls Start at once
// and then every interval, logging any failure to log and trying again at
// the next interval. Start leaves a running sweeper alone, so this only
// matters once it has ended: terminated along with every other workflow
// after a deploy, say, or after failing to start. The worker runs it for its
// whole life, with interval Interval, so a sweeper is never gone for longer
// than about that.
func (c *Client) Run(ctx context.Context, interval time.Duration, log logr.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		startCtx, cancel := context.WithTimeout(ctx, startTimeout)
		err := c.Start(startCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Error(err, "starting the task sweeper; trying again later", "retryIn", interval)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
