package taskstate_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
)

func TestAll(t *testing.T) {
	t.Parallel()

	want := []taskstate.State{
		taskstate.Blocked, taskstate.Pending, taskstate.Accepted, taskstate.Running,
		taskstate.Succeeded, taskstate.Failed, taskstate.Cancelled, taskstate.Expired,
	}

	t.Run("lists every state in schema order", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, want, taskstate.All())
	})

	t.Run("changing the returned slice doesn't change the next call", func(t *testing.T) {
		t.Parallel()

		got := taskstate.All()
		got[0] = taskstate.Expired

		require.Equal(t, want, taskstate.All())
	})
}

func TestPhase(t *testing.T) {
	t.Parallel()

	tests := map[taskstate.State]taskstate.Phase{
		taskstate.Blocked:   taskstate.Waiting,
		taskstate.Pending:   taskstate.Waiting,
		taskstate.Accepted:  taskstate.Delivered,
		taskstate.Running:   taskstate.Delivered,
		taskstate.Succeeded: taskstate.Finished,
		taskstate.Failed:    taskstate.Finished,
		taskstate.Cancelled: taskstate.Finished,
		taskstate.Expired:   taskstate.Finished,
		"":                  taskstate.Unknown,
		"accepted":          taskstate.Unknown,
		"BOGUS":             taskstate.Unknown,
	}

	t.Run("unknown is the zero phase", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, taskstate.Phase(0), taskstate.Unknown)
	})

	for state, want := range tests {
		t.Run("the phase of "+string(state)+" is known", func(t *testing.T) {
			t.Parallel()

			require.Equal(t, want, state.Phase())
		})
	}
}

func TestReportValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		report  taskstate.Report
		want    taskstate.Report
		invalid bool
		result  bool // the error also wraps taskresult.ErrInvalid
	}{
		{name: "accepted needs no reason or result", report: taskstate.Report{State: taskstate.Accepted}, want: taskstate.Report{State: taskstate.Accepted}},
		{name: "running needs no reason or result", report: taskstate.Report{State: taskstate.Running}, want: taskstate.Report{State: taskstate.Running}},
		{name: "succeeded needs no reason or result", report: taskstate.Report{State: taskstate.Succeeded}, want: taskstate.Report{State: taskstate.Succeeded}},
		{name: "failed needs no reason or result", report: taskstate.Report{State: taskstate.Failed}, want: taskstate.Report{State: taskstate.Failed}},
		{name: "cancelled needs no reason or result", report: taskstate.Report{State: taskstate.Cancelled}, want: taskstate.Report{State: taskstate.Cancelled}},
		{name: "blocked isn't reportable", report: taskstate.Report{State: taskstate.Blocked}, invalid: true},
		{name: "pending isn't reportable", report: taskstate.Report{State: taskstate.Pending}, invalid: true},
		{name: "expired isn't reportable", report: taskstate.Report{State: taskstate.Expired}, invalid: true},
		{name: "an empty state isn't reportable", report: taskstate.Report{}, invalid: true},
		{name: "a lowercase state isn't reportable", report: taskstate.Report{State: "accepted"}, invalid: true},
		{
			name:   "a reason of the most characters is valid",
			report: taskstate.Report{State: taskstate.Failed, Reason: strings.Repeat("é", taskstate.MaxReasonChars)},
			want:   taskstate.Report{State: taskstate.Failed, Reason: strings.Repeat("é", taskstate.MaxReasonChars)},
		},
		{
			name:    "a reason one character too long is invalid",
			report:  taskstate.Report{State: taskstate.Failed, Reason: strings.Repeat("é", taskstate.MaxReasonChars+1)},
			invalid: true,
		},
		{name: "a reason with a NUL is invalid", report: taskstate.Report{State: taskstate.Failed, Reason: "a\x00b"}, invalid: true},
		{name: "a reason with invalid UTF-8 is invalid", report: taskstate.Report{State: taskstate.Failed, Reason: "a\xffb"}, invalid: true},
		{
			name:   "a result with succeeded is valid and normalized",
			report: taskstate.Report{State: taskstate.Succeeded, Result: []byte(`{ "ok" : true }`)},
			want:   taskstate.Report{State: taskstate.Succeeded, Result: []byte(`{"ok":true}`)},
		},
		{
			name:   "a result with failed is valid and normalized",
			report: taskstate.Report{State: taskstate.Failed, Result: []byte(`{ "ok" : true }`)},
			want:   taskstate.Report{State: taskstate.Failed, Result: []byte(`{"ok":true}`)},
		},
		{name: "a result with accepted is invalid", report: taskstate.Report{State: taskstate.Accepted, Result: []byte(`{"ok":true}`)}, invalid: true},
		{name: "a result with running is invalid", report: taskstate.Report{State: taskstate.Running, Result: []byte(`{"ok":true}`)}, invalid: true},
		{name: "a result with cancelled is invalid", report: taskstate.Report{State: taskstate.Cancelled, Result: []byte(`{"ok":true}`)}, invalid: true},
		{name: "a result that isn't an object is invalid", report: taskstate.Report{State: taskstate.Succeeded, Result: []byte(`[]`)}, invalid: true, result: true},
		{name: "a result with data after the object is invalid", report: taskstate.Report{State: taskstate.Succeeded, Result: []byte(`{"a":1}x`)}, invalid: true, result: true},
		{
			name:   "an empty result comes back nil",
			report: taskstate.Report{State: taskstate.Succeeded, Result: []byte{}},
			want:   taskstate.Report{State: taskstate.Succeeded},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := tt.report.Validate()
			if tt.invalid {
				require.ErrorIs(t, err, taskstate.ErrInvalidReport)
				if tt.result {
					require.ErrorIs(t, err, taskresult.ErrInvalid)
				}

				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.want.State, got.State)
			require.Equal(t, tt.want.Reason, got.Reason)
			require.Equal(t, tt.want.Result, got.Result)
		})
	}
}

func TestReportAllowed(t *testing.T) {
	t.Parallel()

	reportable := []taskstate.State{
		taskstate.Accepted, taskstate.Running, taskstate.Succeeded, taskstate.Failed, taskstate.Cancelled,
	}

	// ok lists the moves that are allowed whatever the cancel request.
	ok := map[taskstate.State][]taskstate.State{
		taskstate.Accepted:  {taskstate.Blocked, taskstate.Pending},
		taskstate.Running:   {taskstate.Accepted},
		taskstate.Succeeded: {taskstate.Accepted, taskstate.Running},
		taskstate.Failed:    {taskstate.Accepted, taskstate.Running},
	}

	for _, from := range taskstate.All() {
		for _, to := range reportable {
			for _, cancel := range []bool{false, true} {
				want := from == to ||
					slices.Contains(ok[to], from) ||
					(to == taskstate.Cancelled && cancel && slices.Contains([]taskstate.State{taskstate.Accepted, taskstate.Running}, from))

				t.Run(string(from)+" to "+string(to)+" with cancel "+boolName(cancel), func(t *testing.T) {
					t.Parallel()

					err := taskstate.Report{State: to}.Allowed(from, cancel)
					if want {
						require.NoError(t, err)
						return
					}

					require.ErrorIs(t, err, taskstate.ErrInvalidTransition)
					require.ErrorContains(t, err, string(from)+" to "+string(to))
				})
			}
		}
	}

	for _, to := range []taskstate.State{taskstate.Blocked, taskstate.Pending, taskstate.Expired} {
		t.Run("a move to "+string(to)+" is refused even from itself", func(t *testing.T) {
			t.Parallel()

			err := taskstate.Report{State: to}.Allowed(to, true)
			require.ErrorIs(t, err, taskstate.ErrInvalidTransition)
		})
	}
}

func TestCapReason(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in   string
		want string // empty means only check that the output is valid
	}{
		"an empty reason":             {in: ""},
		"a reason of only NULs":       {in: "\x00\x00"},
		"a reason with invalid UTF-8": {in: "a\xffb", want: "a�b"},
		"a reason one character over": {in: strings.Repeat("é", taskstate.MaxReasonChars+1), want: strings.Repeat("é", taskstate.MaxReasonChars)},
		"a reason far over the limit": {in: strings.Repeat("x", 2000), want: strings.Repeat("x", taskstate.MaxReasonChars)},
	}

	for name, tt := range tests {
		t.Run(name+" becomes one Validate accepts", func(t *testing.T) {
			t.Parallel()

			got := taskstate.CapReason(tt.in)
			if tt.want != "" {
				require.Equal(t, tt.want, got)
			}

			_, err := taskstate.Report{State: taskstate.Failed, Reason: got}.Validate()
			require.NoError(t, err)
		})
	}
}

func boolName(b bool) string {
	if b {
		return "a request"
	}

	return "no request"
}
