package taskwf_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/converter"
	sdktemporal "go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

const taskID = "0b7c9f6e-3a52-4d1e-9c2a-6f1e8d4b5a73"

func TestWorkflowID(t *testing.T) {
	t.Parallel()

	id := taskwf.WorkflowID("acmeco", taskID)
	require.Equal(t, "task/acmeco/"+taskID, id)

	accountID, gotTaskID, err := taskwf.ParseWorkflowID(id)
	require.NoError(t, err)
	require.Equal(t, "acmeco", accountID)
	require.Equal(t, taskID, gotTaskID)
}

func TestParseWorkflowID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		id      string
		wantErr string
	}{
		{name: "a site workflow ID is rejected", id: "site/acmeco/gcp-1", wantErr: "not a task workflow ID"},
		{name: "a missing part is rejected", id: "task/acmeco", wantErr: "not a task workflow ID"},
		{name: "an extra part is rejected", id: "task/acmeco/" + taskID + "/x", wantErr: "not a task workflow ID"},
		{name: "an empty ID is rejected", id: "", wantErr: "not a task workflow ID"},
		{name: "an invalid account ID is rejected", id: "task/Acme/" + taskID, wantErr: "invalid account ID"},
		{name: "a task ID that isn't a UUID is rejected", id: "task/acmeco/not-a-uuid", wantErr: "invalid task ID"},
		{
			name:    "an uppercase task ID is rejected",
			id:      "task/acmeco/0B7C9F6E-3A52-4D1E-9C2A-6F1E8D4B5A73",
			wantErr: "invalid task ID",
		},
		{
			name:    "a task ID without hyphens is rejected",
			id:      "task/acmeco/0b7c9f6e3a524d1e9c2a6f1e8d4b5a73",
			wantErr: "invalid task ID",
		},
		{name: "an empty task ID is rejected", id: "task/acmeco/", wantErr: "invalid task ID"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := taskwf.ParseWorkflowID(tt.id)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestReportPayload(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		report taskwf.Report
	}{
		{
			name:   "a report without a result arrives without one",
			report: taskwf.Report{SiteID: "gcp-1", State: "RUNNING"},
		},
		{
			name: "a report with a result arrives with it",
			report: taskwf.Report{
				SiteID: "gcp-1", State: "SUCCEEDED", Reason: "done", Result: []byte(`{"restarted":3}`),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dc := converter.GetDefaultDataConverter()
			payloads, err := dc.ToPayloads(tt.report)
			require.NoError(t, err)

			var got taskwf.Report
			require.NoError(t, dc.FromPayloads(payloads, &got))
			require.Equal(t, tt.report, got)
		})
	}
}

func TestRejectRoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sentinel error
		wantType string
	}{
		{name: "an unknown task round trips", sentinel: taskwf.ErrUnknownTask, wantType: taskwf.ErrTypeUnknownTask},
		{
			name:     "an invalid transition round trips",
			sentinel: taskwf.ErrInvalidTransition,
			wantType: taskwf.ErrTypeInvalidTransition,
		},
		{name: "an invalid report round trips", sentinel: taskwf.ErrInvalidReport, wantType: taskwf.ErrTypeInvalidReport},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rejected := taskwf.Reject(fmt.Errorf("store: %w", tt.sentinel))

			appErr, ok := errors.AsType[*sdktemporal.ApplicationError](rejected)
			require.True(t, ok)
			require.Equal(t, tt.wantType, appErr.Type())
			require.True(t, appErr.NonRetryable())

			require.Equal(t, tt.sentinel, taskwf.Rejection(rejected))
			require.Equal(t, tt.sentinel, taskwf.Rejection(fmt.Errorf("activity: %w", rejected)))
		})
	}

	t.Run("an error that isn't a refusal is left alone", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, taskwf.Reject(errors.New("boom")))
		require.NoError(t, taskwf.Rejection(errors.New("boom")))
	})

	t.Run("an application error of another type isn't a refusal", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, taskwf.Rejection(sdktemporal.NewApplicationError("nope", "Other")))
	})
}
