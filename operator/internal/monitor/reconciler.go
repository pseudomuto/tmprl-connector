package monitor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"go.temporal.io/api/workflowservice/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/temporalconn"
	"github.com/pseudomuto/tmprl-connector/internal/temporalconn/adminpb"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor/checks"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/monitorcreds"
)

const (
	// The reasons every check gets when the monitor can't run them. Causes
	// are only logged.
	reasonNoCredentials   = "credentials aren't available"
	reasonInvalidSettings = "connection settings are invalid"
	reasonTimedOut        = "check timed out"

	// workers is how many Sites are checked at once, so one Site's slow
	// checks don't stretch every other Site's interval.
	workers = 4
)

type (
	// Dialer connects to a Site's cluster and returns the checks' Target and
	// the connection to close once they're done.
	Dialer func(c temporalconn.Config, selector string) (checks.Target, io.Closer, error)

	// Reconciler checks each monitored Site every Interval and writes its
	// SiteHealth. See the package doc.
	Reconciler struct {
		client.Client
		Scheme *runtime.Scheme

		// Namespace is the monitor's own, where the credentials copies are.
		Namespace string
		// Interval is how often each Site is checked.
		Interval time.Duration
		// Timeout bounds each check.
		Timeout time.Duration

		// Checks are the checks run on every Site, in order.
		Checks []checks.Check
		// Tracker damps each Site's results across runs.
		Tracker *Tracker
		// Dial connects to a Site's cluster for one run.
		Dial Dialer
		// Now is the clock.
		Now func() time.Time

		mu      sync.Mutex
		lastRun map[string]time.Time
	}
)

// Dial is the real Dialer: the frontend and admin clients share one
// connection, and Prometheus is set when c has a URL.
func Dial(c temporalconn.Config, selector string) (checks.Target, io.Closer, error) {
	conn, err := temporalconn.Frontend(c)
	if err != nil {
		return checks.Target{}, nil, err
	}

	t := checks.Target{
		Frontend: workflowservice.NewWorkflowServiceClient(conn),
		Admin:    adminpb.NewAdminServiceClient(conn),
		Selector: selector,
	}
	if c.PrometheusURL != "" {
		prom, err := temporalconn.Prometheus(c)
		if err != nil {
			_ = conn.Close()
			return checks.Target{}, nil, err
		}
		t.Prometheus = prom
	}
	return t, conn, nil
}

// Reconcile checks the Site named in req and writes its SiteHealth, or
// deletes it when the Site isn't monitored.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("site", req.Name)

	site, monitored, err := r.site(ctx, req.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !monitored {
		return ctrl.Result{}, r.stop(ctx, req.Name, site)
	}

	// Events (a copy or spec change, the first SiteHealth, a write retry) can
	// reconcile between intervals; running then would let extra runs count
	// toward a recovery, so wait out at least half an interval.
	if wait := r.untilNextRun(site.Name); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, nil
	}

	if err := r.seed(ctx, site); err != nil {
		return ctrl.Result{}, err
	}
	observed := r.observe(ctx, logger, site)
	reported := r.Tracker.Observe(site.Name, observed, r.Now())

	// The Site may have gone, or stopped being monitored, while the checks
	// ran: never write a SiteHealth for it then.
	site, monitored, err = r.site(ctx, req.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !monitored {
		return ctrl.Result{}, r.stop(ctx, req.Name, site)
	}

	if err := r.write(ctx, site, reported); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: r.Interval}, nil
}

// SetupWithManager registers the reconciler with mgr. Only spec changes to
// Sites and SiteHealths trigger a run, so the operator's status updates and
// the monitor's own writes don't re-run the checks between intervals.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	switch {
	case r.Namespace == "":
		return errors.New("monitor: no namespace")
	case r.Interval <= 0:
		return errors.New("monitor: the interval must be positive")
	case r.Timeout <= 0:
		return errors.New("monitor: the check timeout must be positive")
	}

	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: workers}).
		For(&v1alpha1.Site{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&v1alpha1.SiteHealth{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.siteForCopy)).
		Named("site-health").
		Complete(r)
}

// site reads the Site named name, and reports whether it's monitored. A
// missing Site is nil and not monitored.
func (r *Reconciler) site(ctx context.Context, name string) (*v1alpha1.Site, bool, error) {
	var site v1alpha1.Site
	if err := r.Get(ctx, types.NamespacedName{Name: name}, &site); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("reading site %s: %w", name, err)
	}
	monitored := site.Spec.Monitoring != nil && site.Spec.Monitoring.Enabled && site.Spec.Temporal != nil
	return &site, monitored, nil
}

// observe runs every check on site, or reports why it can't.
func (r *Reconciler) observe(ctx context.Context, logger logr.Logger, site *v1alpha1.Site) []Observation {
	tmp := site.Spec.Temporal
	cfg := temporalconn.Config{HostPort: tmp.HostPort, ServerName: tmp.ServerName, TLS: tmp.TLS}
	selector := ""
	if tmp.Prometheus != nil {
		cfg.PrometheusURL = tmp.Prometheus.URL
		selector = tmp.Prometheus.Selector
	}

	if tmp.CredentialsSecretName != "" {
		var secret corev1.Secret
		key := types.NamespacedName{Namespace: r.Namespace, Name: monitorcreds.SecretName(site.Name)}
		if err := r.Get(ctx, key, &secret); err != nil {
			if !apierrors.IsNotFound(err) {
				logger.Error(err, "reading the Temporal credentials copy")
			}
			return r.all(reasonNoCredentials)
		}
		cfg.Credentials = temporalconn.MapCredentials(secret.Data)
	}

	if cfg.HostPort == "" {
		logger.Info("not checking: no frontend address")
		return r.all(reasonInvalidSettings)
	}
	if err := cfg.Validate(); err != nil {
		logger.Error(err, "not checking: the connection settings don't validate")
		return r.all(reasonInvalidSettings)
	}

	target, closer, err := r.Dial(cfg, selector)
	if err != nil {
		logger.Error(err, "not checking: dialing the cluster")
		return r.all(reasonInvalidSettings)
	}
	defer func() { _ = closer.Close() }()
	target.Site = site.Name
	target.Now = r.Now

	pctx, cancel := context.WithTimeout(ctx, r.Timeout)
	target = checks.WithPreflight(pctx, target)
	cancel()

	return r.run(ctx, logger, target)
}

// run runs every check concurrently. Each gets a deadline at nine tenths of
// Timeout, so one that honors it (a frontend call that times out) reports
// its own result; one still running at Timeout is reported as timed out
// and left to finish. Causes are logged, never reported.
func (r *Reconciler) run(ctx context.Context, logger logr.Logger, target checks.Target) []Observation {
	out := make([]Observation, len(r.Checks))
	var wg sync.WaitGroup
	for i, c := range r.Checks {
		wg.Go(func() {
			cctx, cancel := context.WithTimeout(ctx, r.Timeout*9/10)
			defer cancel()
			wait, stop := context.WithTimeout(ctx, r.Timeout)
			defer stop()

			done := make(chan checks.Result, 1)
			go func() { done <- c.Run(cctx, target) }()

			var res checks.Result
			select {
			case res = <-done:
			case <-wait.Done():
				select {
				case res = <-done: // it finished just as time ran out
				default:
					res = checks.Result{State: sitehealth.Unknown, Reason: reasonTimedOut, Cause: wait.Err()}
				}
			}
			if res.Cause != nil {
				logger.Info("check didn't pass", "check", c.Name(), "state", res.State, "reason", res.Reason,
					"cause", res.Cause.Error())
			}
			out[i] = Observation{Name: c.Name(), State: res.State, Reason: res.Reason}
		})
	}
	wg.Wait()
	return out
}

// untilNextRun is how long site must wait before its next run, or zero
// when it can run now, in which case its run starts now.
func (r *Reconciler) untilNextRun(site string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastRun == nil {
		r.lastRun = map[string]time.Time{}
	}
	now := r.Now()
	if last, ok := r.lastRun[site]; ok {
		if since := now.Sub(last); since < r.Interval/2 {
			return r.Interval - since
		}
	}
	r.lastRun[site] = now
	return 0
}

// seed starts tracking site from the SiteHealth a previous monitor wrote,
// if the Site controls one and the tracker doesn't know the Site yet.
func (r *Reconciler) seed(ctx context.Context, site *v1alpha1.Site) error {
	var health v1alpha1.SiteHealth
	if err := r.Get(ctx, types.NamespacedName{Name: site.Name}, &health); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading the SiteHealth for %s: %w", site.Name, err)
	}
	if !metav1.IsControlledBy(&health, site) {
		return nil
	}

	reported := make([]Reported, 0, len(health.Status.Checks))
	for _, c := range health.Status.Checks {
		reported = append(reported, Reported{
			Name: c.Name, State: sitehealth.State(c.State), Reason: c.Reason, Since: c.LastTransitionTime.Time,
		})
	}
	r.Tracker.Seed(site.Name, reported)
	return nil
}

// all reports every check UNKNOWN for reason.
func (r *Reconciler) all(reason string) []Observation {
	out := make([]Observation, 0, len(r.Checks))
	for _, c := range r.Checks {
		out = append(out, Observation{Name: c.Name(), State: sitehealth.Unknown, Reason: reason})
	}
	return out
}

// write creates site's SiteHealth if needed and sets its status. A
// SiteHealth with the Site's name that the Site doesn't control is left
// alone and reported.
func (r *Reconciler) write(ctx context.Context, site *v1alpha1.Site, reported []Reported) error {
	var health v1alpha1.SiteHealth
	err := r.Get(ctx, types.NamespacedName{Name: site.Name}, &health)
	switch {
	case apierrors.IsNotFound(err):
		health = v1alpha1.SiteHealth{Name: site.Name}
		if err := controllerutil.SetControllerReference(site, &health, r.Scheme); err != nil {
			return fmt.Errorf("owning the SiteHealth for %s: %w", site.Name, err)
		}
		if err := r.Create(ctx, &health); err != nil {
			return fmt.Errorf("creating the SiteHealth for %s: %w", site.Name, err)
		}
	case err != nil:
		return fmt.Errorf("reading the SiteHealth for %s: %w", site.Name, err)
	case !metav1.IsControlledBy(&health, site):
		return fmt.Errorf("SiteHealth %s exists and isn't controlled by its site, so it's left alone", site.Name)
	}

	now := metav1.NewTime(r.Now())
	health.Status.ObservedTime = &now
	health.Status.Checks = make([]v1alpha1.SiteHealthCheck, 0, len(reported))
	for _, rep := range reported {
		health.Status.Checks = append(health.Status.Checks, v1alpha1.SiteHealthCheck{
			Name:               rep.Name,
			State:              string(rep.State),
			Reason:             rep.Reason,
			LastTransitionTime: metav1.NewTime(rep.Since),
		})
	}
	if err := r.Status().Update(ctx, &health); err != nil {
		return fmt.Errorf("updating the SiteHealth for %s: %w", site.Name, err)
	}
	return nil
}

// stop deletes name's SiteHealth when its Site controls it (or, with the
// Site gone, when it names a Site of that name as controller), and forgets
// the Site's history.
func (r *Reconciler) stop(ctx context.Context, name string, site *v1alpha1.Site) error {
	r.Tracker.Forget(name)
	r.mu.Lock()
	delete(r.lastRun, name)
	r.mu.Unlock()

	var health v1alpha1.SiteHealth
	if err := r.Get(ctx, types.NamespacedName{Name: name}, &health); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading the SiteHealth for %s: %w", name, err)
	}

	owned := false
	if site != nil {
		owned = metav1.IsControlledBy(&health, site)
	} else if ref := metav1.GetControllerOf(&health); ref != nil {
		owned = ref.Kind == "Site" && ref.APIVersion == v1alpha1.GroupVersion.String() && ref.Name == name
	}
	if !owned {
		return nil
	}

	err := r.Delete(ctx, &health, client.Preconditions{UID: &health.UID})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting the SiteHealth for %s: %w", name, err)
	}
	return nil
}

// siteForCopy maps a credentials copy in the monitor's namespace to its
// Site.
func (r *Reconciler) siteForCopy(_ context.Context, o client.Object) []reconcile.Request {
	if o.GetNamespace() != r.Namespace {
		return nil
	}
	site := o.GetLabels()[monitorcreds.SiteLabel]
	if site == "" {
		return nil
	}
	return []reconcile.Request{{Name: site}}
}
