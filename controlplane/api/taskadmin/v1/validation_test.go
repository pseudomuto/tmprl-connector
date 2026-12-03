package taskadmin_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
)

const (
	goodAccount = "acmeco"
	goodSite    = "prod-1"
	goodID      = "0b0c6f0e-4f0e-4a3b-9a55-0d6d1e6f7a11"
)

func TestRequestsValidateAccountID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  func(accountID *string) proto.Message
	}{
		{"create", func(a *string) proto.Message {
			return taskadmin.CreateTaskRequest_builder{AccountId: a, SiteId: new(goodSite), Kind: new("noop")}.Build()
		}},
		{"get", func(a *string) proto.Message {
			return taskadmin.GetTaskRequest_builder{AccountId: a, Id: new(goodID)}.Build()
		}},
		{"list", func(a *string) proto.Message {
			return taskadmin.ListTasksRequest_builder{AccountId: a}.Build()
		}},
		{"cancel", func(a *string) proto.Message {
			return taskadmin.CancelTaskRequest_builder{AccountId: a, Id: new(goodID)}.Build()
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name+" accepts a valid account ID", func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req(new(goodAccount))))
		})

		t.Run(tt.name+" rejects an unset account ID", func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req(nil)), "account_id")
		})

		for _, bad := range []string{"", "Acct123", "acct-123", "abcd", "1acctt"} {
			t.Run(tt.name+" rejects account ID "+bad, func(t *testing.T) {
				t.Parallel()

				requireViolationsOn(t, protovalidate.Validate(tt.req(new(bad))), "account_id")
			})
		}
	}
}

func TestRequestsValidateTaskID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  func(id *string) proto.Message
	}{
		{"get", func(id *string) proto.Message {
			return taskadmin.GetTaskRequest_builder{AccountId: new(goodAccount), Id: id}.Build()
		}},
		{"cancel", func(id *string) proto.Message {
			return taskadmin.CancelTaskRequest_builder{AccountId: new(goodAccount), Id: id}.Build()
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name+" accepts a UUID", func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req(new(goodID))))
		})

		t.Run(tt.name+" rejects an unset ID", func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req(nil)), "id")
		})

		for _, bad := range []string{"", "not-a-uuid"} {
			t.Run(tt.name+" rejects ID "+bad, func(t *testing.T) {
				t.Parallel()

				requireViolationsOn(t, protovalidate.Validate(tt.req(new(bad))), "id")
			})
		}
	}
}

func TestCreateTaskRequestValidatesFields(t *testing.T) {
	t.Parallel()

	create := func(site, kind *string, retention *durationpb.Duration) proto.Message {
		return taskadmin.CreateTaskRequest_builder{
			AccountId: new(goodAccount), SiteId: site, Kind: kind, Retention: retention,
		}.Build()
	}

	tests := []struct {
		name  string
		req   proto.Message
		field string
	}{
		{"accepts a valid request", create(new(goodSite), new("noop"), nil), ""},
		{"rejects an unset site ID", create(nil, new("noop"), nil), "site_id"},
		{"rejects an empty site ID", create(new(""), new("noop"), nil), "site_id"},
		{"rejects a malformed site ID", create(new("Prod_1"), new("noop"), nil), "site_id"},
		{"rejects an unset kind", create(new(goodSite), nil, nil), "kind"},
		{"rejects an empty kind", create(new(goodSite), new(""), nil), "kind"},
		{"rejects an uppercase kind", create(new(goodSite), new("Noop"), nil), "kind"},
		{"rejects a kind of 64 characters", create(new(goodSite), new("a"+strings.Repeat("b", 63)), nil), "kind"},
		{"accepts a kind of 63 characters", create(new(goodSite), new("a"+strings.Repeat("b", 62)), nil), ""},
		{"accepts a 1h retention", create(new(goodSite), new("noop"), durationpb.New(time.Hour)), ""},
		{"accepts a 720h retention", create(new(goodSite), new("noop"), durationpb.New(720*time.Hour)), ""},
		{"rejects a 59m retention", create(new(goodSite), new("noop"), durationpb.New(59*time.Minute)), "retention"},
		{"rejects a 721h retention", create(new(goodSite), new("noop"), durationpb.New(721*time.Hour)), "retention"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requireViolations(t, protovalidate.Validate(tt.req), tt.field)
		})
	}
}

func TestListTasksRequestValidatesFilters(t *testing.T) {
	t.Parallel()

	list := func(b taskadmin.ListTasksRequest_builder) proto.Message {
		b.AccountId = new(goodAccount)
		return b.Build()
	}

	tests := []struct {
		name  string
		req   proto.Message
		field string
	}{
		{"accepts no filters", list(taskadmin.ListTasksRequest_builder{}), ""},
		{"accepts a site ID", list(taskadmin.ListTasksRequest_builder{SiteId: new(goodSite)}), ""},
		{"rejects an empty site ID", list(taskadmin.ListTasksRequest_builder{SiteId: new("")}), "site_id"},
		{"rejects a malformed site ID", list(taskadmin.ListTasksRequest_builder{SiteId: new("Prod_1")}), "site_id"},
		{"accepts a state", list(taskadmin.ListTasksRequest_builder{State: tasks.State_STATE_FAILED.Enum()}), ""},
		{
			"rejects an explicit unspecified state",
			list(taskadmin.ListTasksRequest_builder{State: tasks.State_STATE_UNSPECIFIED.Enum()}), "state",
		},
		{"rejects an undefined state", list(taskadmin.ListTasksRequest_builder{State: tasks.State(99).Enum()}), "state"},
		{"accepts page size 0", list(taskadmin.ListTasksRequest_builder{PageSize: new(int32(0))}), ""},
		{"accepts page size 500", list(taskadmin.ListTasksRequest_builder{PageSize: new(int32(500))}), ""},
		{"rejects page size -1", list(taskadmin.ListTasksRequest_builder{PageSize: new(int32(-1))}), "page_size"},
		{"rejects page size 501", list(taskadmin.ListTasksRequest_builder{PageSize: new(int32(501))}), "page_size"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requireViolations(t, protovalidate.Validate(tt.req), tt.field)
		})
	}
}

func TestListTaskKindsRequestHasNoFields(t *testing.T) {
	t.Parallel()

	require.NoError(t, protovalidate.Validate(taskadmin.ListTaskKindsRequest_builder{}.Build()))
}

// requireViolations expects no error when field is empty, and otherwise
// violations on that field only.
func requireViolations(t *testing.T, err error, field string) {
	t.Helper()

	if field == "" {
		require.NoError(t, err)
		return
	}
	requireViolationsOn(t, err, field)
}

func requireViolationsOn(t *testing.T, err error, field string) {
	t.Helper()

	valErr, ok := errors.AsType[*protovalidate.ValidationError](err)
	require.True(t, ok, "expected a *protovalidate.ValidationError, got: %v", err)
	require.NotEmpty(t, valErr.Violations)

	for _, v := range valErr.Violations {
		elems := v.Proto.GetField().GetElements()
		require.NotEmpty(t, elems, "violation has no field path: %v", v.Proto)
		require.Equal(t, field, elems[0].GetFieldName(), "violation: %v", v.Proto)
	}
}
