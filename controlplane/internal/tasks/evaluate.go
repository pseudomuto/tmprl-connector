package tasks

import (
	"slices"
	"strings"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
)

// Evaluate decides whether a task can run, from its site's last reported
// status. It returns store.TaskBlocked with the reason a person can act on,
// or store.TaskPending with an empty reason. It's pure: callers re-run it as
// the site's status changes.
func Evaluate(t *store.Task, s *store.Site) (store.TaskState, string) {
	if s.LastContactAt == nil {
		return store.TaskBlocked, "site hasn't reported yet"
	}
	if !s.TasksEnabled {
		return store.TaskBlocked, "site has tasks disabled"
	}

	var missing []string
	for _, image := range t.Images {
		if !slices.Contains(s.AllowedImages, image) {
			missing = append(missing, image)
		}
	}
	if len(missing) > 0 {
		return store.TaskBlocked, "site doesn't allow " + strings.Join(missing, ", ")
	}
	return store.TaskPending, ""
}
