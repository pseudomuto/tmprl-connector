package sitedetails_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"

	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
)

func TestReport(t *testing.T) {
	t.Parallel()

	// started gives each namespace an estimated APS: with a fixed mean
	// history length, the average follows the workflows started.
	collect := func(t *testing.T, started map[string]int64, names ...string) []string {
		t.Helper()

		var batch []*workflowservice.DescribeNamespaceResponse
		for _, n := range names {
			batch = append(batch, describeNS(n, time.Hour))
		}
		fe := &nsFrontend{
			pages: [][]*workflowservice.DescribeNamespaceResponse{batch},
			counts: func(ns, q string) int64 {
				if strings.HasPrefix(q, "StartTime") {
					return started[ns]
				}
				return 0
			},
			sample: []*workflow.WorkflowExecutionInfo{{HistoryLength: 10}},
		}
		r, err := nsCollector(t, fe, nil).Collect(t.Context())
		require.NoError(t, err)

		var got []string
		for _, n := range r.Namespaces {
			got = append(got, n.Name)
		}
		return got
	}

	t.Run("namespaces sort by APS with unknown last", func(t *testing.T) {
		t.Parallel()

		got := collect(t, map[string]int64{"low": 1, "high": 9, "mid": 5, "tie-b": 5, "tie-a": 5},
			"low", "tie-b", "high", "mid", "tie-a")
		require.Equal(t, []string{"high", "mid", "tie-a", "tie-b", "low"}, got)
	})

	t.Run("unknown APS is null in JSON", func(t *testing.T) {
		t.Parallel()

		fe := &nsFrontend{
			pages: [][]*workflowservice.DescribeNamespaceResponse{{
				describeNS("b-unknown", time.Hour), describeNS("a-unknown", time.Hour),
			}},
		}
		r, err := nsCollector(t, fe, nil).Collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, "a-unknown", r.Namespaces[0].Name)

		raw, err := json.Marshal(r)
		require.NoError(t, err)
		var decoded struct {
			Namespaces []map[string]any `json:"namespaces"`
		}
		require.NoError(t, json.Unmarshal(raw, &decoded))
		for _, n := range decoded.Namespaces {
			v, ok := n["avgAps"]
			require.True(t, ok)
			require.Nil(t, v)
		}
	})

	t.Run("more than 500 namespaces are capped and counted", func(t *testing.T) {
		t.Parallel()

		var batch []*workflowservice.DescribeNamespaceResponse
		for i := range 1200 {
			batch = append(batch, describeNS(fmt.Sprintf("%s-%04d", strings.Repeat("n", 100), i), time.Hour))
		}
		fe := &nsFrontend{pages: [][]*workflowservice.DescribeNamespaceResponse{batch}}
		r, err := nsCollector(t, fe, nil).Collect(t.Context())
		require.NoError(t, err)
		require.Len(t, r.Namespaces, 500)
		require.Equal(t, 700, r.NamespacesTruncated)

		raw, err := json.Marshal(r)
		require.NoError(t, err)
		_, err = taskresult.Normalize(raw)
		require.NoError(t, err)
	})

	t.Run("schemaVersion, collectedAt, and window are set", func(t *testing.T) {
		t.Parallel()

		r, err := newCollector(t).Collect(t.Context())
		require.NoError(t, err)
		raw, err := json.Marshal(r)
		require.NoError(t, err)

		var decoded map[string]any
		require.NoError(t, json.Unmarshal(raw, &decoded))
		require.EqualValues(t, 1, decoded["schemaVersion"])
		require.Equal(t, collectedAt.UTC().Format(time.RFC3339), decoded["collectedAt"])
		require.Equal(t, "168h", decoded["window"])
	})
}
