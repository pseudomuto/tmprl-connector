package controlplane

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
)

// AccountsService implements the accounts.v1.AccountsService gRPC API.
//
// Only global admins (see identity.Tenant.GlobalAdmin) may call it, so unlike
// tenant-scoped services its RPCs act on the account named in the request
// rather than the caller's own account. Global admins don't belong to an
// account at all. The Server enforces this for every RPC
// on the service before the handler runs; handlers don't need to re-check.
//
// It embeds UnimplementedAccountsServiceServer (by value, as gRPC requires) so
// RPCs added to the proto later return codes.Unimplemented until they're
// implemented here, instead of breaking the build.
//
// Requests are validated by the Server's protovalidate interceptor before they
// reach these methods, so handlers can assume their input satisfies the rules
// in the proto.
type AccountsService struct {
	accounts.UnimplementedAccountsServiceServer
}

// Create creates a new account and returns it with its server-assigned ID.
//
// It's currently a stub that returns codes.Unimplemented.
func (s *AccountsService) Create(_ context.Context, _ *accounts.CreateRequest) (*accounts.CreateResponse, error) {
	return nil, status.Error(codes.Unimplemented, "accounts.v1.AccountsService/Create is not implemented yet")
}

// Update changes an existing account's name and returns the updated account.
//
// It's currently a stub that returns codes.Unimplemented.
func (s *AccountsService) Update(_ context.Context, _ *accounts.UpdateRequest) (*accounts.UpdateResponse, error) {
	return nil, status.Error(codes.Unimplemented, "accounts.v1.AccountsService/Update is not implemented yet")
}

// Delete marks an account as deleted by setting its deleted_at, and returns
// the deleted account. It doesn't revoke the account's certificates; add an
// "account <account-id>" denylist entry to cut off its clients.
//
// It's currently a stub that returns codes.Unimplemented.
func (s *AccountsService) Delete(_ context.Context, _ *accounts.DeleteRequest) (*accounts.DeleteResponse, error) {
	return nil, status.Error(codes.Unimplemented, "accounts.v1.AccountsService/Delete is not implemented yet")
}

// Undelete restores a deleted account by clearing its deleted_at, and returns
// the restored account.
//
// It's currently a stub that returns codes.Unimplemented.
func (s *AccountsService) Undelete(_ context.Context, _ *accounts.UndeleteRequest) (*accounts.UndeleteResponse, error) {
	return nil, status.Error(codes.Unimplemented, "accounts.v1.AccountsService/Undelete is not implemented yet")
}
