package sitehealth_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

func TestStates(t *testing.T) {
	t.Parallel()

	t.Run("lists every state in order", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, []sitehealth.State{
			sitehealth.Unknown, sitehealth.Healthy, sitehealth.Degraded, sitehealth.Unhealthy,
		}, sitehealth.States())
	})

	t.Run("stores the strings the schema and protos use", func(t *testing.T) {
		t.Parallel()

		got := make([]string, 0, 4)
		for _, s := range sitehealth.States() {
			require.True(t, s.Valid())
			got = append(got, string(s))
		}
		require.Equal(t, []string{"UNKNOWN", "HEALTHY", "DEGRADED", "UNHEALTHY"}, got)
	})

	t.Run("anything else isn't a state", func(t *testing.T) {
		t.Parallel()

		require.False(t, sitehealth.State("").Valid())
		require.False(t, sitehealth.State("healthy").Valid())
	})
}

func TestOverall(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		checks []sitehealth.Check
		want   sitehealth.State
	}{
		{name: "no checks is unknown", want: sitehealth.Unknown},
		{
			name:   "every check unknown is unknown",
			checks: checks(sitehealth.Unknown, sitehealth.Unknown),
			want:   sitehealth.Unknown,
		},
		{
			name:   "unknown checks don't drag a healthy site down",
			checks: checks(sitehealth.Healthy, sitehealth.Unknown),
			want:   sitehealth.Healthy,
		},
		{
			name:   "a degraded check makes the site degraded",
			checks: checks(sitehealth.Healthy, sitehealth.Degraded),
			want:   sitehealth.Degraded,
		},
		{
			name:   "the worst check wins",
			checks: checks(sitehealth.Degraded, sitehealth.Unhealthy, sitehealth.Healthy),
			want:   sitehealth.Unhealthy,
		},
		{
			name:   "the monitor check alone is unknown",
			checks: []sitehealth.Check{{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown}},
			want:   sitehealth.Unknown,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.want, sitehealth.Overall(tc.checks))
		})
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	healthy := func(name string) sitehealth.Check {
		return sitehealth.Check{Name: name, State: sitehealth.Healthy}
	}

	tests := []struct {
		name    string
		checks  []sitehealth.Check
		wantErr string
	}{
		{name: "one healthy check is valid", checks: []sitehealth.Check{healthy("frontend")}},
		{name: "the most checks allowed is valid", checks: checks(repeat(sitehealth.Healthy, sitehealth.MaxChecks)...)},
		{
			name: "a reason of the most characters allowed is valid",
			checks: []sitehealth.Check{{
				Name: "frontend", State: sitehealth.Degraded,
				Reason: strings.Repeat("é", sitehealth.MaxReasonChars),
			}},
		},
		{name: "an empty reason is valid", checks: []sitehealth.Check{{Name: "frontend", State: sitehealth.Healthy}}},
		{name: "a 63-character name is valid", checks: []sitehealth.Check{healthy("a" + strings.Repeat("b", 62))}},
		{
			name:   "the monitor check alone as unknown is valid",
			checks: []sitehealth.Check{{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: "monitor stale"}},
		},
		{name: "no checks is invalid", checks: nil, wantErr: "no checks"},
		{name: "an empty list is invalid", checks: []sitehealth.Check{}, wantErr: "no checks"},
		{
			name:    "too many checks is invalid",
			checks:  checks(repeat(sitehealth.Healthy, sitehealth.MaxChecks+1)...),
			wantErr: "at most 32",
		},
		{name: "an empty name is invalid", checks: []sitehealth.Check{healthy("")}, wantErr: "name"},
		{name: "an uppercase name is invalid", checks: []sitehealth.Check{healthy("Frontend")}, wantErr: "name"},
		{name: "a name starting with a digit is invalid", checks: []sitehealth.Check{healthy("1abc")}, wantErr: "name"},
		{name: "a name with an underscore is invalid", checks: []sitehealth.Check{healthy("a_b")}, wantErr: "name"},
		{
			name:    "a 64-character name is invalid",
			checks:  []sitehealth.Check{healthy("a" + strings.Repeat("b", 63))},
			wantErr: "name",
		},
		{
			name:    "duplicate names are invalid",
			checks:  []sitehealth.Check{healthy("frontend"), healthy("frontend")},
			wantErr: "more than once",
		},
		{
			name:    "an empty state is invalid",
			checks:  []sitehealth.Check{{Name: "frontend"}},
			wantErr: "state",
		},
		{
			name:    "an unknown state is invalid",
			checks:  []sitehealth.Check{{Name: "frontend", State: "OK"}},
			wantErr: "state",
		},
		{
			name: "a reason past the most characters allowed is invalid",
			checks: []sitehealth.Check{{
				Name: "frontend", State: sitehealth.Degraded,
				Reason: strings.Repeat("é", sitehealth.MaxReasonChars+1),
			}},
			wantErr: "reason",
		},
		{
			name:    "a reason that isn't valid text is invalid",
			checks:  []sitehealth.Check{{Name: "frontend", State: sitehealth.Degraded, Reason: "\xff"}},
			wantErr: "reason",
		},
		{
			name:    "a reason with a NUL is invalid, since Postgres's text type rejects it",
			checks:  []sitehealth.Check{{Name: "frontend", State: sitehealth.Degraded, Reason: "a\x00b"}},
			wantErr: "reason",
		},
		{
			name: "the monitor check with another check is invalid",
			checks: []sitehealth.Check{
				{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown},
				healthy("frontend"),
			},
			wantErr: "alone",
		},
		{
			name:    "the monitor check other than unknown is invalid",
			checks:  []sitehealth.Check{{Name: sitehealth.MonitorCheck, State: sitehealth.Healthy}},
			wantErr: "unknown",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := sitehealth.Validate(tc.checks)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, sitehealth.ErrInvalid)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// checks builds one check per state, named check-0, check-1, and so on.
func checks(states ...sitehealth.State) []sitehealth.Check {
	out := make([]sitehealth.Check, 0, len(states))
	for i, s := range states {
		out = append(out, sitehealth.Check{Name: fmt.Sprintf("check-%d", i), State: s})
	}
	return out
}

func repeat(s sitehealth.State, n int) []sitehealth.State {
	out := make([]sitehealth.State, n)
	for i := range out {
		out[i] = s
	}
	return out
}
