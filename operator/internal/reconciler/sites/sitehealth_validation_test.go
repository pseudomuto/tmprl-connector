package sites_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

func TestSiteHealthValidation(t *testing.T) {
	t.Parallel()

	check := func(name, state string) v1alpha1.SiteHealthCheck {
		return v1alpha1.SiteHealthCheck{Name: name, State: state, LastTransitionTime: metav1.Now()}
	}

	tests := []struct {
		name      string
		checks    []v1alpha1.SiteHealthCheck
		wantField string // empty when the status is valid
	}{
		{name: "a 63-character check name is valid", checks: []v1alpha1.SiteHealthCheck{
			check("a"+strings.Repeat("b", 62), string(sitehealth.Healthy)),
		}},
		{
			name:      "an unknown state is rejected",
			checks:    []v1alpha1.SiteHealthCheck{check("frontend", "OK")},
			wantField: "status.checks[0].state",
		},
		{
			name:      "an uppercase check name is rejected",
			checks:    []v1alpha1.SiteHealthCheck{check("Frontend", string(sitehealth.Healthy))},
			wantField: "status.checks[0].name",
		},
		{
			name:      "a 64-character check name is rejected",
			checks:    []v1alpha1.SiteHealthCheck{check("a"+strings.Repeat("b", 63), string(sitehealth.Healthy))},
			wantField: "status.checks[0].name",
		},
		{
			name: "a reason of the most characters allowed is valid",
			checks: []v1alpha1.SiteHealthCheck{{
				Name: "frontend", State: string(sitehealth.Degraded),
				Reason: strings.Repeat("r", sitehealth.MaxReasonChars), LastTransitionTime: metav1.Now(),
			}},
		},
		{
			name: "a reason past the most characters allowed is rejected",
			checks: []v1alpha1.SiteHealthCheck{{
				Name: "frontend", State: string(sitehealth.Degraded),
				Reason: strings.Repeat("r", sitehealth.MaxReasonChars+1), LastTransitionTime: metav1.Now(),
			}},
			wantField: "status.checks[0].reason",
		},
		{
			name:      "a state in the wrong case is rejected",
			checks:    []v1alpha1.SiteHealthCheck{check("frontend", "healthy")},
			wantField: "status.checks[0].state",
		},
		{
			name:      "two checks with the same name are rejected",
			checks:    []v1alpha1.SiteHealthCheck{check("frontend", "HEALTHY"), check("frontend", "DEGRADED")},
			wantField: "status.checks[1]",
		},
		{
			name: "more checks than allowed are rejected",
			checks: func() []v1alpha1.SiteHealthCheck {
				out := make([]v1alpha1.SiteHealthCheck, sitehealth.MaxChecks+1)
				for i := range out {
					out[i] = check(fmt.Sprintf("check-%d", i), string(sitehealth.Healthy))
				}
				return out
			}(),
			wantField: "status.checks",
		},
	}

	// Every state the shared rules know is accepted, and the most checks
	// they allow, which pins the CRD's enum and limit to internal/sitehealth.
	tests = append(tests, struct {
		name      string
		checks    []v1alpha1.SiteHealthCheck
		wantField string
	}{name: "the most checks allowed is valid", checks: func() []v1alpha1.SiteHealthCheck {
		out := make([]v1alpha1.SiteHealthCheck, sitehealth.MaxChecks)
		for i := range out {
			out[i] = check(fmt.Sprintf("check-%d", i), string(sitehealth.Healthy))
		}
		return out
	}()})
	for _, s := range sitehealth.States() {
		tests = append(tests, struct {
			name      string
			checks    []v1alpha1.SiteHealthCheck
			wantField string
		}{name: "state " + string(s) + " is valid", checks: []v1alpha1.SiteHealthCheck{check("frontend", string(s))}})
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			health := &v1alpha1.SiteHealth{Name: fmt.Sprintf("health-%d", i)}
			require.NoError(t, k8sClient.Create(t.Context(), health))
			t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), health) })

			now := metav1.Now()
			health.Status = v1alpha1.SiteHealthStatus{ObservedTime: &now, Checks: tt.checks}
			err := k8sClient.Status().Update(t.Context(), health)
			if tt.wantField == "" {
				require.NoError(t, err)
				return
			}
			require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
			require.ErrorContains(t, err, tt.wantField)
		})
	}

	t.Run("a name that isn't a DNS label is rejected", func(t *testing.T) {
		t.Parallel()

		err := k8sClient.Create(t.Context(), &v1alpha1.SiteHealth{Name: "Bad_Name"})
		require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
	})
}
