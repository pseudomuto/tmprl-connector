package tasks_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
)

const goodID = "0b0c6f0e-4f0e-4a3b-9a55-0d6d1e6f7a11"

func TestGetTaskRequestValidatesID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		id    *string
		field string
	}{
		{"accepts a UUID", new(goodID), ""},
		{"rejects an unset ID", nil, "id"},
		{"rejects an empty ID", new(""), "id"},
		{"rejects an ID that is not a UUID", new("not-a-uuid"), "id"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tasks.GetTaskRequest_builder{Id: tt.id}.Build())
			requireViolations(t, err, tt.field)
		})
	}
}

func TestListTasksRequestValidatesFilters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		req   proto.Message
		field string
	}{
		{"accepts no filters", tasks.ListTasksRequest_builder{}.Build(), ""},
		{"accepts a site ID", tasks.ListTasksRequest_builder{SiteId: new("prod-1")}.Build(), ""},
		{"rejects an empty site ID", tasks.ListTasksRequest_builder{SiteId: new("")}.Build(), "site_id"},
		{"rejects a malformed site ID", tasks.ListTasksRequest_builder{SiteId: new("Prod_1")}.Build(), "site_id"},
		{
			"rejects a site ID of 64 characters",
			tasks.ListTasksRequest_builder{SiteId: new(strings.Repeat("a", 64))}.Build(), "site_id",
		},
		{"accepts a state", tasks.ListTasksRequest_builder{State: tasks.State_STATE_PENDING.Enum()}.Build(), ""},
		{
			"rejects an explicit unspecified state",
			tasks.ListTasksRequest_builder{State: tasks.State_STATE_UNSPECIFIED.Enum()}.Build(), "state",
		},
		{
			"rejects an undefined state",
			tasks.ListTasksRequest_builder{State: tasks.State(99).Enum()}.Build(), "state",
		},
		{"accepts page size 0", tasks.ListTasksRequest_builder{PageSize: new(int32(0))}.Build(), ""},
		{"accepts page size 500", tasks.ListTasksRequest_builder{PageSize: new(int32(500))}.Build(), ""},
		{"rejects page size -1", tasks.ListTasksRequest_builder{PageSize: new(int32(-1))}.Build(), "page_size"},
		{"rejects page size 501", tasks.ListTasksRequest_builder{PageSize: new(int32(501))}.Build(), "page_size"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requireViolations(t, protovalidate.Validate(tt.req), tt.field)
		})
	}
}

// requireViolations expects no error when field is empty, and otherwise
// violations on that field only.
func requireViolations(t *testing.T, err error, field string) {
	t.Helper()

	if field == "" {
		require.NoError(t, err)
		return
	}

	valErr, ok := errors.AsType[*protovalidate.ValidationError](err)
	require.True(t, ok, "expected a *protovalidate.ValidationError, got: %v", err)
	require.NotEmpty(t, valErr.Violations)

	for _, v := range valErr.Violations {
		elems := v.Proto.GetField().GetElements()
		require.NotEmpty(t, elems, "violation has no field path: %v", v.Proto)
		require.Equal(t, field, elems[0].GetFieldName(), "violation: %v", v.Proto)
	}
}
