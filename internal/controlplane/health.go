package controlplane

import (
	"io"
	"net/http"

	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// HealthHandler serves unauthenticated liveness and readiness checks over
// plain HTTP, for load balancers and kubelet probes that can't authenticate
// to the gRPC health service. Serve it on its own listener, never on the gRPC
// port.
//
//   - GET /healthz returns 200 while the process can serve HTTP.
//   - GET /readyz returns 200 while the gRPC health service reports SERVING,
//     and 503 once shutdown begins, so load balancers drain the server before
//     it stops accepting RPCs.
//
// Neither reveals anything about tenants or trust configuration. Other
// methods and paths are rejected.
func (s *Server) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		resp, err := s.health.Check(r.Context(), &healthpb.HealthCheckRequest{})
		if err != nil || resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	return mux
}
