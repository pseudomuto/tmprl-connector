package sites_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/sites"
)

func TestRelayHealth(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	healthy := []v1alpha1.SiteHealthCheck{{Name: "frontend", State: "HEALTHY", Reason: "frontend is answering",
		LastTransitionTime: metav1.NewTime(now)}}
	notReporting := &dataplane.HeartbeatHealth{Checks: []sitehealth.Check{
		{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: "monitor not reporting"},
	}}

	type health struct {
		controlled bool
		observed   *time.Duration // how long before now; nil leaves it unset
		checks     []v1alpha1.SiteHealthCheck
	}
	ago := func(d time.Duration) *time.Duration { return &d }

	tests := []struct {
		name       string
		monitoring bool
		interval   time.Duration
		health     *health
		wantSent   bool
		want       *dataplane.HeartbeatHealth
		wantReason string
		wantStatus metav1.ConditionStatus
	}{
		{name: "monitoring off sends nothing", monitoring: false, health: &health{controlled: true, observed: ago(0), checks: healthy}},
		{name: "no SiteHealth isn't reporting", monitoring: true, wantSent: true, want: notReporting,
			wantReason: v1alpha1.ReasonMonitorNotReporting, wantStatus: metav1.ConditionFalse},
		{name: "a SiteHealth the site doesn't control isn't relayed", monitoring: true,
			health: &health{controlled: false, observed: ago(0), checks: healthy}, wantSent: true, want: notReporting,
			wantReason: v1alpha1.ReasonMonitorNotReporting, wantStatus: metav1.ConditionFalse},
		{name: "a SiteHealth never observed isn't reporting", monitoring: true,
			health: &health{controlled: true}, wantSent: true, want: notReporting,
			wantReason: v1alpha1.ReasonMonitorNotReporting, wantStatus: metav1.ConditionFalse},
		{name: "a SiteHealth with no checks isn't reporting", monitoring: true,
			health: &health{controlled: true, observed: ago(0)}, wantSent: true, want: notReporting,
			wantReason: v1alpha1.ReasonMonitorNotReporting, wantStatus: metav1.ConditionFalse},
		{name: "checks sitehealth refuses aren't relayed", monitoring: true,
			health: &health{controlled: true, observed: ago(0), checks: append([]v1alpha1.SiteHealthCheck{{
				Name: "monitor", State: "UNKNOWN", LastTransitionTime: metav1.NewTime(now)}}, healthy...)},
			wantSent: true, want: notReporting,
			wantReason: v1alpha1.ReasonMonitorNotReporting, wantStatus: metav1.ConditionFalse},
		{name: "60s old is still fresh", monitoring: true,
			health:   &health{controlled: true, observed: ago(60 * time.Second), checks: healthy},
			wantSent: true, want: &dataplane.HeartbeatHealth{Age: 60 * time.Second, Checks: []sitehealth.Check{
				{Name: "frontend", State: sitehealth.Healthy, Reason: "frontend is answering"}}},
			wantReason: v1alpha1.ReasonMonitorReporting, wantStatus: metav1.ConditionTrue},
		{name: "61s old is stale", monitoring: true,
			health:   &health{controlled: true, observed: ago(61 * time.Second), checks: healthy},
			wantSent: true, want: &dataplane.HeartbeatHealth{Age: 61 * time.Second, Checks: []sitehealth.Check{
				{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: "monitor stale"}}},
			wantReason: v1alpha1.ReasonMonitorStale, wantStatus: metav1.ConditionFalse},
		{name: "a heartbeat interval over 60s is slow", monitoring: true, interval: 61 * time.Second,
			health:   &health{controlled: true, observed: ago(5 * time.Second), checks: healthy},
			wantSent: true, want: &dataplane.HeartbeatHealth{Age: 5 * time.Second, Checks: []sitehealth.Check{
				{Name: "frontend", State: sitehealth.Healthy, Reason: "frontend is answering"}}},
			wantReason: v1alpha1.ReasonSlowHeartbeat, wantStatus: metav1.ConditionFalse},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			site := &v1alpha1.Site{
				Name: fmt.Sprintf("relay-%d", i),
				Spec: v1alpha1.SiteSpec{
					CredentialsSecretName: "s",
					Temporal:              &v1alpha1.SiteTemporal{HostPort: "t:7233"},
					Monitoring:            &v1alpha1.SiteMonitoring{Enabled: tt.monitoring},
				},
			}
			require.NoError(t, k8sClient.Create(t.Context(), site))
			t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })

			if tt.health != nil {
				sh := &v1alpha1.SiteHealth{Name: site.Name}
				if tt.health.controlled {
					require.NoError(t, controllerutil.SetControllerReference(site, sh, k8sClient.Scheme()))
				}
				require.NoError(t, k8sClient.Create(t.Context(), sh))
				t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), sh) })
				if tt.health.observed != nil {
					observed := metav1.NewTime(now.Add(-*tt.health.observed))
					sh.Status = v1alpha1.SiteHealthStatus{ObservedTime: &observed, Checks: tt.health.checks}
					require.NoError(t, k8sClient.Status().Update(t.Context(), sh))
				}
			}

			interval := tt.interval
			if interval == 0 {
				interval = 30 * time.Second
			}
			got, cond, sent := sites.RelayHealth(t.Context(), k8sClient, site, interval, now)
			require.Equal(t, tt.wantSent, sent)
			if !tt.wantSent {
				require.Nil(t, got)
				return
			}
			require.Equal(t, tt.want, got)
			require.Equal(t, v1alpha1.ConditionMonitoring, cond.Type)
			require.Equal(t, tt.wantStatus, cond.Status)
			require.Equal(t, tt.wantReason, cond.Reason)
		})
	}
}
