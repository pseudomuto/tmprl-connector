package status_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
)

func TestHeartbeatRequestValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		req     *status.HeartbeatRequest
		wantErr bool
	}{
		{name: "no operator version", req: status.HeartbeatRequest_builder{}.Build()},
		{name: "an operator version", req: status.HeartbeatRequest_builder{OperatorVersion: new("v1.2.3")}.Build()},
		{
			name: "a 64 char operator version",
			req:  status.HeartbeatRequest_builder{OperatorVersion: new(strings.Repeat("a", 64))}.Build(),
		},
		{
			name:    "a 65 char operator version",
			req:     status.HeartbeatRequest_builder{OperatorVersion: new(strings.Repeat("a", 65))}.Build(),
			wantErr: true,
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
			for _, v := range valErr.Violations {
				require.Equal(t, "operator_version", v.Proto.GetField().GetElements()[0].GetFieldName(), "violation: %v", v.Proto)
			}
		})
	}
}
