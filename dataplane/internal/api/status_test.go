package api_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/require"

	statusv1 "github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// The Server's interceptors (validation, recovery, mTLS) are tested in
// server_test.go. These tests cover the status handler itself.

func TestServerLogsHeartbeats(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		lines []string
	)
	env := servertest.NewEnv(t)
	cfg := config(t, env)
	cfg.Logger = funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, prefix+" "+args)
	}, funcr.Options{})
	addr := startServer(t, cfg)

	conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
	resp, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(),
		statusv1.HeartbeatRequest_builder{OperatorVersion: new("v1.2.3")}.Build())
	require.NoError(t, err)
	require.NotNil(t, resp)

	mu.Lock()
	defer mu.Unlock()
	var heartbeats []string
	for _, l := range lines {
		if strings.Contains(l, `"msg"="heartbeat"`) {
			heartbeats = append(heartbeats, l)
		}
	}
	require.Len(t, heartbeats, 1, "log lines: %v", lines)
	require.Contains(t, heartbeats[0], `"account"="acmeco"`)
	require.Contains(t, heartbeats[0], `"site"="acme"`)
	require.Contains(t, heartbeats[0], `"operatorVersion"="v1.2.3"`)
}
