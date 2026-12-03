package tasks_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
)

func TestNoopKind(t *testing.T) {
	t.Parallel()

	kinds := tasks.Builtin()
	require.Len(t, kinds, 1)
	k := kinds[0]

	require.Equal(t, "noop", k.Name())
	require.NotEmpty(t, k.Description())
	require.Equal(t, 5*time.Minute, k.RunDeadline())
	require.NotNil(t, k.NewParams())

	t.Run("a job needs an image", func(t *testing.T) {
		t.Parallel()

		_, err := k.Job(k.NewParams(), "")
		require.Error(t, err)
	})
}
