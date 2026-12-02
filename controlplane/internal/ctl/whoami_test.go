package ctl_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"

	callerv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/caller/v1"
)

func TestWhoAmI(t *testing.T) {
	t.Parallel()

	respond := func(h *harness) {
		h.Caller.Who.Respond(callerv1.WhoAmIResponse_builder{
			AccountId: new(harnessAccount),
			Roles:     []callerv1.Role{callerv1.Role_ROLE_ADMIN, callerv1.Role_ROLE_MEMBER},
			Subject:   new("sub-1"),
			Email:     new("a@example.com"),
		}.Build())
	}

	t.Run("whoami prints the caller", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		respond(h)

		stdout, _, err := h.run("whoami")
		require.NoError(t, err)
		require.Equal(t, "ACCOUNT  ROLES         EMAIL          SUBJECT\n"+
			harnessAccount+"    ADMIN,MEMBER  a@example.com  sub-1\n", stdout)

		stdout, _, err = h.run("-o", "json", "whoami")
		require.NoError(t, err)
		var got callerv1.WhoAmIResponse
		require.NoError(t, protojson.Unmarshal([]byte(stdout), &got))
		require.Equal(t, harnessAccount, got.GetAccountId())
		require.Equal(t, "sub-1", got.GetSubject())
		require.Equal(t, []callerv1.Role{callerv1.Role_ROLE_ADMIN, callerv1.Role_ROLE_MEMBER}, got.GetRoles())
	})

	t.Run("whoami reports a server failure", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Caller.Who.Fail(codes.PermissionDenied, "nope")

		_, _, err := h.run("whoami")
		require.ErrorContains(t, err, "checking who you are")
		require.ErrorContains(t, err, "nope")
	})
}
