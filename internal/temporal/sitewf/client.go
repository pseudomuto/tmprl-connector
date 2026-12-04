package sitewf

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

// Client sends heartbeats to and ends site workflows.
type Client struct {
	c client.Client
}

// NewClient returns a Client that calls Temporal through c. The caller still
// owns c and closes it.
func NewClient(c client.Client) *Client {
	return &Client{c: c}
}

// Heartbeat delivers hb to accountID's site siteID as a HeartbeatUpdate,
// starting the site's workflow on temporal.TaskQueue if none is running, and
// waits for the update to complete. It returns the update's result, the
// site's deliveries, or ErrUnknownSite when the workflow rejects the
// heartbeat because the site doesn't exist.
func (c *Client) Heartbeat(ctx context.Context, accountID, siteID string, hb Heartbeat) (*HeartbeatResult, error) {
	id := WorkflowID(accountID, siteID)
	start := c.c.NewWithStartWorkflowOperation(client.StartWorkflowOptions{
		ID:                       id,
		TaskQueue:                temporal.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, WorkflowType)

	handle, err := c.c.UpdateWithStartWorkflow(ctx, client.UpdateWithStartWorkflowOptions{
		StartWorkflowOperation: start,
		UpdateOptions: client.UpdateWorkflowOptions{
			UpdateName:   HeartbeatUpdate,
			Args:         []any{hb},
			WaitForStage: client.WorkflowUpdateStageCompleted,
		},
	})
	if err != nil {
		return nil, heartbeatError(id, err)
	}

	var res HeartbeatResult
	if err := handle.Get(ctx, &res); err != nil {
		return nil, heartbeatError(id, err)
	}

	return &res, nil
}

// End terminates accountID's site siteID's workflow, giving reason. A
// workflow that doesn't exist or has already completed isn't an error.
func (c *Client) End(ctx context.Context, accountID, siteID, reason string) error {
	id := WorkflowID(accountID, siteID)
	if err := c.c.TerminateWorkflow(ctx, id, "", reason); err != nil {
		if _, ok := errors.AsType[*serviceerror.NotFound](err); ok {
			return nil
		}

		return fmt.Errorf("ending workflow %s: %w", id, err)
	}

	return nil
}

// heartbeatError maps a failed heartbeat to ErrUnknownSite when the workflow
// rejected it with an ErrTypeUnknownSite application error.
func heartbeatError(id string, err error) error {
	if appErr, ok := errors.AsType[*sdktemporal.ApplicationError](err); ok && appErr.Type() == ErrTypeUnknownSite {
		return ErrUnknownSite
	}

	return fmt.Errorf("sending heartbeat to workflow %s: %w", id, err)
}
