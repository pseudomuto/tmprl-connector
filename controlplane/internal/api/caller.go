package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/caller/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// CallerService implements the caller.v1.CallerService gRPC API: it tells a
// signed-in user who the control plane thinks they are.
//
// It's tenant-scoped like any service not listed otherwise in the policy, so
// every authenticated user with an account may call it, and it only reads the
// caller's own tenant from the context. The authenticator always sets one, so
// a missing tenant is Internal.
type CallerService struct {
	caller.UnimplementedCallerServiceServer
}

// WhoAmI returns the caller's account, roles (in ascending order), subject,
// and email.
func (*CallerService) WhoAmI(ctx context.Context, _ *caller.WhoAmIRequest) (*caller.WhoAmIResponse, error) {
	tenant, ok := identity.TenantFromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Internal, "no tenant for an authenticated call")
	}

	var roles []caller.Role
	for _, r := range []struct {
		role identity.Role
		out  caller.Role
	}{
		{identity.RoleMember, caller.Role_ROLE_MEMBER},
		{identity.RoleAdmin, caller.Role_ROLE_ADMIN},
		{identity.RoleGlobalAdmin, caller.Role_ROLE_GLOBAL_ADMIN},
	} {
		if tenant.Is(r.role) {
			roles = append(roles, r.out)
		}
	}

	return caller.WhoAmIResponse_builder{
		AccountId: new(tenant.AccountID),
		Roles:     roles,
		Subject:   new(tenant.Principal.Name),
		Email:     new(tenant.Principal.Email),
	}.Build(), nil
}
