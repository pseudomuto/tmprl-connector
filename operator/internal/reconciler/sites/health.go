package sites

import (
	"context"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
)

const (
	// monitorStaleAfter is how old the monitor's results may be and still be
	// relayed; older ones are reported as the monitor being stale.
	monitorStaleAfter = time.Minute

	// readTimeout bounds reading a Site's SiteHealth. The first read starts
	// a cache informer and waits for it to sync, which never happens if the
	// operator can't list SiteHealths (RBAC out of step with the image), and
	// one stuck read would hold up every Site's heartbeat.
	readTimeout = 5 * time.Second

	// futureSlack is how far in the future the monitor's results may be
	// stamped (its node's clock ahead of the operator's) and still count;
	// further, and they'd keep a dead monitor's results fresh past
	// monitorStaleAfter, so they're treated as not reporting.
	futureSlack = 30 * time.Second

	reasonMonitorStale        = "monitor stale"
	reasonMonitorNotReporting = "monitor not reporting"
)

// relayHealth decides what site's heartbeat says about its health, given
// how often the Site heartbeats and the time now. It returns the health to
// send, the Monitoring condition to set, and false when monitoring is off,
// in which case there's nothing to send and the condition goes. It relays
// only a SiteHealth the Site controls, which limits who can speak for the
// site's health to those who can write SiteHealths (the monitor and cluster
// admins; a controller reference can be set by anyone with create), and it
// never sends health sitehealth would refuse: what it can't relay, it
// reports as the monitor not reporting, so a bad SiteHealth never fails the
// heartbeat.
func relayHealth(ctx context.Context, c client.Reader, site *v1alpha1.Site, interval time.Duration,
	now time.Time) (*dataplane.HeartbeatHealth, metav1.Condition, bool) {
	if !site.Monitored() {
		return nil, metav1.Condition{}, false
	}

	health, reason, message := monitorHealth(ctx, c, site, now)
	cond := metav1.Condition{
		Type:               v1alpha1.ConditionMonitoring,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: site.Generation,
	}
	if reason == v1alpha1.ReasonMonitorReporting {
		cond.Status = metav1.ConditionTrue
	}
	// A slow heartbeat matters when the monitor is reporting; when it isn't,
	// that's the bigger problem, so its reason stays and the warning joins
	// the message.
	const slow = "spec.heartbeatInterval is over a minute, so the control plane reads the relayed health as stale"
	if interval > monitorStaleAfter {
		if reason == v1alpha1.ReasonMonitorReporting {
			cond.Status = metav1.ConditionFalse
			cond.Reason = v1alpha1.ReasonSlowHeartbeat
			cond.Message = slow
		} else {
			cond.Message += "; " + slow
		}
	}
	return health, cond, true
}

// monitorHealth reads site's SiteHealth and returns what to relay, with the
// condition's reason and message.
func monitorHealth(ctx context.Context, c client.Reader, site *v1alpha1.Site,
	now time.Time) (*dataplane.HeartbeatHealth, string, string) {
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	var sh v1alpha1.SiteHealth
	err := c.Get(readCtx, types.NamespacedName{Name: site.Name}, &sh)
	switch {
	case err != nil && !apierrors.IsNotFound(err):
		log.FromContext(ctx).Error(err, "reading the site's SiteHealth")
		return monitorOnly(0, reasonMonitorNotReporting), v1alpha1.ReasonMonitorNotReporting,
			"the site's SiteHealth couldn't be read"
	case err != nil, !metav1.IsControlledBy(&sh, site):
		return monitorOnly(0, reasonMonitorNotReporting), v1alpha1.ReasonMonitorNotReporting,
			"the monitor hasn't written this site's SiteHealth"
	case sh.Status.ObservedTime == nil || len(sh.Status.Checks) == 0:
		return monitorOnly(0, reasonMonitorNotReporting), v1alpha1.ReasonMonitorNotReporting,
			"the monitor hasn't reported any results yet"
	}

	if sh.Status.ObservedTime.After(now.Add(futureSlack)) {
		return monitorOnly(0, reasonMonitorNotReporting), v1alpha1.ReasonMonitorNotReporting,
			"the monitor's results are stamped in the future; check the clocks of the monitor's node and the operator's"
	}
	age := max(now.Sub(sh.Status.ObservedTime.Time), 0)
	if age > monitorStaleAfter {
		return monitorOnly(age, reasonMonitorStale), v1alpha1.ReasonMonitorStale,
			"the monitor's latest results are over a minute old"
	}

	checks := make([]sitehealth.Check, 0, len(sh.Status.Checks))
	for _, ch := range sh.Status.Checks {
		checks = append(checks, sitehealth.Check{Name: ch.Name, State: sitehealth.State(ch.State), Reason: ch.Reason})
	}
	if err := sitehealth.Validate(checks); err != nil {
		log.FromContext(ctx).Error(err, "not relaying the site's SiteHealth")
		return monitorOnly(0, reasonMonitorNotReporting), v1alpha1.ReasonMonitorNotReporting,
			"the monitor's results couldn't be relayed"
	}
	return &dataplane.HeartbeatHealth{Age: age, Checks: checks}, v1alpha1.ReasonMonitorReporting,
		"relaying the monitor's latest results"
}

// monitorOnly is health holding only the reserved monitor check, UNKNOWN
// for reason.
func monitorOnly(age time.Duration, reason string) *dataplane.HeartbeatHealth {
	return &dataplane.HeartbeatHealth{Age: age, Checks: []sitehealth.Check{
		{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: reason},
	}}
}
