package apiserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	reflectionv1alpha "google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// Policy is a plane's authorization, applied to every RPC after
// authentication:
//
//   - Services in GlobalAdminOnly need a global admin for every RPC.
//   - Health and reflection only need authentication, so every caller the
//     plane accepts can use them.
//   - Every other service is tenant-scoped: its RPCs must pass Tenant, and
//     then the service's MethodRules if it has any. That's the default, so a
//     new service is tenant-scoped unless listed in GlobalAdminOnly.
//
// The identity checks fail closed if the tenant is missing from the context.
type Policy struct {
	// GlobalAdminOnly lists services (by full name) every RPC of which needs
	// identity.RequireGlobalAdmin.
	GlobalAdminOnly []string

	// Tenant is the rule for every tenant-scoped RPC, e.g.
	// identity.RequireAccount. Required.
	Tenant func(context.Context) error

	// MethodRules adds per-method rules on top of Tenant, keyed by service
	// and then full method name. A service listed here must have a rule for
	// every method: an RPC added to it later is denied until it gets one,
	// rather than being open to every tenant.
	MethodRules map[string]map[string]func(context.Context) error
}

func (p Policy) validate() error {
	if p.Tenant == nil {
		return errors.New("the policy needs a Tenant rule")
	}
	for service := range p.MethodRules {
		if slices.Contains(p.GlobalAdminOnly, service) {
			return fmt.Errorf("service %s is both global-admin-only and has per-method rules", service)
		}
	}
	return nil
}

func (p Policy) authorize(ctx context.Context, fullMethod string) error {
	service, _, _ := strings.Cut(strings.TrimPrefix(fullMethod, "/"), "/")
	switch {
	case slices.Contains(p.GlobalAdminOnly, service):
		return identity.RequireGlobalAdmin(ctx)
	case isInfrastructure(service):
		return nil
	}

	if err := p.Tenant(ctx); err != nil {
		return err
	}
	return p.authorizeMethod(ctx, service, fullMethod)
}

func (p Policy) authorizeMethod(ctx context.Context, service, fullMethod string) error {
	rules, ok := p.MethodRules[service]
	if !ok {
		return nil
	}

	rule, ok := rules[fullMethod]
	if !ok {
		return status.Errorf(codes.PermissionDenied, "%s has no access rule", fullMethod)
	}

	return rule(ctx)
}

// unaryInterceptor runs authorize for unary RPCs.
func (p Policy) unaryInterceptor(
	ctx context.Context,
	req any,
	info *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler,
) (any, error) {
	if err := p.authorize(ctx, info.FullMethod); err != nil {
		return nil, err
	}

	return handler(ctx, req)
}

// streamInterceptor runs authorize for streaming RPCs.
func (p Policy) streamInterceptor(
	srv any,
	ss grpc.ServerStream,
	info *grpc.StreamServerInfo,
	handler grpc.StreamHandler,
) error {
	if err := p.authorize(ss.Context(), info.FullMethod); err != nil {
		return err
	}

	return handler(srv, ss)
}

// isInfrastructure reports whether service is one of the standard gRPC
// services every server hosts alongside its plane's APIs.
func isInfrastructure(service string) bool {
	switch service {
	case healthpb.Health_ServiceDesc.ServiceName,
		reflectionv1.ServerReflection_ServiceDesc.ServiceName,
		reflectionv1alpha.ServerReflection_ServiceDesc.ServiceName:
		return true
	default:
		return false
	}
}
