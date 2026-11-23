package controlplane

import (
	"testing"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRecoveryHandlerHidesPanicDetails(t *testing.T) {
	err := recoveryHandler(testr.New(t))(t.Context(), "secret database password in panic message")

	require.Equal(t, codes.Internal, status.Code(err), "error: %v", err)
	require.NotContains(t, err.Error(), "secret", "panic details must not reach clients")
}
