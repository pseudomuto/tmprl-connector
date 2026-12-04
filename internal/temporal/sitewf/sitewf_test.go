package sitewf_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/converter"

	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

func TestWorkflowID(t *testing.T) {
	t.Parallel()

	id := sitewf.WorkflowID("acmeco", "gcp-1")
	require.Equal(t, "site/acmeco/gcp-1", id)

	accountID, siteID, err := sitewf.ParseWorkflowID(id)
	require.NoError(t, err)
	require.Equal(t, "acmeco", accountID)
	require.Equal(t, "gcp-1", siteID)
}

func TestParseWorkflowID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		id      string
		wantErr string
	}{
		{name: "a wrong prefix is rejected", id: "sites/acmeco/gcp-1", wantErr: "not a site workflow ID"},
		{name: "a missing part is rejected", id: "site/acmeco", wantErr: "not a site workflow ID"},
		{name: "an extra slash is rejected", id: "site/acmeco/gcp-1/x", wantErr: "not a site workflow ID"},
		{name: "an empty ID is rejected", id: "", wantErr: "not a site workflow ID"},
		{name: "an invalid account ID is rejected", id: "site/Acme/gcp-1", wantErr: "invalid account ID"},
		{name: "an invalid site ID is rejected", id: "site/acmeco/GCP_1", wantErr: "invalid site ID"},
		{name: "an empty site ID is rejected", id: "site/acmeco/", wantErr: "invalid site ID"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := sitewf.ParseWorkflowID(tt.id)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestDeliveryManifestSurvivesTheConverter(t *testing.T) {
	t.Parallel()

	manifest := []byte(`{"kind":"Job","args":["<a>","b&c",">"]}`)
	in := sitewf.HeartbeatResult{Tasks: []sitewf.Delivery{{ID: "t1", Kind: "noop", Manifest: manifest}}}

	dc := converter.GetDefaultDataConverter()
	payload, err := dc.ToPayload(in)
	require.NoError(t, err)

	var out sitewf.HeartbeatResult
	require.NoError(t, dc.FromPayload(payload, &out))
	require.Len(t, out.Tasks, 1)
	require.Equal(t, manifest, []byte(out.Tasks[0].Manifest))
}
