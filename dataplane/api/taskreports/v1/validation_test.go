package taskreports_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/taskreports/v1"
)

const taskID = "3f1c2b8e-5d0a-4a57-9c1e-0b6f6f0f4a11"

func TestReportRequestValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		req     *taskreports.ReportRequest
		wantErr bool
		field   string
	}{
		{
			name: "an accepted report",
			req:  taskreports.ReportRequest_builder{TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_ACCEPTED)}.Build(),
		},
		{
			name: "a running report",
			req:  taskreports.ReportRequest_builder{TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_RUNNING)}.Build(),
		},
		{
			name: "a succeeded report",
			req:  taskreports.ReportRequest_builder{TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_SUCCEEDED)}.Build(),
		},
		{
			name: "a failed report",
			req:  taskreports.ReportRequest_builder{TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_FAILED)}.Build(),
		},
		{
			name: "a cancelled report",
			req:  taskreports.ReportRequest_builder{TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_CANCELLED)}.Build(),
		},
		{
			name:    "no task id",
			req:     taskreports.ReportRequest_builder{State: new(taskreports.ReportState_REPORT_STATE_RUNNING)}.Build(),
			wantErr: true,
			field:   "task_id",
		},
		{
			name:    "an empty task id",
			req:     taskreports.ReportRequest_builder{TaskId: new(""), State: new(taskreports.ReportState_REPORT_STATE_RUNNING)}.Build(),
			wantErr: true,
			field:   "task_id",
		},
		{
			name:    "a task id that isn't a uuid",
			req:     taskreports.ReportRequest_builder{TaskId: new("not-a-uuid"), State: new(taskreports.ReportState_REPORT_STATE_RUNNING)}.Build(),
			wantErr: true,
			field:   "task_id",
		},
		{
			name:    "no state",
			req:     taskreports.ReportRequest_builder{TaskId: new(taskID)}.Build(),
			wantErr: true,
			field:   "state",
		},
		{
			name:    "an unspecified state",
			req:     taskreports.ReportRequest_builder{TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_UNSPECIFIED)}.Build(),
			wantErr: true,
			field:   "state",
		},
		{
			name:    "an undefined state",
			req:     taskreports.ReportRequest_builder{TaskId: new(taskID), State: new(taskreports.ReportState(99))}.Build(),
			wantErr: true,
			field:   "state",
		},
		{
			name: "a 1024 char reason",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_FAILED), Reason: new(strings.Repeat("a", 1024)),
			}.Build(),
		},
		{
			name: "a 1025 char reason",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_FAILED), Reason: new(strings.Repeat("a", 1025)),
			}.Build(),
			wantErr: true,
			field:   "reason",
		},
		{
			name: "a result of 262144 bytes",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_SUCCEEDED), Result: []byte(strings.Repeat("a", 262144)),
			}.Build(),
		},
		{
			name: "a result of 262145 bytes",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_SUCCEEDED), Result: []byte(strings.Repeat("a", 262145)),
			}.Build(),
			wantErr: true,
			field:   "result",
		},
		{
			name: "a result with a succeeded state",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_SUCCEEDED), Result: []byte(`{"a":1}`),
			}.Build(),
		},
		{
			name: "a result with a failed state",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_FAILED), Result: []byte(`{"a":1}`),
			}.Build(),
		},
		{
			name: "a result with a running state",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_RUNNING), Result: []byte(`{"a":1}`),
			}.Build(),
			wantErr: true,
		},
		{
			name: "a result with a cancelled state",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_CANCELLED), Result: []byte(`{"a":1}`),
			}.Build(),
			wantErr: true,
		},
		{
			name: "an empty result with a running state",
			req: taskreports.ReportRequest_builder{
				TaskId: new(taskID), State: new(taskreports.ReportState_REPORT_STATE_RUNNING), Result: []byte{},
			}.Build(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.req)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}

			valErr, ok := errors.AsType[*protovalidate.ValidationError](err)
			require.True(t, ok, "expected a *protovalidate.ValidationError, got: %v", err)
			require.NotEmpty(t, valErr.Violations)
			if tt.field == "" {
				return
			}
			for _, v := range valErr.Violations {
				require.Equal(t, tt.field, v.Proto.GetField().GetElements()[0].GetFieldName(), "violation: %v", v.Proto)
			}
		})
	}
}
