package taskkinds_test

import (
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/taskkinds/v1"
)

func TestGetSiteDetailsParamsValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		params  *taskkinds.GetSiteDetailsParams
		invalid bool
	}{
		{name: "an unset window is valid", params: taskkinds.GetSiteDetailsParams_builder{}.Build()},
		{
			name:   "a window of exactly an hour is valid",
			params: taskkinds.GetSiteDetailsParams_builder{Window: durationpb.New(time.Hour)}.Build(),
		},
		{
			name:   "a window of exactly 30 days is valid",
			params: taskkinds.GetSiteDetailsParams_builder{Window: durationpb.New(30 * 24 * time.Hour)}.Build(),
		},
		{
			name:    "a window under an hour is invalid",
			params:  taskkinds.GetSiteDetailsParams_builder{Window: durationpb.New(time.Hour - time.Second)}.Build(),
			invalid: true,
		},
		{
			name:    "a window over 30 days is invalid",
			params:  taskkinds.GetSiteDetailsParams_builder{Window: durationpb.New(30*24*time.Hour + time.Second)}.Build(),
			invalid: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.params)
			if tt.invalid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
