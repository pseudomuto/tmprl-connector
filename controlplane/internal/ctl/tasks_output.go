package ctl

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	taskadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
)

const statePrefix = "STATE_"

// stateNames lists the names --state accepts, in the enum's order.
var stateNames = func() []string {
	nums := slices.Sorted(maps.Keys(tasksv1.State_name))

	var names []string
	for _, n := range nums {
		if tasksv1.State(n) == tasksv1.State_STATE_UNSPECIFIED {
			continue
		}
		names = append(names, strings.ToLower(strings.TrimPrefix(tasksv1.State_name[n], statePrefix)))
	}
	return names
}()

// stateUsage is the --state flag's usage text.
var stateUsage = "Only list tasks in this state: " + strings.Join(stateNames, ", ") + "."

// parseState returns the task state a --state value names, ignoring case. An
// empty value is no filter (STATE_UNSPECIFIED); anything else that isn't a
// state's name is an error listing the valid names.
func parseState(s string) (tasksv1.State, error) {
	if s == "" {
		return tasksv1.State_STATE_UNSPECIFIED, nil
	}

	if n, ok := tasksv1.State_value[statePrefix+strings.ToUpper(s)]; ok &&
		tasksv1.State(n) != tasksv1.State_STATE_UNSPECIFIED {
		return tasksv1.State(n), nil
	}

	return tasksv1.State_STATE_UNSPECIFIED, fmt.Errorf(
		"unknown state %q for --state: use one of %s", s, strings.Join(stateNames, ", "))
}

// listAll calls fetch with each page token, starting with the empty one, until
// the server returns no next token, and returns every item. what names the
// items for errors. A repeated token is an error rather than a loop.
func listAll[T any](what string, fetch func(token string) (items []T, next string, err error)) ([]T, error) {
	var (
		all   []T
		token string
	)
	for {
		items, next, err := fetch(token)
		if err != nil {
			return nil, fmt.Errorf("listing %s: %w", what, err)
		}

		all = append(all, items...)

		if next == "" {
			return all, nil
		}
		if next == token {
			return nil, fmt.Errorf("listing %s: the server returned the same page token %q twice", what, next)
		}
		token = next
	}
}

// taskTable returns the table of tasks. With finished, it adds the FINISHED
// column ("-" for a task that hasn't finished).
func taskTable(tasks []*tasksv1.Task, finished bool) func(*tabwriter.Writer) {
	return func(tw *tabwriter.Writer) {
		header := "ID\tSITE\tKIND\tSTATE\tREASON\tCREATED"
		if finished {
			header += "\tFINISHED"
		}
		_, _ = fmt.Fprintln(tw, header)

		for _, t := range tasks {
			row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s",
				t.GetId(), t.GetSiteId(), t.GetKind(), stateLabel(t), t.GetStateReason(), formatTime(t.GetCreatedAt(), ""))
			if finished {
				row += "\t" + formatTime(t.GetFinishedAt(), "-")
			}
			_, _ = fmt.Fprintln(tw, row)
		}
	}
}

// kindTable returns the table of task kinds, with each one's permissions as
// "verb group/resource[/name]". A permission in the core API group, which is
// the empty one, has no group or slash: "verb resource[/name]".
func kindTable(kinds []*taskadminv1.TaskKind) func(*tabwriter.Writer) {
	return func(tw *tabwriter.Writer) {
		_, _ = fmt.Fprintln(tw, "NAME\tDESCRIPTION\tIMAGE\tPERMISSIONS")
		for _, k := range kinds {
			perms := make([]string, 0, len(k.GetPermissions()))
			for _, p := range k.GetPermissions() {
				ref := p.GetResource()
				if p.GetGroup() != "" {
					ref = p.GetGroup() + "/" + ref
				}
				if p.GetName() != "" {
					ref += "/" + p.GetName()
				}
				perms = append(perms, p.GetVerb()+" "+ref)
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.GetName(), k.GetDescription(), k.GetImage(), strings.Join(perms, ", "))
		}
	}
}

// stateLabel is t's state as its name without the prefix ("RUNNING"), with
// " (cancelling)" when a cancellation was requested of a task that's still
// accepted or running.
func stateLabel(t *tasksv1.Task) string {
	label := strings.TrimPrefix(t.GetState().String(), statePrefix)

	cancelling := []tasksv1.State{tasksv1.State_STATE_ACCEPTED, tasksv1.State_STATE_RUNNING}
	if t.HasCancelRequestedTime() && slices.Contains(cancelling, t.GetState()) {
		label += " (cancelling)"
	}

	return label
}

// formatTime is ts in RFC 3339 UTC, or unset if ts is nil.
func formatTime(ts *timestamppb.Timestamp, unset string) string {
	if ts == nil {
		return unset
	}
	return ts.AsTime().UTC().Format(time.RFC3339)
}
