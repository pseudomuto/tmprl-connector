package tasks_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
)

func TestEvaluate(t *testing.T) {
	t.Parallel()

	now := time.Now()
	tests := []struct {
		name        string
		lastContact *time.Time
		enabled     bool
		allowed     []string
		wantState   store.TaskState
		wantReason  string
	}{
		{"a site that never reported blocks, even with tasks disabled", nil, false, []string{"a", "b"}, store.TaskBlocked, "site hasn't reported yet"},
		{"a site with tasks disabled blocks", &now, false, []string{"a", "b"}, store.TaskBlocked, "site has tasks disabled"},
		{"a site missing one image blocks naming it", &now, true, []string{"b"}, store.TaskBlocked, "site doesn't allow a"},
		{"a site allowing nothing blocks naming every image", &now, true, []string{}, store.TaskBlocked, "site doesn't allow a, b"},
		{"a site allowing every image is pending", &now, true, []string{"b", "a", "c"}, store.TaskPending, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			site := &store.Site{LastContactAt: tt.lastContact, TasksEnabled: tt.enabled, AllowedImages: tt.allowed}
			task := &store.Task{Images: []string{"a", "b"}}
			state, reason := tasks.Evaluate(task, site)
			require.Equal(t, tt.wantState, state)
			require.Equal(t, tt.wantReason, reason)
		})
	}
}
