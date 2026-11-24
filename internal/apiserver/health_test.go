package apiserver_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver/apiservertest"
)

func TestHealthHandler(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	srv, err := apiserver.New(env.Config(t), mtlsPlane(t, env, ""))
	require.NoError(t, err)
	h := srv.HealthHandler()

	tests := []struct {
		name   string
		method string
		path   string
		want   int
	}{
		{name: "liveness is OK without credentials", method: http.MethodGet, path: "/healthz", want: http.StatusOK},
		{name: "readiness is OK without credentials", method: http.MethodGet, path: "/readyz", want: http.StatusOK},
		{name: "HEAD works for load balancer checks", method: http.MethodHead, path: "/readyz", want: http.StatusOK},
		{name: "other methods are rejected", method: http.MethodPost, path: "/healthz", want: http.StatusMethodNotAllowed},
		{name: "other paths aren't served", method: http.MethodGet, path: "/metrics", want: http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil))
			require.Equal(t, tt.want, rec.Code)
		})
	}
}

func TestHealthHandlerIsNotReadyAfterShutdown(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	srv, err := apiserver.New(env.Config(t), mtlsPlane(t, env, ""))
	require.NoError(t, err)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, lis) }()

	readyz := func() int {
		rec := httptest.NewRecorder()
		srv.HealthHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
		return rec.Code
	}
	require.Equal(t, http.StatusOK, readyz())

	cancel()
	require.NoError(t, <-done)

	require.Equal(t, http.StatusServiceUnavailable, readyz())
}
