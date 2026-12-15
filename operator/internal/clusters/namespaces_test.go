package clusters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters"
)

func TestValidateNamespaces(t *testing.T) {
	t.Parallel()

	const (
		operatorNS = "tmprl-system"
		taskNS     = "tmprl-tasks"
		monitorNS  = "tmprl-monitor"
	)

	tests := []struct {
		name              string
		managed           []string
		taskNS, monitorNS string
		wantErr           string // empty when valid
	}{
		{name: "no managed namespaces is valid", taskNS: taskNS, monitorNS: monitorNS},
		{
			name:    "distinct DNS labels are valid",
			managed: []string{"temporal-a", "temporal-b"}, taskNS: taskNS, monitorNS: monitorNS,
		},
		{
			name:    "an empty entry is refused",
			managed: []string{"a", ""}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: "managed namespace 2 is empty",
		},
		{
			name:    "a name that isn't a DNS label is refused",
			managed: []string{"Temporal"}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: `"Temporal" isn't a DNS label`,
		},
		{
			name:    "a repeated name is refused",
			managed: []string{"a", "a"}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: `"a" is listed twice`,
		},
		{
			name:    "the operator's namespace is refused",
			managed: []string{operatorNS}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: `"tmprl-system" is the operator's namespace`,
		},
		{
			name:    "the task namespace is refused",
			managed: []string{taskNS}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: `"tmprl-tasks" is the task namespace`,
		},
		{
			name:    "the monitor namespace is refused",
			managed: []string{monitorNS}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: `"tmprl-monitor" is the monitor namespace`,
		},
		{
			name:    "kube-system is refused",
			managed: []string{"kube-system"}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: `"kube-system" is a system namespace`,
		},
		{
			name:    "any kube- namespace is refused",
			managed: []string{"kube-anything"}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: `"kube-anything" is a system namespace`,
		},
		{
			name:    "the default namespace is refused",
			managed: []string{"temporal-a", "default"}, taskNS: taskNS, monitorNS: monitorNS,
			wantErr: `"default" is a system namespace`,
		},
		{
			name:    "a name that only contains kube is allowed",
			managed: []string{"my-kube-temporal"}, taskNS: taskNS, monitorNS: monitorNS,
		},
		{
			name:    "an unset task namespace doesn't reserve anything",
			managed: []string{"temporal-a"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := clusters.ValidateNamespaces(tt.managed, operatorNS, tt.taskNS, tt.monitorNS)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestOwner(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	site := func(name string, created time.Time, namespaces ...string) v1alpha1.Site {
		s := v1alpha1.Site{
			Name: name, CreationTimestamp: metav1.NewTime(created),
		}
		if namespaces != nil {
			s.Spec.Clusters = &v1alpha1.SiteClusters{Namespaces: namespaces}
		}
		return s
	}

	tests := []struct {
		name     string
		sites    []v1alpha1.Site
		wantName string
		wantOK   bool
	}{
		{
			name:  "no Site lists the namespace",
			sites: []v1alpha1.Site{site("alpha", t0, "temporal-b")},
		},
		{
			name:     "the only Site listing it owns it",
			sites:    []v1alpha1.Site{site("alpha", t0, "temporal-b", "temporal-a")},
			wantName: "alpha", wantOK: true,
		},
		{
			name: "the older Site owns it",
			sites: []v1alpha1.Site{
				site("alpha", t0.Add(time.Second), "temporal-a"),
				site("bravo", t0, "temporal-a"),
			},
			wantName: "bravo", wantOK: true,
		},
		{
			name: "of Sites created together, the lower name owns it",
			sites: []v1alpha1.Site{
				site("bravo", t0, "temporal-a"),
				site("alpha", t0, "temporal-a"),
			},
			wantName: "alpha", wantOK: true,
		},
		{
			name: "of Sites created together, the lower name owns it in any order",
			sites: []v1alpha1.Site{
				site("alpha", t0, "temporal-a"),
				site("bravo", t0, "temporal-a"),
			},
			wantName: "alpha", wantOK: true,
		},
		{
			name: "a Site without spec.clusters is skipped",
			sites: []v1alpha1.Site{
				site("alpha", t0),
				site("bravo", t0.Add(time.Second), "temporal-a"),
			},
			wantName: "bravo", wantOK: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			name, ok := clusters.Owner(tt.sites, "temporal-a")
			require.Equal(t, tt.wantOK, ok)
			require.Equal(t, tt.wantName, name)
		})
	}
}
