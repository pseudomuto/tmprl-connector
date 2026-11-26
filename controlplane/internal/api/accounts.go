package api

import (
	"context"
	"errors"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
)

// AccountsService implements the accounts.v1.AccountsService gRPC API.
//
// Only global admins (see identity.RoleGlobalAdmin) may call it, so unlike
// tenant-scoped services its RPCs act on the account named in the request
// rather than the caller's own account. Global admins are admins of the
// platform account (identity.PlatformAccountID), which this service can't
// delete. The Server enforces this for every RPC on the service before the
// handler runs; handlers don't need to re-check.
//
// It embeds UnimplementedAccountsServiceServer (by value, as gRPC requires) so
// RPCs added to the proto later return codes.Unimplemented until they're
// implemented here, instead of breaking the build.
//
// Requests are validated by the Server's protovalidate interceptor before they
// reach these methods, so handlers can assume their input satisfies the rules
// in the proto.
//
// Errors are gRPC status errors: NotFound for an unknown account,
// FailedPrecondition for changing a deleted one or deleting the platform
// account, and Internal (logged, with the cause kept out of the response)
// otherwise.
type AccountsService struct {
	accounts.UnimplementedAccountsServiceServer

	store  *store.Store
	logger logr.Logger
}

// Create creates a new account and returns it with its server-assigned ID.
func (s *AccountsService) Create(ctx context.Context, req *accounts.CreateRequest) (*accounts.CreateResponse, error) {
	acct, err := s.store.CreateAccount(ctx, req.GetName())
	if err != nil {
		return nil, s.error(err, "creating account", "")
	}

	return accounts.CreateResponse_builder{Account: accountProto(acct)}.Build(), nil
}

// Update changes an existing account's name and returns the updated account.
// A deleted account can't be changed until it's undeleted.
func (s *AccountsService) Update(ctx context.Context, req *accounts.UpdateRequest) (*accounts.UpdateResponse, error) {
	acct, err := s.store.UpdateAccountName(ctx, req.GetId(), req.GetName())
	if err != nil {
		return nil, s.error(err, "updating account", req.GetId())
	}

	return accounts.UpdateResponse_builder{Account: accountProto(acct)}.Build(), nil
}

// Delete marks an account as deleted by setting its deleted_at, and returns
// the deleted account. Deleting a deleted account changes nothing. It doesn't
// revoke the account's certificates; add an "account <account-id>" denylist
// entry to cut off its clients.
func (s *AccountsService) Delete(ctx context.Context, req *accounts.DeleteRequest) (*accounts.DeleteResponse, error) {
	acct, err := s.store.DeleteAccount(ctx, req.GetId())
	if err != nil {
		return nil, s.error(err, "deleting account", req.GetId())
	}

	return accounts.DeleteResponse_builder{Account: accountProto(acct)}.Build(), nil
}

// Undelete restores a deleted account by clearing its deleted_at, and returns
// the restored account. Undeleting an active account changes nothing.
func (s *AccountsService) Undelete(
	ctx context.Context,
	req *accounts.UndeleteRequest,
) (*accounts.UndeleteResponse, error) {
	acct, err := s.store.UndeleteAccount(ctx, req.GetId())
	if err != nil {
		return nil, s.error(err, "undeleting account", req.GetId())
	}

	return accounts.UndeleteResponse_builder{Account: accountProto(acct)}.Build(), nil
}

// error converts a store error from doing what to accountID into a status
// error, logging anything unexpected.
func (s *AccountsService) error(err error, what, accountID string) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return status.Errorf(codes.NotFound, "account %q not found", accountID)
	case errors.Is(err, store.ErrAccountDeleted):
		return status.Errorf(codes.FailedPrecondition, "account %q is deleted; undelete it first", accountID)
	case errors.Is(err, store.ErrPlatformAccount):
		return status.Errorf(codes.FailedPrecondition, "account %q is the platform account and can't be deleted", accountID)
	default:
		s.logger.Error(err, what, "account", accountID)
		return status.Error(codes.Internal, what+" failed")
	}
}

// accountProto converts a stored account to its API form.
func accountProto(a *store.Account) *accounts.Account {
	b := accounts.Account_builder{
		Id:        new(a.ID),
		Name:      new(a.Name),
		CreatedAt: timestamppb.New(a.CreatedAt),
		UpdatedAt: timestamppb.New(a.UpdatedAt),
	}
	if a.DeletedAt != nil {
		b.DeletedAt = timestamppb.New(*a.DeletedAt)
	}

	return b.Build()
}
