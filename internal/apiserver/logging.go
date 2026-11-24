package apiserver

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync/atomic"

	"github.com/go-logr/logr"
	grpcmiddleware "github.com/grpc-ecosystem/go-grpc-middleware/v2"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/auth"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

type (
	// tenantSlot carries the authenticated tenant out to the logging
	// interceptor, which wraps auth and so never sees the context auth
	// returns. It's an atomic pointer because it's written and read on
	// different interceptor layers of the same call.
	tenantSlot = atomic.Pointer[identity.Tenant]

	tenantSlotKey struct{}
)

// tenantLogFields adds the caller's account, principal, and roles to RPC logs
// so changes can be attributed and admin calls audited. The logging
// interceptor runs outside auth, so it can't see the tenant auth puts in the
// context; instead it reads the tenantSlot auth fills in. It's evaluated
// again when the call finishes, by which point auth has run.
func tenantLogFields(ctx context.Context) logging.Fields {
	slot, ok := ctx.Value(tenantSlotKey{}).(*tenantSlot)
	if !ok {
		return nil
	}
	t := slot.Load()
	if t == nil {
		return nil
	}

	return logging.Fields{
		"account", t.AccountID,
		"principalKind", string(t.Principal.Kind),
		"principal", t.Principal.Name,
		"roles", t.Roles.String(),
	}
}

// interceptorLogger adapts a logr.Logger to the go-grpc-middleware logging
// interface.
func interceptorLogger(l logr.Logger) logging.Logger {
	return logging.LoggerFunc(func(_ context.Context, lvl logging.Level, msg string, fields ...any) {
		l := l.WithValues(fields...)
		switch lvl {
		case logging.LevelDebug:
			l.V(1).Info(msg)
		case logging.LevelError:
			l.Error(nil, msg)
		default:
			l.Info(msg)
		}
	})
}

// recoveryHandler logs a recovered panic with its stack and returns a generic
// Internal error, so panic details never reach clients.
func recoveryHandler(l logr.Logger) recovery.RecoveryHandlerFuncContext {
	return func(_ context.Context, p any) error {
		l.Error(fmt.Errorf("%v", p), "recovered from panic in gRPC handler", "stack", string(debug.Stack()))
		return status.Error(codes.Internal, "internal error")
	}
}

// recordTenant wraps an AuthFunc so the tenant it authenticates is also
// recorded in the request's tenantSlot, for tenantLogFields.
func recordTenant(authenticate auth.AuthFunc) auth.AuthFunc {
	return func(ctx context.Context) (context.Context, error) {
		ctx, err := authenticate(ctx)
		if err != nil {
			return nil, err
		}

		if slot, ok := ctx.Value(tenantSlotKey{}).(*tenantSlot); ok {
			if t, ok := identity.TenantFromContext(ctx); ok {
				slot.Store(&t)
			}
		}

		return ctx, nil
	}
}

// tenantSlotUnary gives each unary RPC an empty tenantSlot.
func tenantSlotUnary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	return handler(context.WithValue(ctx, tenantSlotKey{}, new(tenantSlot)), req)
}

// tenantSlotStream gives each streaming RPC an empty tenantSlot.
func tenantSlotStream(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx := context.WithValue(ss.Context(), tenantSlotKey{}, new(tenantSlot))
	return handler(srv, &grpcmiddleware.WrappedServerStream{ServerStream: ss, WrappedContext: ctx})
}
