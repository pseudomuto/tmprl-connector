package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/status"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/sitecreds"
	taskjobs "github.com/pseudomuto/tmprl-connector/operator/internal/tasks"
)

const (
	// reportInterval is how often a running task is reported RUNNING again,
	// so the control plane doesn't time it out.
	reportInterval = time.Hour

	// waitInterval is how long a Task waits to try again when its Site's
	// credentials can't be used.
	waitInterval = 30 * time.Second

	// Fixed reasons, safe to send to the data plane.
	reasonInvalidResult = "invalid result"
	reasonJobFailed     = "the task's Job failed"
	reasonJobMissing    = "the task's Job was deleted before it finished"
	reasonNameTaken     = "a Job or Secret not created for the task already has its name"
	reasonTasksDisabled = "the site doesn't run tasks"
	reasonEnded         = "the control plane already finished the task"
	reasonSiteGone      = "site no longer exists"
	reasonNoTemporal    = "the site doesn't share Temporal access"

	// Reasons naming the Site's Temporal credentials Secret, never its data.
	reasonFmtTemporalSecretMissing = "Temporal credentials Secret %s/%s doesn't exist"
	reasonFmtTemporalSecretEmpty   = "Temporal credentials Secret %s/%s holds no recognized keys"

	// reasonFmtTemporalSecretIdentity refuses a source that's a site's
	// identity Secret: its tls.crt and tls.key are among the keys copied.
	reasonFmtTemporalSecretIdentity = "Temporal credentials Secret %s/%s is a site's identity Secret"
)

var (
	// errNameTaken means the task's Job or result Secret name is held by an
	// object the Task doesn't own.
	errNameTaken = errors.New("name taken")

	// errSiteGone means the Task's Site doesn't exist.
	errSiteGone = errors.New("site not found")

	// states maps each phase reported to the data plane to its report
	// state. Ended is never reported.
	states = map[string]taskstate.State{
		v1alpha1.TaskPhaseAccepted:  taskstate.Accepted,
		v1alpha1.TaskPhaseRunning:   taskstate.Running,
		v1alpha1.TaskPhaseSucceeded: taskstate.Succeeded,
		v1alpha1.TaskPhaseFailed:    taskstate.Failed,
		v1alpha1.TaskPhaseCancelled: taskstate.Cancelled,
	}
)

type (
	// DataPlane is what the reconciler needs from the data plane;
	// *dataplane.Client implements it.
	DataPlane interface {
		// Report tells the data plane a task's state, presenting site's
		// creds. A wrapped dataplane.ErrTaskGone means the control plane
		// already finished the task.
		Report(ctx context.Context, site string, creds *dataplane.Credentials, r dataplane.Report) error
	}

	// Reconciler reconciles Tasks: it runs each one as a Job in
	// TaskNamespace and reports it to the data plane with its Site's
	// credentials. See the package documentation for the lifecycle.
	Reconciler struct {
		client.Client

		// APIReader reads straight from the API server. The reconciler reads
		// Tasks, Jobs, and result Secrets through it, so it never acts on a
		// stale cached copy: a cached Task a step behind could start a Job
		// for a task already cancelled, and a cached result Secret could miss
		// what the task wrote just before its Job finished. Nil means Client.
		APIReader client.Reader

		// Scheme is the manager's runtime scheme, which knows the core
		// Kubernetes and tmprl API types.
		Scheme *runtime.Scheme

		// DataPlane receives the reports.
		DataPlane DataPlane

		// Access checks the permissions a task asks for.
		Access accessReviewer

		// Namespace is where the Sites' credentials Secrets live: the
		// operator's own namespace.
		Namespace string

		// TaskNamespace is where Tasks, their Jobs, and their result Secrets
		// live. It's never Namespace. Tasks anywhere else are ignored.
		TaskNamespace string

		// Now returns the current time. Nil means time.Now.
		Now func() time.Time
	}
)

// Reconcile moves a Task one step through its lifecycle and records the
// step in its status.
//
// Report failures other than dataplane.ErrTaskGone, and Kubernetes API
// errors, are returned so controller-runtime retries them with backoff; the
// Task's phase doesn't change until the data plane acknowledges a report.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Namespace != r.TaskNamespace {
		// Jobs only ever run in the task namespace.
		return ctrl.Result{}, nil
	}

	var task v1alpha1.Task
	if err := r.reader().Get(ctx, req.NamespacedName, &task); err != nil {
		// Deleted between enqueue and fetch; nothing to do.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !task.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	orig := task.Status.DeepCopy()
	result, deleted, err := r.step(ctx, &task)
	if deleted {
		return result, err
	}

	if !equality.Semantic.DeepEqual(orig, &task.Status) {
		if uerr := r.Status().Update(ctx, &task); uerr != nil {
			return ctrl.Result{}, errors.Join(err, fmt.Errorf("updating status for Task %s: %w", req, uerr))
		}
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	return result, nil
}

// SetupWithManager checks the reconciler is complete and registers it with
// the manager. Besides Tasks, it watches the Jobs they own, so a finished
// Job is reported at once.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	switch {
	case r.DataPlane == nil:
		return errors.New("the Task reconciler needs a data plane")
	case r.Access == nil:
		return errors.New("the Task reconciler needs an access reviewer")
	case r.Namespace == "":
		return errors.New("the Task reconciler needs the operator's namespace")
	case r.TaskNamespace == "":
		return errors.New("the Task reconciler needs a task namespace")
	case r.TaskNamespace == r.Namespace:
		return fmt.Errorf("the task namespace must not be the operator's namespace (%s), which holds the "+
			"site credentials", r.Namespace)
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Task{}).
		Owns(&batchv1.Job{}).
		Named("task").
		Complete(r)
}

// step takes task's next step, updating its status in place. deleted means
// the Task was deleted, so there's no status to write.
func (r *Reconciler) step(ctx context.Context, task *v1alpha1.Task) (result ctrl.Result, deleted bool, err error) {
	if finished(task.Status.Phase) {
		// A copy whose delete failed when the task finished is retried
		// here.
		return r.finish(ctx, task)
	}

	// Stopping work needs no credentials, so a cancelled task's running Job
	// is deleted first. CANCELLED is reported below once the credentials
	// are usable. A finished Job is kept: its outcome is reported instead.
	if err := r.stopCancelled(ctx, task); err != nil {
		return ctrl.Result{}, false, err
	}

	// Every step from here reports, so the Site's credentials come first:
	// without them nothing is created.
	site, creds, err := r.credentials(ctx, task)
	switch {
	case errors.Is(err, errSiteGone):
		if err := r.endWithoutSite(ctx, task); err != nil {
			return ctrl.Result{}, false, err
		}
		return r.finish(ctx, task)
	case err != nil || creds == nil:
		return ctrl.Result{RequeueAfter: waitInterval}, false, err
	}

	switch phase := task.Status.Phase; {
	case phase == "":
		err = r.report(ctx, task, creds, v1alpha1.TaskPhaseAccepted, "", nil)
	case phase == v1alpha1.TaskPhaseAccepted && task.Spec.Cancel:
		err = r.cancel(ctx, task, creds)
	case phase == v1alpha1.TaskPhaseAccepted:
		result, err = r.start(ctx, task, site, creds)
	case phase == v1alpha1.TaskPhaseRunning:
		result, err = r.watch(ctx, task, creds)
	default:
		return ctrl.Result{}, false, fmt.Errorf("task %s has unknown phase %q", task.Name, phase)
	}

	if err == nil && finished(task.Status.Phase) {
		return r.finish(ctx, task)
	}
	return result, false, err
}

// credentials returns task's Site and its credentials. When the Site is
// gone it returns errSiteGone. When its credentials are invalid or for
// another site, it returns nil credentials and no error, and sets the
// Reported condition to say why.
func (r *Reconciler) credentials(ctx context.Context,
	task *v1alpha1.Task) (*v1alpha1.Site, *dataplane.Credentials, error) {
	var site v1alpha1.Site
	if err := r.Get(ctx, types.NamespacedName{Name: task.Spec.SiteName}, &site); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, fmt.Errorf("site %q: %w", task.Spec.SiteName, errSiteGone)
		}
		return nil, nil, fmt.Errorf("reading Site %q for Task %s: %w", task.Spec.SiteName, task.Name, err)
	}

	_, creds, err := sitecreds.Load(ctx, r.Client, r.Namespace, &site)
	switch {
	case sitecreds.IsInvalid(err):
		setReported(task, metav1.ConditionFalse, v1alpha1.ReasonCredentialsInvalid, err.Error())
		return nil, nil, nil
	case err != nil:
		return nil, nil, err
	case creds.SiteID != site.Name:
		setReported(task, metav1.ConditionFalse, v1alpha1.ReasonSiteMismatch, fmt.Sprintf(
			"the certificate in Secret %s/%s is for site %q, not %q",
			r.Namespace, site.Spec.CredentialsSecretName, creds.SiteID, site.Name))
		return nil, nil, nil
	}

	return &site, creds, nil
}

// start runs an Accepted task: it checks the manifest and permissions, and
// only when both pass creates the result Secret and the Job and reports
// RUNNING. It runs again after a crash or a failed report, so every check
// is repeated and every create tolerates an object it made earlier.
func (r *Reconciler) start(ctx context.Context, task *v1alpha1.Task, site *v1alpha1.Site,
	creds *dataplane.Credentials) (ctrl.Result, error) {
	if site.Spec.Tasks == nil {
		return ctrl.Result{}, r.refuse(ctx, task, creds, reasonTasksDisabled)
	}
	if task.Spec.TemporalAccess && site.Spec.Temporal == nil {
		return ctrl.Result{}, r.refuse(ctx, task, creds, reasonNoTemporal)
	}

	sa := site.Spec.Tasks.ServiceAccountName
	job, err := taskjobs.BuildJob([]byte(task.Spec.Manifest), taskjobs.JobParams{
		TaskID:         task.Name,
		Site:           site.Name,
		Namespace:      r.TaskNamespace,
		ServiceAccount: sa,
		AllowedImages:  site.Spec.Tasks.AllowedImages,
		Owner:          *metav1.NewControllerRef(task, v1alpha1.GroupVersion.WithKind("Task")),
		Temporal:       temporalAccess(task, site),
	})
	if rejected, ok := errors.AsType[*taskjobs.RejectedError](err); ok {
		return ctrl.Result{}, r.refuse(ctx, task, creds, rejected.Reason)
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("building the Job for Task %s: %w", task.Name, err)
	}

	for _, p := range task.Spec.Permissions {
		allowed, err := r.Access.Allowed(ctx, r.TaskNamespace, sa, p)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("checking Task %s's permissions: %w", task.Name, err)
		}
		if !allowed {
			return ctrl.Result{}, r.refuse(ctx, task, creds, "permission denied: "+p.Verb+" "+describePermission(p))
		}
	}

	var source *corev1.Secret
	if task.Spec.TemporalAccess && site.Spec.Temporal.CredentialsSecretName != "" {
		var reason string
		source, reason, err = r.temporalSource(ctx, site)
		switch {
		case err != nil:
			return ctrl.Result{}, err
		case reason != "":
			return ctrl.Result{}, r.refuse(ctx, task, creds, reason)
		}
	}

	// The Job's name is checked before the copy is made, so a Job the Task
	// doesn't own never gets the chance to mount it. A Job an earlier
	// attempt made that has already finished needs no copy either.
	existing, err := r.existingJob(ctx, task)
	var jobDone bool
	if existing != nil {
		jobDone, _, _ = jobFinished(existing)
	}
	if err == nil {
		err = r.createResultSecret(ctx, task)
	}
	switch {
	case err != nil:
	case jobDone:
		err = r.deleteTemporalSecret(ctx, task)
	case source != nil:
		err = r.ensureTemporalSecret(ctx, task, source)
	}
	if err == nil {
		err = r.createJob(ctx, task, job)
	}
	switch {
	case errors.Is(err, errNameTaken):
		return ctrl.Result{}, r.refuse(ctx, task, creds, reasonNameTaken)
	case err != nil:
		return ctrl.Result{}, err
	}

	if err := r.report(ctx, task, creds, v1alpha1.TaskPhaseRunning, "", nil); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{RequeueAfter: reportInterval}, nil
}

// refuse fails an Accepted task without running it. A Job and Temporal
// credentials copy left by an earlier attempt (one that crashed before
// recording Running) are deleted first, so nothing that failed a check
// keeps running or keeps the credentials.
func (r *Reconciler) refuse(ctx context.Context, task *v1alpha1.Task, creds *dataplane.Credentials,
	reason string) error {
	if err := r.stopJob(ctx, task); err != nil {
		return err
	}
	return r.report(ctx, task, creds, v1alpha1.TaskPhaseFailed, reason, nil)
}

// watch checks a Running task's Job: it reports the outcome once the Job
// finishes, cancels it when asked, and otherwise reports RUNNING again
// every reportInterval.
func (r *Reconciler) watch(ctx context.Context, task *v1alpha1.Task,
	creds *dataplane.Credentials) (ctrl.Result, error) {
	job, err := r.ownedJob(ctx, task)
	if err != nil {
		return ctrl.Result{}, err
	}
	if job == nil {
		if task.Spec.Cancel {
			// An earlier attempt deleted the Job but its CANCELLED report
			// failed.
			return ctrl.Result{}, r.cancel(ctx, task, creds)
		}
		// Nothing runs that needs the credentials any more.
		if err := r.deleteTemporalSecret(ctx, task); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.report(ctx, task, creds, v1alpha1.TaskPhaseFailed, reasonJobMissing, nil)
	}

	if done, failed, msg := jobFinished(job); done {
		// Nothing runs that needs the credentials any more, so they go
		// before the report, which may fail and be retried for a long time.
		if err := r.deleteTemporalSecret(ctx, task); err != nil {
			return ctrl.Result{}, err
		}

		result, valid, err := r.result(ctx, task)
		switch {
		case err != nil:
			return ctrl.Result{}, err
		case !valid:
			// Keep why the Job failed: the invalid result is only the
			// second problem.
			reason := reasonInvalidResult
			if failed {
				if msg == "" {
					msg = reasonJobFailed
				}
				reason = msg + "; " + reasonInvalidResult
			}
			return ctrl.Result{}, r.report(ctx, task, creds, v1alpha1.TaskPhaseFailed, reason, nil)
		case failed:
			if msg == "" {
				msg = reasonJobFailed
			}
			return ctrl.Result{}, r.report(ctx, task, creds, v1alpha1.TaskPhaseFailed, msg, result)
		default:
			return ctrl.Result{}, r.report(ctx, task, creds, v1alpha1.TaskPhaseSucceeded, "", result)
		}
	}

	if task.Spec.Cancel {
		return ctrl.Result{}, r.cancel(ctx, task, creds)
	}

	now := r.now()
	if last := task.Status.LastReportedAt; last != nil {
		if due := last.Add(reportInterval); now.Before(due) {
			return ctrl.Result{RequeueAfter: due.Sub(now)}, nil
		}
	}

	if err := r.report(ctx, task, creds, v1alpha1.TaskPhaseRunning, "", nil); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: reportInterval}, nil
}

// cancel deletes task's Job and Temporal credentials copy, if it has them,
// and reports CANCELLED.
func (r *Reconciler) cancel(ctx context.Context, task *v1alpha1.Task, creds *dataplane.Credentials) error {
	if err := r.stopJob(ctx, task); err != nil {
		return err
	}
	return r.report(ctx, task, creds, v1alpha1.TaskPhaseCancelled, "", nil)
}

// report sends the report that moves task to phase, presenting its Site's
// creds, and records the phase once the data plane acknowledges it. When
// the data plane answers that the task is gone, the task ends instead.
func (r *Reconciler) report(ctx context.Context, task *v1alpha1.Task, creds *dataplane.Credentials,
	phase, reason string, result []byte) error {
	state := states[phase]
	reason = taskstate.CapReason(reason)

	err := r.DataPlane.Report(ctx, task.Spec.SiteName, creds, dataplane.Report{
		TaskID: task.Name,
		State:  state,
		Reason: reason,
		Result: result,
	})
	switch {
	case errors.Is(err, dataplane.ErrTaskGone):
		return r.end(ctx, task)
	case err != nil:
		st := status.Convert(err)
		setReported(task, metav1.ConditionFalse, v1alpha1.ReasonReportFailed,
			fmt.Sprintf("reporting %s failed: %s: %s", state, st.Code(), st.Message()))
		return fmt.Errorf("reporting Task %s as %s: %w", task.Name, state, err)
	}

	now := metav1.NewTime(r.now())
	task.Status.Phase = phase
	task.Status.ReportedPhase = phase
	task.Status.Reason = reason
	task.Status.LastReportedAt = &now
	if phase == v1alpha1.TaskPhaseRunning {
		task.Status.JobName = taskjobs.JobName(task.Name)
	}
	if finished(phase) {
		task.Status.FinishedAt = &now
	}
	setReported(task, metav1.ConditionTrue, v1alpha1.ReasonReported, "the data plane acknowledged "+string(state))

	return nil
}

// end stops a task the control plane already finished: it deletes the
// task's Job and marks it Ended, so it's never reported again.
func (r *Reconciler) end(ctx context.Context, task *v1alpha1.Task) error {
	if err := r.stopJob(ctx, task); err != nil {
		return err
	}

	now := metav1.NewTime(r.now())
	task.Status.Phase = v1alpha1.TaskPhaseEnded
	task.Status.Reason = reasonEnded
	task.Status.FinishedAt = &now
	setReported(task, metav1.ConditionFalse, v1alpha1.ReasonTaskEnded, reasonEnded)

	return nil
}

// endWithoutSite stops a task whose Site no longer exists: with no
// credentials it can't be reported, so its Job is deleted and it's marked
// Ended.
func (r *Reconciler) endWithoutSite(ctx context.Context, task *v1alpha1.Task) error {
	if err := r.stopJob(ctx, task); err != nil {
		return err
	}

	now := metav1.NewTime(r.now())
	task.Status.Phase = v1alpha1.TaskPhaseEnded
	task.Status.Reason = reasonSiteGone
	task.Status.FinishedAt = &now
	setReported(task, metav1.ConditionFalse, v1alpha1.ReasonSiteNotFound,
		fmt.Sprintf("site %q no longer exists", task.Spec.SiteName))

	return nil
}

// stopCancelled deletes the Job of a task with spec.cancel, unless the Job
// already finished (its outcome is reported instead), and its Temporal
// credentials copy either way. The copy's delete is retried on every pass,
// even once the Job is gone.
func (r *Reconciler) stopCancelled(ctx context.Context, task *v1alpha1.Task) error {
	if !task.Spec.Cancel || task.Status.Phase == "" {
		return nil
	}

	job, err := r.ownedJob(ctx, task)
	if err != nil {
		return err
	}
	if job != nil {
		if done, _, _ := jobFinished(job); !done {
			if err := r.deleteJob(ctx, task); err != nil {
				return err
			}
		}
	}

	return r.deleteTemporalSecret(ctx, task)
}

// finish deletes a finished task's Temporal credentials copy, then cleans
// it up. Every path that finishes a task (refuse, cancel, end,
// endWithoutSite, and a reported outcome) comes through here, so no copy
// outlives the task's last reconcile.
//
// A failed delete doesn't stop the clean-up: it's returned (so it's
// retried with backoff) alongside whatever cleanUp does, and once the
// retention passes, deleting the Task takes the copy it owns with it.
func (r *Reconciler) finish(ctx context.Context, task *v1alpha1.Task) (ctrl.Result, bool, error) {
	delErr := r.deleteTemporalSecret(ctx, task)
	result, deleted, err := r.cleanUp(ctx, task)
	return result, deleted, errors.Join(delErr, err)
}

// cleanUp deletes a finished task once its retention has passed since it
// finished, and otherwise requeues it for then. Deleting the Task deletes
// the Job and result Secret it owns.
func (r *Reconciler) cleanUp(ctx context.Context, task *v1alpha1.Task) (ctrl.Result, bool, error) {
	if task.Status.FinishedAt == nil {
		// Only possible if someone edited the status; start the clock now
		// rather than keep the Task forever.
		now := metav1.NewTime(r.now())
		task.Status.FinishedAt = &now
	}

	retention, err := r.retention(ctx, task)
	if err != nil {
		return ctrl.Result{}, false, err
	}

	if wait := task.Status.FinishedAt.Add(retention).Sub(r.now()); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, false, nil
	}

	err = r.Delete(ctx, task,
		client.Preconditions{UID: &task.UID},
		client.PropagationPolicy(metav1.DeletePropagationBackground))
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, false, fmt.Errorf("deleting finished Task %s: %w", task.Name, err)
	}

	return ctrl.Result{}, true, nil
}

// retention returns how long to keep task after it finishes: its own
// retention, else its Site's, else v1alpha1.DefaultTaskRetention.
func (r *Reconciler) retention(ctx context.Context, task *v1alpha1.Task) (time.Duration, error) {
	if task.Spec.Retention != nil {
		return task.Spec.Retention.Duration, nil
	}

	var site v1alpha1.Site
	err := r.Get(ctx, types.NamespacedName{Name: task.Spec.SiteName}, &site)
	switch {
	case apierrors.IsNotFound(err):
		return v1alpha1.DefaultTaskRetention, nil
	case err != nil:
		return 0, fmt.Errorf("reading Site %q for Task %s's retention: %w", task.Spec.SiteName, task.Name, err)
	case site.Spec.Tasks != nil && site.Spec.Tasks.Retention != nil:
		return site.Spec.Tasks.Retention.Duration, nil
	}

	return v1alpha1.DefaultTaskRetention, nil
}

// createResultSecret creates task's empty result Secret, owned by the
// Task, unless the Task already owns one. It returns errNameTaken when
// something else holds the name: a Secret the task didn't start with could
// carry a forged result.
func (r *Reconciler) createResultSecret(ctx context.Context, task *v1alpha1.Task) error {
	secret := &corev1.Secret{
		Namespace: task.Namespace,
		Name:      taskjobs.ResultSecretName(task.Name),
		Type:      corev1.SecretTypeOpaque,
	}
	if err := controllerutil.SetControllerReference(task, secret, r.Scheme); err != nil {
		return fmt.Errorf("owning the result Secret for Task %s: %w", task.Name, err)
	}

	err := r.Create(ctx, secret)
	if !apierrors.IsAlreadyExists(err) {
		if err != nil {
			return fmt.Errorf("creating the result Secret for Task %s: %w", task.Name, err)
		}
		return nil
	}

	var existing corev1.Secret
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(secret), &existing); err != nil {
		return fmt.Errorf("reading the result Secret for Task %s: %w", task.Name, err)
	}
	if !metav1.IsControlledBy(&existing, task) {
		return fmt.Errorf("result Secret %s/%s: %w", secret.Namespace, secret.Name, errNameTaken)
	}

	return nil
}

// temporalSource reads site's Temporal credentials Secret from the
// operator's namespace, straight from the API server so a Secret created
// just before the task isn't missed. A non-empty reason means the task
// must be refused: the Secret is missing, is a site's identity Secret
// (sitecreds.IsIdentity), or holds none of taskruntime.CredentialFiles().
// Reasons name the Secret, never its data.
func (r *Reconciler) temporalSource(ctx context.Context,
	site *v1alpha1.Site) (source *corev1.Secret, reason string, err error) {
	key := types.NamespacedName{Namespace: r.Namespace, Name: site.Spec.Temporal.CredentialsSecretName}

	var secret corev1.Secret
	if err := r.reader().Get(ctx, key, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Sprintf(reasonFmtTemporalSecretMissing, key.Namespace, key.Name), nil
		}
		return nil, "", fmt.Errorf("reading Temporal credentials Secret %s: %w", key, err)
	}

	identity, err := sitecreds.IsIdentity(ctx, r.Client, r.Namespace, &secret)
	if err != nil {
		return nil, "", fmt.Errorf("checking Temporal credentials Secret %s: %w", key, err)
	}
	if identity {
		return nil, fmt.Sprintf(reasonFmtTemporalSecretIdentity, key.Namespace, key.Name), nil
	}

	if len(temporalCredentials(&secret)) == 0 {
		return nil, fmt.Sprintf(reasonFmtTemporalSecretEmpty, key.Namespace, key.Name), nil
	}

	return &secret, "", nil
}

// ensureTemporalSecret creates task's copy of source, the Site's Temporal
// credentials, unless the Task already owns one. The copy is an Opaque
// Secret holding only taskruntime.CredentialFiles(), owned by the Task
// and nothing taken from source but those keys. An existing copy the Task
// owns is kept as it is (a retry after a crash), so a source edited since
// isn't copied again. It returns errNameTaken when something else holds
// the name: the task's gated containers would mount a Secret the operator
// didn't make.
func (r *Reconciler) ensureTemporalSecret(ctx context.Context, task *v1alpha1.Task, source *corev1.Secret) error {
	secret := &corev1.Secret{
		Namespace: task.Namespace,
		Name:      taskjobs.TemporalSecretName(task.Name),
		Type:      corev1.SecretTypeOpaque,
		Data:      temporalCredentials(source),
	}
	if err := controllerutil.SetControllerReference(task, secret, r.Scheme); err != nil {
		return fmt.Errorf("owning the Temporal credentials copy for Task %s: %w", task.Name, err)
	}

	err := r.Create(ctx, secret)
	if !apierrors.IsAlreadyExists(err) {
		if err != nil {
			return fmt.Errorf("creating the Temporal credentials copy for Task %s: %w", task.Name, err)
		}
		return nil
	}

	var existing corev1.Secret
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(secret), &existing); err != nil {
		return fmt.Errorf("reading the Temporal credentials copy for Task %s: %w", task.Name, err)
	}
	if !metav1.IsControlledBy(&existing, task) {
		return fmt.Errorf("temporal credentials copy %s/%s: %w", secret.Namespace, secret.Name, errNameTaken)
	}

	return nil
}

// createJob creates task's Job unless the Task already owns one. It
// returns errNameTaken when something else holds the name.
func (r *Reconciler) createJob(ctx context.Context, task *v1alpha1.Task, job *batchv1.Job) error {
	err := r.Create(ctx, job)
	if !apierrors.IsAlreadyExists(err) {
		if err != nil {
			return fmt.Errorf("creating the Job for Task %s: %w", task.Name, err)
		}
		return nil
	}

	existing, err := r.ownedJob(ctx, task)
	if err != nil {
		return err
	}
	if existing == nil {
		return fmt.Errorf("job %s/%s: %w", job.Namespace, job.Name, errNameTaken)
	}

	return nil
}

// ownedJob returns task's Job, or nil if there's none the Task owns.
func (r *Reconciler) ownedJob(ctx context.Context, task *v1alpha1.Task) (*batchv1.Job, error) {
	job, err := r.existingJob(ctx, task)
	if errors.Is(err, errNameTaken) {
		return nil, nil
	}
	return job, err
}

// existingJob returns task's Job, or nil if there's none. It returns
// errNameTaken when a Job the Task doesn't own has its name.
func (r *Reconciler) existingJob(ctx context.Context, task *v1alpha1.Task) (*batchv1.Job, error) {
	key := types.NamespacedName{Namespace: task.Namespace, Name: taskjobs.JobName(task.Name)}

	var job batchv1.Job
	if err := r.reader().Get(ctx, key, &job); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading Job %s: %w", key, err)
	}

	if !metav1.IsControlledBy(&job, task) {
		return nil, fmt.Errorf("job %s: %w", key, errNameTaken)
	}
	return &job, nil
}

// deleteJob deletes task's Job and its pods, if the Task owns one.
func (r *Reconciler) deleteJob(ctx context.Context, task *v1alpha1.Task) error {
	job, err := r.ownedJob(ctx, task)
	if err != nil || job == nil {
		return err
	}

	err = r.Delete(ctx, job,
		client.Preconditions{UID: &job.UID},
		client.PropagationPolicy(metav1.DeletePropagationBackground))
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting Job %s/%s: %w", job.Namespace, job.Name, err)
	}

	return nil
}

// deleteTemporalSecret deletes task's copy of the Site's Temporal
// credentials, if the Task owns one. It's safe to call on every reconcile:
// no copy is success, and a Secret something else owns is left alone. The
// delete is conditional on the UID read, so it can't remove a Secret that
// replaced the copy in between. The Task's owner reference is the backstop
// if a delete never succeeds.
func (r *Reconciler) deleteTemporalSecret(ctx context.Context, task *v1alpha1.Task) error {
	key := types.NamespacedName{Namespace: task.Namespace, Name: taskjobs.TemporalSecretName(task.Name)}

	var secret corev1.Secret
	if err := r.reader().Get(ctx, key, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading Temporal credentials copy %s: %w", key, err)
	}
	if !metav1.IsControlledBy(&secret, task) {
		return nil
	}

	err := r.Delete(ctx, &secret, client.Preconditions{UID: &secret.UID})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting Temporal credentials copy %s: %w", key, err)
	}

	return nil
}

// stopJob deletes task's Job, then its Temporal credentials copy, so a
// report that follows and fails never keeps the copy alive.
func (r *Reconciler) stopJob(ctx context.Context, task *v1alpha1.Task) error {
	if err := r.deleteJob(ctx, task); err != nil {
		return err
	}
	return r.deleteTemporalSecret(ctx, task)
}

// result reads the result task wrote to its result Secret. valid is false
// when the control plane would refuse the result (see taskresult.Normalize),
// or the Secret isn't the Task's. No Secret, or no result in it, is a valid
// empty result.
func (r *Reconciler) result(ctx context.Context, task *v1alpha1.Task) (result []byte, valid bool, err error) {
	key := types.NamespacedName{Namespace: task.Namespace, Name: taskjobs.ResultSecretName(task.Name)}

	var secret corev1.Secret
	if err := r.reader().Get(ctx, key, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("reading result Secret %s: %w", key, err)
	}

	if !metav1.IsControlledBy(&secret, task) {
		return nil, false, nil
	}

	data := secret.Data[taskruntime.ResultKey]
	if len(data) == 0 {
		return nil, true, nil
	}
	if _, err := taskresult.Normalize(data); err != nil {
		return nil, false, nil
	}

	return data, true, nil
}

// now returns the current time.
func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// reader returns the reader that bypasses the cache.
func (r *Reconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// describePermission renders p as group/resource[/name], or
// resource[/name] for the core group.
func describePermission(p v1alpha1.TaskPermission) string {
	s := p.Resource
	if p.Group != "" {
		s = p.Group + "/" + s
	}
	if p.Name != "" {
		s += "/" + p.Name
	}
	return s
}

// temporalAccess returns the Temporal access task's gated containers get
// from site, or nil when the task didn't ask for it. Only a Site with
// spec.temporal may be passed for a task that asks. The copy is mounted
// only when the Site names a credentials Secret: a cluster with no auth
// gets the connection details alone.
func temporalAccess(task *v1alpha1.Task, site *v1alpha1.Site) *taskjobs.TemporalAccess {
	if !task.Spec.TemporalAccess {
		return nil
	}

	t := site.Spec.Temporal
	access := &taskjobs.TemporalAccess{
		HostPort:      t.HostPort,
		ServerName:    t.ServerName,
		TLS:           t.TLS,
		AllowedImages: t.AllowedImages,
	}
	if p := t.Prometheus; p != nil {
		access.PrometheusURL = p.URL
		access.PrometheusSelector = p.Selector
	}
	if t.CredentialsSecretName != "" {
		access.SecretName = taskjobs.TemporalSecretName(task.Name)
	}
	return access
}

// temporalCredentials returns the recognized keys of source
// (taskruntime.CredentialFiles()) and their values, and nothing else.
func temporalCredentials(source *corev1.Secret) map[string][]byte {
	data := map[string][]byte{}
	for _, k := range taskruntime.CredentialFiles() {
		if v, ok := source.Data[k]; ok {
			data[k] = v
		}
	}
	return data
}

// finished reports whether phase is final: the task's last report was
// acknowledged, or the control plane ended it.
func finished(phase string) bool {
	switch phase {
	case v1alpha1.TaskPhaseSucceeded, v1alpha1.TaskPhaseFailed, v1alpha1.TaskPhaseCancelled,
		v1alpha1.TaskPhaseEnded:
		return true
	}
	return false
}

// jobFinished reports whether job has finished, whether it failed, and the
// failure's message.
func jobFinished(job *batchv1.Job) (done, failed bool, msg string) {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return true, false, ""
		case batchv1.JobFailed:
			return true, true, c.Message
		}
	}
	return false, false, ""
}

// setReported sets task's Reported condition.
func setReported(task *v1alpha1.Task, s metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&task.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionReported,
		Status:             s,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: task.Generation,
	})
}
