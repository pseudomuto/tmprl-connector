package tasks_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/operator/internal/reconciler/tasks"
	taskjobs "github.com/pseudomuto/tmprl-connector/operator/internal/tasks"
)

const (
	// image is the one image the tests' Sites allow.
	image = "busybox@sha256:" + zeros

	// temporalImage is the image the Temporal tests' Sites gate: the one
	// image that gets their Temporal access.
	temporalImage = "tmprl-task@sha256:" + zeros

	// serviceAccount is the tests' Sites' task ServiceAccount.
	serviceAccount = "runner"
)

func TestReconcilerRunsATask(t *testing.T) {
	t.Parallel()

	createSite(t, "happy")
	perm := v1alpha1.TaskPermission{Verb: "get", Resource: "configmaps", Name: uuid.NewString()}
	task := createTask(t, taskNamespace, uuid.NewString(), "happy", manifest(image), perm)

	got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)
	require.Equal(t, []string{"ACCEPTED", "RUNNING"}, fakeDP.acked(task.Name))
	require.Equal(t, taskjobs.JobName(task.Name), got.Status.JobName)
	require.Equal(t, v1alpha1.TaskPhaseRunning, got.Status.ReportedPhase)
	require.NotNil(t, got.Status.LastReportedAt)
	require.Nil(t, got.Status.FinishedAt)
	require.True(t, access.checked(taskNamespace, serviceAccount, perm))
	requireReported(t, got)

	job := getJob(t, taskNamespace, task.Name)
	require.Equal(t, serviceAccount, job.Spec.Template.Spec.ServiceAccountName)
	require.True(t, metav1.IsControlledBy(job, got), "the Task owns its Job")

	secret := getResultSecret(t, taskNamespace, task.Name)
	require.Empty(t, secret.Data, "the operator creates the result Secret empty")
	require.True(t, metav1.IsControlledBy(secret, got), "the Task owns its result Secret")

	writeResult(t, taskNamespace, task.Name, []byte(`{"ok":true}`))
	finishJob(t, taskNamespace, task.Name, batchv1.JobComplete, "")

	got = waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseSucceeded)
	require.Equal(t, []string{"ACCEPTED", "RUNNING", "SUCCEEDED"}, fakeDP.acked(task.Name))
	require.Equal(t, v1alpha1.TaskPhaseSucceeded, got.Status.ReportedPhase)
	require.NotNil(t, got.Status.FinishedAt)

	last, _ := fakeDP.last(task.Name)
	require.JSONEq(t, `{"ok":true}`, string(last.report.Result))
	require.Empty(t, last.report.Reason)
}

func TestReconcilerRefusesTasks(t *testing.T) {
	t.Parallel()

	createSite(t, "refuser")

	denied := v1alpha1.TaskPermission{Verb: "delete", Group: "apps", Resource: "deployments", Name: uuid.NewString()}
	access.deny(denied)

	tests := []struct {
		name       string
		manifest   string
		perms      []v1alpha1.TaskPermission
		wantReason string
	}{
		{
			name:       "a manifest with an image the site doesn't allow",
			manifest:   manifest("evil@sha256:" + strings.Repeat("1", 64)),
			wantReason: `container "main" uses an image that isn't allowed`,
		},
		{
			name:       "a manifest that isn't a Job",
			manifest:   `{"apiVersion":"v1","kind":"Pod"}`,
			wantReason: "manifest is not a batch/v1 Job",
		},
		{
			name:     "a permission the ServiceAccount doesn't hold",
			manifest: manifest(image),
			perms: []v1alpha1.TaskPermission{
				{Verb: "get", Resource: "configmaps"},
				denied,
			},
			wantReason: "permission denied: delete apps/deployments/" + denied.Name,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			task := createTask(t, taskNamespace, uuid.NewString(), "refuser", tt.manifest, tt.perms...)
			got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
			require.Equal(t, []string{"ACCEPTED", "FAILED"}, fakeDP.acked(task.Name))
			require.Equal(t, tt.wantReason, got.Status.Reason)
			require.NotNil(t, got.Status.FinishedAt)

			last, _ := fakeDP.last(task.Name)
			require.Equal(t, tt.wantReason, last.report.Reason)
			require.Nil(t, last.report.Result)

			requireNoJob(t, taskNamespace, task.Name)
			err := k8sClient.Get(t.Context(), resultSecretKey(taskNamespace, task.Name), &corev1.Secret{})
			require.True(t, apierrors.IsNotFound(err), "no result Secret, got: %v", err)
		})
	}
}

func TestReconcilerReportsFailedJobs(t *testing.T) {
	t.Parallel()

	createSite(t, "failer")
	task := createTask(t, taskNamespace, uuid.NewString(), "failer", manifest(image))
	waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)

	writeResult(t, taskNamespace, task.Name, []byte(`{"error":"boom"}`))
	finishJob(t, taskNamespace, task.Name, batchv1.JobFailed, strings.Repeat("é", 2000))

	got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
	require.Equal(t, []string{"ACCEPTED", "RUNNING", "FAILED"}, fakeDP.acked(task.Name))

	last, _ := fakeDP.last(task.Name)
	require.Equal(t, strings.Repeat("é", 1024), last.report.Reason, "the reason is capped at 1024 characters")
	require.Equal(t, last.report.Reason, got.Status.Reason)
	require.JSONEq(t, `{"error":"boom"}`, string(last.report.Result), "a failed task's result is reported")
}

func TestReconcilerRefusesInvalidResults(t *testing.T) {
	t.Parallel()

	createSite(t, "bad-results")

	tests := []struct {
		name   string
		result []byte
	}{
		{name: "an array", result: []byte(`[1,2]`)},
		{name: "not JSON", result: []byte(`not json`)},
		{name: "a NUL in a string", result: []byte(`{"a":"x\u0000y"}`)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			task := createTask(t, taskNamespace, uuid.NewString(), "bad-results", manifest(image))
			waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)

			writeResult(t, taskNamespace, task.Name, tt.result)
			finishJob(t, taskNamespace, task.Name, batchv1.JobComplete, "")

			got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
			require.Equal(t, "invalid result", got.Status.Reason)

			last, _ := fakeDP.last(task.Name)
			require.Equal(t, taskstate.Failed, last.report.State)
			require.Equal(t, "invalid result", last.report.Reason)
			require.Nil(t, last.report.Result)
		})
	}
}

func TestReconcilerKeepsTheJobFailureWhenTheResultIsInvalid(t *testing.T) {
	t.Parallel()

	createSite(t, "failed-bad-result")

	task := createTask(t, taskNamespace, uuid.NewString(), "failed-bad-result", manifest(image))
	waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)

	writeResult(t, taskNamespace, task.Name, []byte(`not json`))
	finishJob(t, taskNamespace, task.Name, batchv1.JobFailed, "pod crashed")

	got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
	require.Equal(t, "pod crashed; invalid result", got.Status.Reason)

	last, _ := fakeDP.last(task.Name)
	require.Equal(t, taskstate.Failed, last.report.State)
	require.Equal(t, "pod crashed; invalid result", last.report.Reason)
	require.Nil(t, last.report.Result)
}

func TestReconcilerAcceptsResultsAtTheLimits(t *testing.T) {
	t.Parallel()

	createSite(t, "limit-results")

	// exactly is an object of exactly 256 KiB.
	exactly := []byte(`{"a":"` + strings.Repeat("x", 256*1024-8) + `"}`)
	require.Len(t, exactly, 256*1024)

	tests := []struct {
		name   string
		result []byte
	}{
		{name: "an object of exactly 256 KiB", result: exactly},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			task := createTask(t, taskNamespace, uuid.NewString(), "limit-results", manifest(image))
			waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)

			writeResult(t, taskNamespace, task.Name, tt.result)
			finishJob(t, taskNamespace, task.Name, batchv1.JobComplete, "")

			waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseSucceeded)
			last, _ := fakeDP.last(task.Name)
			require.Equal(t, taskstate.Succeeded, last.report.State)
			require.Equal(t, tt.result, last.report.Result)
		})
	}
}

func TestReconcilerReportsNoResult(t *testing.T) {
	t.Parallel()

	createSite(t, "no-result")
	task := createTask(t, taskNamespace, uuid.NewString(), "no-result", manifest(image))
	waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)

	finishJob(t, taskNamespace, task.Name, batchv1.JobComplete, "")

	waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseSucceeded)
	last, _ := fakeDP.last(task.Name)
	require.Equal(t, taskstate.Succeeded, last.report.State)
	require.Nil(t, last.report.Result, "an empty result Secret is no result")
}

func TestReconcilerCancelsTasks(t *testing.T) {
	t.Parallel()

	createSite(t, "canceller")
	task := createTask(t, taskNamespace, uuid.NewString(), "canceller", manifest(image))
	waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)
	getJob(t, taskNamespace, task.Name)

	patch := client.MergeFrom(task.DeepCopy())
	task.Spec.Cancel = true
	require.NoError(t, k8sClient.Patch(t.Context(), task, patch))

	got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseCancelled)
	require.Equal(t, []string{"ACCEPTED", "RUNNING", "CANCELLED"}, fakeDP.acked(task.Name))
	require.NotNil(t, got.Status.FinishedAt)
	requireNoJob(t, taskNamespace, task.Name)
}

func TestReconcilerRetriesCancellation(t *testing.T) {
	t.Parallel()

	createSite(t, "cancel-retry")
	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)
	task := createTask(t, directNamespace, uuid.NewString(), "cancel-retry", manifest(image))
	reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)

	var down atomic.Bool
	down.Store(true)
	fakeDP.answer(task.Name, func(dataplane.Report) error {
		if down.Load() {
			return status.Error(codes.Unavailable, "try again later")
		}
		return nil
	})

	patch := client.MergeFrom(task.DeepCopy())
	task.Spec.Cancel = true
	require.NoError(t, k8sClient.Patch(t.Context(), task, patch))

	_, err := reconcileErr(t, r, task)
	require.Error(t, err, "the CANCELLED report failed")
	requireNoJob(t, directNamespace, task.Name)

	down.Store(false)
	reconcile(t, r, task)
	require.Equal(t, v1alpha1.TaskPhaseCancelled, getTask(t, directNamespace, task.Name).Status.Phase,
		"a cancelled task whose Job is already gone is still reported CANCELLED")
	require.Equal(t, []string{"ACCEPTED", "RUNNING", "CANCELLED"}, fakeDP.acked(task.Name))
}

func TestReconcilerEndsTasksTheControlPlaneFinished(t *testing.T) {
	t.Parallel()

	createSite(t, "gone")
	id := uuid.NewString()
	fakeDP.answer(id, func(dataplane.Report) error {
		return fmt.Errorf("reporting: %w", dataplane.ErrTaskGone)
	})
	createTask(t, taskNamespace, id, "gone", manifest(image))

	got := waitForPhase(t, taskNamespace, id, v1alpha1.TaskPhaseEnded)
	require.NotNil(t, got.Status.FinishedAt)
	require.Empty(t, got.Status.ReportedPhase, "nothing was acknowledged")
	require.Empty(t, fakeDP.acked(id))
	require.Len(t, fakeDP.calls(id), 1, "a task that's gone isn't reported again")
	requireNoJob(t, taskNamespace, id)
}

func TestReconcilerRetriesUnavailableReports(t *testing.T) {
	t.Parallel()

	createSite(t, "flaky")
	id := uuid.NewString()

	var down atomic.Bool
	down.Store(true)
	fakeDP.answer(id, func(dataplane.Report) error {
		if down.Load() {
			return status.Error(codes.Unavailable, "try again later")
		}
		return nil
	})
	createTask(t, taskNamespace, id, "flaky", manifest(image))

	require.Eventually(t, func() bool { return len(fakeDP.calls(id)) >= 3 }, 10*time.Second, 20*time.Millisecond,
		"the report is retried")

	got := getTask(t, taskNamespace, id)
	require.Empty(t, got.Status.Phase, "the phase doesn't change until a report is acknowledged")
	require.Empty(t, got.Status.ReportedPhase)
	require.Eventually(t, func() bool {
		c := meta.FindStatusCondition(getTask(t, taskNamespace, id).Status.Conditions, v1alpha1.ConditionReported)
		return c != nil && c.Status == metav1.ConditionFalse && c.Reason == v1alpha1.ReasonReportFailed
	}, 10*time.Second, 20*time.Millisecond)

	down.Store(false)
	waitForPhase(t, taskNamespace, id, v1alpha1.TaskPhaseRunning)
	require.Equal(t, []string{"ACCEPTED", "RUNNING"}, fakeDP.acked(id))
}

func TestReconcilerReportsAsTheTasksSite(t *testing.T) {
	t.Parallel()

	createSite(t, "site-a")
	createSite(t, "site-b")
	a := createTask(t, taskNamespace, uuid.NewString(), "site-a", manifest(image))
	b := createTask(t, taskNamespace, uuid.NewString(), "site-b", manifest(image))

	for task, site := range map[string]string{a.Name: "site-a", b.Name: "site-b"} {
		waitForPhase(t, taskNamespace, task, v1alpha1.TaskPhaseRunning)
		calls := fakeDP.calls(task)
		require.NotEmpty(t, calls)
		for _, c := range calls {
			require.Equal(t, site, c.site)
			require.Equal(t, site, c.credSite, "the report presents its own Site's credentials")
		}
	}
}

func TestReconcilerWaitsForUsableCredentials(t *testing.T) {
	t.Parallel()

	issuing := newIssuing(t)

	tests := []struct {
		name       string
		site       string
		setup      func(t *testing.T)
		wantReason string
	}{
		{
			name: "a missing credentials Secret",
			site: "no-secret",
			setup: func(t *testing.T) {
				createSiteObject(t, "no-secret")
			},
			wantReason: v1alpha1.ReasonCredentialsInvalid,
		},
		{
			name: "credentials for another site",
			site: "mismatch",
			setup: func(t *testing.T) {
				createSecret(t, "mismatch-tls", issuing.IssueSite(t, "acmeco", "someone-else"))
				createSiteObject(t, "mismatch")
			},
			wantReason: v1alpha1.ReasonSiteMismatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.setup(t)
			task := createTask(t, taskNamespace, uuid.NewString(), tt.site, manifest(image))

			require.Eventually(t, func() bool {
				c := meta.FindStatusCondition(getTask(t, taskNamespace, task.Name).Status.Conditions,
					v1alpha1.ConditionReported)
				return c != nil && c.Status == metav1.ConditionFalse && c.Reason == tt.wantReason
			}, 10*time.Second, 20*time.Millisecond)

			require.Empty(t, fakeDP.calls(task.Name), "nothing is reported without the Site's credentials")
			require.Empty(t, getTask(t, taskNamespace, task.Name).Status.Phase)
		})
	}
}

func TestReconcilerEndsTasksWhoseSiteIsGone(t *testing.T) {
	t.Parallel()

	t.Run("a new task", func(t *testing.T) {
		t.Parallel()

		task := createTask(t, taskNamespace, uuid.NewString(), "no-such-site", manifest(image))
		got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseEnded)
		require.Equal(t, "site no longer exists", got.Status.Reason)
		require.NotNil(t, got.Status.FinishedAt)
		require.Empty(t, fakeDP.calls(task.Name), "there are no credentials to report with")
		requireNoJob(t, taskNamespace, task.Name)
	})

	t.Run("a running task", func(t *testing.T) {
		t.Parallel()

		site := createSite(t, "vanishing")
		clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
		r := directReconciler(clock)
		task := createTask(t, directNamespace, uuid.NewString(), "vanishing", manifest(image))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)
		sent := len(fakeDP.calls(task.Name))

		require.NoError(t, k8sClient.Delete(t.Context(), site))
		res := reconcile(t, r, task)

		got := getTask(t, directNamespace, task.Name)
		require.Equal(t, v1alpha1.TaskPhaseEnded, got.Status.Phase)
		require.Equal(t, "site no longer exists", got.Status.Reason)
		require.True(t, clock.Now().Equal(got.Status.FinishedAt.Time))
		require.Len(t, fakeDP.calls(task.Name), sent, "nothing more is reported")
		requireNoJob(t, directNamespace, task.Name)
		require.Equal(t, v1alpha1.DefaultTaskRetention, res.RequeueAfter,
			"without a Site, the default retention applies")

		clock.advance(v1alpha1.DefaultTaskRetention)
		reconcile(t, r, task)
		err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(task), &v1alpha1.Task{})
		require.True(t, apierrors.IsNotFound(err), "the Task is deleted after retention, got: %v", err)
	})
}

func TestReconcilerCancelsWithoutCredentials(t *testing.T) {
	t.Parallel()

	createSite(t, "cancel-nocreds")
	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)
	task := createTask(t, directNamespace, uuid.NewString(), "cancel-nocreds", manifest(image))
	reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)

	require.NoError(t, k8sClient.Delete(t.Context(),
		&corev1.Secret{Namespace: namespace, Name: "cancel-nocreds-tls"}))
	patch := client.MergeFrom(task.DeepCopy())
	task.Spec.Cancel = true
	require.NoError(t, k8sClient.Patch(t.Context(), task, patch))

	reconcile(t, r, task)
	requireNoJob(t, directNamespace, task.Name)
	got := getTask(t, directNamespace, task.Name)
	require.Equal(t, v1alpha1.TaskPhaseRunning, got.Status.Phase, "CANCELLED waits for usable credentials")
	c := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReported)
	require.NotNil(t, c)
	require.Equal(t, v1alpha1.ReasonCredentialsInvalid, c.Reason)
	require.Equal(t, []string{"ACCEPTED", "RUNNING"}, fakeDP.acked(task.Name))

	createSecret(t, "cancel-nocreds-tls", newIssuing(t).IssueSite(t, "acmeco", "cancel-nocreds"))
	reconcile(t, r, task)
	require.Equal(t, v1alpha1.TaskPhaseCancelled, getTask(t, directNamespace, task.Name).Status.Phase)
	require.Equal(t, []string{"ACCEPTED", "RUNNING", "CANCELLED"}, fakeDP.acked(task.Name))
}

func TestReconcilerEndsRunningTasksTheControlPlaneFinished(t *testing.T) {
	t.Parallel()

	gone := func(state string) func(dataplane.Report) error {
		return func(r dataplane.Report) error {
			if string(r.State) == state {
				return fmt.Errorf("reporting: %w", dataplane.ErrTaskGone)
			}
			return nil
		}
	}

	t.Run("gone when RUNNING is first reported", func(t *testing.T) {
		t.Parallel()

		createSite(t, "gone-running")
		clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
		r := directReconciler(clock)
		id := uuid.NewString()
		fakeDP.answer(id, gone("RUNNING"))
		task := createTask(t, directNamespace, id, "gone-running", manifest(image))

		reconcileUntil(t, r, task, v1alpha1.TaskPhaseEnded)
		requireNoJob(t, directNamespace, id)
		sent := len(fakeDP.calls(id))

		clock.advance(2 * time.Hour)
		reconcile(t, r, task)
		require.Len(t, fakeDP.calls(id), sent, "an ended task isn't reported again")
	})

	t.Run("gone on an hourly re-report", func(t *testing.T) {
		t.Parallel()

		createSite(t, "gone-hourly")
		clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
		r := directReconciler(clock)
		task := createTask(t, directNamespace, uuid.NewString(), "gone-hourly", manifest(image))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)
		getJob(t, directNamespace, task.Name)

		fakeDP.answer(task.Name, gone("RUNNING"))
		clock.advance(time.Hour)
		reconcile(t, r, task)

		got := getTask(t, directNamespace, task.Name)
		require.Equal(t, v1alpha1.TaskPhaseEnded, got.Status.Phase)
		require.True(t, clock.Now().Equal(got.Status.FinishedAt.Time))
		requireNoJob(t, directNamespace, task.Name)
		sent := len(fakeDP.calls(task.Name))

		clock.advance(2 * time.Hour)
		reconcile(t, r, task)
		require.Len(t, fakeDP.calls(task.Name), sent, "an ended task isn't reported again")
	})
}

func TestReconcilerRecoversFromACrashAfterCreatingTheJob(t *testing.T) {
	t.Parallel()

	createSite(t, "crasher")
	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)
	task := createTask(t, directNamespace, uuid.NewString(), "crasher", manifest(image))
	reconcileUntil(t, r, task, v1alpha1.TaskPhaseAccepted)

	// The RUNNING report fails after the Secret and Job exist: the same
	// state a crash before recording Running leaves.
	var down atomic.Bool
	down.Store(true)
	fakeDP.answer(task.Name, func(rep dataplane.Report) error {
		if down.Load() && rep.State == "RUNNING" {
			return status.Error(codes.Unavailable, "try again later")
		}
		return nil
	})
	_, err := reconcileErr(t, r, task)
	require.Error(t, err)

	got := getTask(t, directNamespace, task.Name)
	require.Equal(t, v1alpha1.TaskPhaseAccepted, got.Status.Phase)
	require.Empty(t, got.Status.JobName, "jobName is only set once RUNNING is acknowledged")
	job := getJob(t, directNamespace, task.Name)
	getResultSecret(t, directNamespace, task.Name)

	down.Store(false)
	reconcile(t, r, task)
	got = getTask(t, directNamespace, task.Name)
	require.Equal(t, v1alpha1.TaskPhaseRunning, got.Status.Phase)
	require.Equal(t, taskjobs.JobName(task.Name), got.Status.JobName)
	require.Equal(t, []string{"ACCEPTED", "RUNNING"}, fakeDP.acked(task.Name))

	var jobs batchv1.JobList
	require.NoError(t, k8sClient.List(t.Context(), &jobs, client.InNamespace(directNamespace),
		client.MatchingLabels{"tmprl.pseudomuto.com/task": task.Name}))
	require.Len(t, jobs.Items, 1)
	require.Equal(t, job.UID, jobs.Items[0].UID, "the Job from before the crash is kept")
}

func TestReconcilerCancelsAcceptedTasks(t *testing.T) {
	t.Parallel()

	createSite(t, "cancel-accepted")
	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)
	task := createTask(t, directNamespace, uuid.NewString(), "cancel-accepted", manifest(image))
	reconcileUntil(t, r, task, v1alpha1.TaskPhaseAccepted)

	patch := client.MergeFrom(task.DeepCopy())
	task.Spec.Cancel = true
	require.NoError(t, k8sClient.Patch(t.Context(), task, patch))

	reconcile(t, r, task)
	require.Equal(t, v1alpha1.TaskPhaseCancelled, getTask(t, directNamespace, task.Name).Status.Phase)
	require.Equal(t, []string{"ACCEPTED", "CANCELLED"}, fakeDP.acked(task.Name))
	requireNoJob(t, directNamespace, task.Name)
}

func TestReconcilerReportsFinishedJobsDespiteCancel(t *testing.T) {
	t.Parallel()

	createSite(t, "cancel-late")

	tests := []struct {
		name      string
		condType  batchv1.JobConditionType
		wantPhase string
		wantState taskstate.State
	}{
		{name: "a completed Job", condType: batchv1.JobComplete,
			wantPhase: v1alpha1.TaskPhaseSucceeded, wantState: taskstate.Succeeded},
		{name: "a failed Job", condType: batchv1.JobFailed,
			wantPhase: v1alpha1.TaskPhaseFailed, wantState: taskstate.Failed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
			r := directReconciler(clock)
			task := createTask(t, directNamespace, uuid.NewString(), "cancel-late", manifest(image))
			reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)

			finishJob(t, directNamespace, task.Name, tt.condType, "boom")
			patch := client.MergeFrom(task.DeepCopy())
			task.Spec.Cancel = true
			require.NoError(t, k8sClient.Patch(t.Context(), task, patch))

			reconcile(t, r, task)
			require.Equal(t, tt.wantPhase, getTask(t, directNamespace, task.Name).Status.Phase)
			last, _ := fakeDP.last(task.Name)
			require.Equal(t, tt.wantState, last.report.State, "the Job's real outcome wins over cancel")
			getJob(t, directNamespace, task.Name)
		})
	}
}

func TestReconcilerRefusesTakenNames(t *testing.T) {
	t.Parallel()

	createSite(t, "squatted")

	tests := []struct {
		name    string
		foreign func(id string) client.Object
	}{
		{
			name: "a Job the Task doesn't own",
			foreign: func(id string) client.Object {
				return &batchv1.Job{
					Namespace: taskNamespace, Name: taskjobs.JobName(id),
					Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
						RestartPolicy: corev1.RestartPolicyNever,
						Containers:    []corev1.Container{{Name: "main", Image: image}},
					}}},
				}
			},
		},
		{
			name: "a result Secret the Task doesn't own",
			foreign: func(id string) client.Object {
				return &corev1.Secret{
					Namespace: taskNamespace, Name: taskjobs.ResultSecretName(id),
					Data: map[string][]byte{"result.json": []byte(`{"forged":true}`)},
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			id := uuid.NewString()
			foreign := tt.foreign(id)
			require.NoError(t, k8sClient.Create(t.Context(), foreign))
			t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), foreign) })

			createTask(t, taskNamespace, id, "squatted", manifest(image))
			got := waitForPhase(t, taskNamespace, id, v1alpha1.TaskPhaseFailed)
			require.Equal(t, "a Job or Secret not created for the task already has its name", got.Status.Reason)

			require.NoError(t, k8sClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), foreign))
			require.Nil(t, foreign.GetDeletionTimestamp(), "the foreign object is left alone")
			require.Empty(t, foreign.GetOwnerReferences())
		})
	}
}

func TestReconcilerReReportsRunningTasks(t *testing.T) {
	t.Parallel()

	createSite(t, "long-runner")
	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)
	task := createTask(t, directNamespace, uuid.NewString(), "long-runner", manifest(image))

	reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)
	require.Equal(t, []string{"ACCEPTED", "RUNNING"}, fakeDP.acked(task.Name))
	sent := len(fakeDP.calls(task.Name))

	res := reconcile(t, r, task)
	require.Equal(t, time.Hour, res.RequeueAfter, "a running task is re-reported in an hour")
	require.Len(t, fakeDP.calls(task.Name), sent)

	clock.advance(59 * time.Minute)
	res = reconcile(t, r, task)
	require.Equal(t, time.Minute, res.RequeueAfter)
	require.Len(t, fakeDP.calls(task.Name), sent, "not re-reported before the hour is up")

	clock.advance(time.Minute)
	res = reconcile(t, r, task)
	require.Equal(t, time.Hour, res.RequeueAfter)
	calls := fakeDP.calls(task.Name)
	require.Len(t, calls, sent+1)
	require.Equal(t, taskstate.Running, calls[sent].report.State)
	require.True(t, clock.Now().Equal(getTask(t, directNamespace, task.Name).Status.LastReportedAt.Time))
}

func TestReconcilerDeletesFinishedTasksAfterRetention(t *testing.T) {
	t.Parallel()

	createSite(t, "retainer")
	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)

	task := newTaskObject(directNamespace, uuid.NewString(), "retainer", manifest(image))
	task.Spec.Retention = &metav1.Duration{Duration: time.Minute}
	createTaskObject(t, task)

	reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)
	finishJob(t, directNamespace, task.Name, batchv1.JobComplete, "")

	var down atomic.Bool
	down.Store(true)
	fakeDP.answer(task.Name, func(dataplane.Report) error {
		if down.Load() {
			return status.Error(codes.Unavailable, "try again later")
		}
		return nil
	})

	_, err := reconcileErr(t, r, task)
	require.Error(t, err, "an unacknowledged report is retried")
	clock.advance(2 * time.Hour)
	_, err = reconcileErr(t, r, task)
	require.Error(t, err)
	got := getTask(t, directNamespace, task.Name)
	require.Equal(t, v1alpha1.TaskPhaseRunning, got.Status.Phase, "a task isn't finished before its report is acknowledged")
	require.Nil(t, got.Status.FinishedAt)

	down.Store(false)
	res := reconcile(t, r, task)
	got = getTask(t, directNamespace, task.Name)
	require.Equal(t, v1alpha1.TaskPhaseSucceeded, got.Status.Phase)
	require.True(t, clock.Now().Equal(got.Status.FinishedAt.Time))
	require.Equal(t, time.Minute, res.RequeueAfter, "the task is kept for its retention")

	clock.advance(59 * time.Second)
	res = reconcile(t, r, task)
	require.Equal(t, time.Second, res.RequeueAfter)
	getTask(t, directNamespace, task.Name)

	clock.advance(time.Second)
	reconcile(t, r, task)
	err = k8sClient.Get(t.Context(), client.ObjectKeyFromObject(task), &v1alpha1.Task{})
	require.True(t, apierrors.IsNotFound(err), "the Task is deleted once its retention passes, got: %v", err)
}

func TestReconcilerDeletesFinishedTasksWhoseCopyWontDelete(t *testing.T) {
	t.Parallel()

	createSite(t, "stuck-copy")
	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)
	id := uuid.NewString()
	copyName := taskjobs.TemporalSecretName(id)
	r.Client = interceptor.NewClient(k8sClient, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*corev1.Secret); ok && obj.GetName() == copyName {
				return errors.New("the copy's delete keeps failing")
			}
			return c.Delete(ctx, obj, opts...)
		},
	})

	task := newTaskObject(directNamespace, id, "stuck-copy", manifest(image))
	task.Spec.Retention = &metav1.Duration{Duration: time.Minute}
	createTaskObject(t, task)
	reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)
	finishJob(t, directNamespace, id, batchv1.JobComplete, "")
	reconcileUntil(t, r, task, v1alpha1.TaskPhaseSucceeded)

	// A copy the finished Task still owns, whose delete never succeeds.
	stuck := &corev1.Secret{Namespace: directNamespace, Name: copyName}
	require.NoError(t, controllerutil.SetControllerReference(getTask(t, directNamespace, id), stuck,
		k8sClient.Scheme()))
	require.NoError(t, k8sClient.Create(t.Context(), stuck))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), stuck) })

	// These call Reconcile directly, not reconcileErr: the copy's delete
	// is made to fail on purpose, so the copy invariant can't hold here.
	_, err := r.Reconcile(t.Context(), request(task))
	require.ErrorContains(t, err, "the copy's delete keeps failing")
	getTask(t, directNamespace, id)

	clock.advance(time.Minute)
	_, err = r.Reconcile(t.Context(), request(task))
	require.ErrorContains(t, err, "the copy's delete keeps failing", "the failure is still returned")
	err = k8sClient.Get(t.Context(), client.ObjectKeyFromObject(task), &v1alpha1.Task{})
	require.True(t, apierrors.IsNotFound(err),
		"the Task is deleted once its retention passes, so its copy goes with it; got: %v", err)
}

func TestReconcilerUsesTheSitesRetention(t *testing.T) {
	t.Parallel()

	site := createSite(t, "site-retention")
	patch := client.MergeFrom(site.DeepCopy())
	site.Spec.Tasks.Retention = &metav1.Duration{Duration: 5 * time.Minute}
	require.NoError(t, k8sClient.Patch(t.Context(), site, patch))

	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)
	task := createTask(t, directNamespace, uuid.NewString(), "site-retention", manifest(image))

	reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)
	finishJob(t, directNamespace, task.Name, batchv1.JobComplete, "")
	reconcileUntil(t, r, task, v1alpha1.TaskPhaseSucceeded)

	res := reconcile(t, r, task)
	require.Equal(t, 5*time.Minute, res.RequeueAfter)
}

func TestReconcilerReportsJobsThatFinishedWhileStopped(t *testing.T) {
	t.Parallel()

	createSite(t, "restarted")
	clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r := directReconciler(clock)
	task := createTask(t, directNamespace, uuid.NewString(), "restarted", manifest(image))

	reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)

	// Nothing reconciles directNamespace on its own, so this Job finishes
	// with no reconciler watching, as if the operator were down.
	writeResult(t, directNamespace, task.Name, []byte(`{"n":1}`))
	finishJob(t, directNamespace, task.Name, batchv1.JobComplete, "")

	reconcile(t, r, task)
	require.Equal(t, v1alpha1.TaskPhaseSucceeded, getTask(t, directNamespace, task.Name).Status.Phase)
	last, _ := fakeDP.last(task.Name)
	require.Equal(t, taskstate.Succeeded, last.report.State)
	require.JSONEq(t, `{"n":1}`, string(last.report.Result))
}

func TestReconcilerIgnoresTasksOutsideItsNamespace(t *testing.T) {
	t.Parallel()

	createSite(t, "elsewhere")
	clock := &fakeClock{now: time.Now()}
	r := directReconciler(clock)
	r.TaskNamespace = "some-other-namespace"
	task := createTask(t, directNamespace, uuid.NewString(), "elsewhere", manifest(image))

	reconcile(t, r, task)
	require.Empty(t, fakeDP.calls(task.Name))
	require.Empty(t, getTask(t, directNamespace, task.Name).Status.Phase)
}

func TestReconcilerSharesTemporalAccess(t *testing.T) {
	t.Parallel()

	t.Run("a temporal task on a site without spec.temporal is refused", func(t *testing.T) {
		t.Parallel()

		createSite(t, "no-temporal")
		task := createTemporalTask(t, taskNamespace, uuid.NewString(), "no-temporal", manifest(image))

		got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
		require.Equal(t, "the site doesn't share Temporal access", got.Status.Reason)
		last, _ := fakeDP.last(task.Name)
		require.Equal(t, "the site doesn't share Temporal access", last.report.Reason)
		requireNoJob(t, taskNamespace, task.Name)
		requireNoTemporalSecret(t, taskNamespace, task.Name)
	})

	t.Run("a temporal task whose images aren't gated is refused", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "ungated", "ungated-temporal")
		createTemporalCredentials(t, "ungated-temporal", map[string][]byte{"token": []byte("t")})
		task := createTemporalTask(t, taskNamespace, uuid.NewString(), "ungated", manifest(image))

		got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
		require.Equal(t, "no container's image may use the site's Temporal access", got.Status.Reason)
		requireNoJob(t, taskNamespace, task.Name)
		requireNoTemporalSecret(t, taskNamespace, task.Name)
	})

	t.Run("a missing credentials Secret refuses the task", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-nosecret", "temporal-nosecret-creds")
		task := createTemporalTask(t, taskNamespace, uuid.NewString(), "temporal-nosecret", manifest(temporalImage))

		got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
		require.Equal(t, "Temporal credentials Secret tmprl-system/temporal-nosecret-creds doesn't exist",
			got.Status.Reason)
		requireNoJob(t, taskNamespace, task.Name)
		requireNoTemporalSecret(t, taskNamespace, task.Name)
	})

	t.Run("a Secret with no recognized keys refuses the task", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-emptysecret", "temporal-emptysecret-creds")
		createTemporalCredentials(t, "temporal-emptysecret-creds", map[string][]byte{"password": []byte("hunter2")})
		task := createTemporalTask(t, taskNamespace, uuid.NewString(), "temporal-emptysecret",
			manifest(temporalImage))

		got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
		require.Equal(t, "Temporal credentials Secret tmprl-system/temporal-emptysecret-creds holds no recognized keys",
			got.Status.Reason)
		requireNoJob(t, taskNamespace, task.Name)
		requireNoTemporalSecret(t, taskNamespace, task.Name)
	})

	t.Run("another site's identity Secret refuses the task", func(t *testing.T) {
		t.Parallel()

		victim := createTemporalSite(t, "temporal-victim", "temporal-victim-creds")
		createTemporalSite(t, "temporal-thief", victim.Spec.CredentialsSecretName)
		task := createTemporalTask(t, taskNamespace, uuid.NewString(), "temporal-thief", manifest(temporalImage))

		got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseFailed)
		require.Equal(t, "Temporal credentials Secret tmprl-system/temporal-victim-tls is a site's identity Secret",
			got.Status.Reason)
		requireNoJob(t, taskNamespace, task.Name)
		requireNoTemporalSecret(t, taskNamespace, task.Name)
	})

	t.Run("the copy holds only recognized keys and is owned by the Task", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-copy", "temporal-copy-creds")
		source := &corev1.Secret{
			Namespace: namespace, Name: "temporal-copy-creds",
			Labels:      map[string]string{"source": "label"},
			Annotations: map[string]string{"source": "annotation"},
			Type:        corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				"tls.crt": []byte("cert"), "token": []byte("tok"), "password": []byte("hunter2"),
			},
		}
		require.NoError(t, k8sClient.Create(t.Context(), source))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), source) })
		task := createTemporalTask(t, taskNamespace, uuid.NewString(), "temporal-copy", manifest(temporalImage))

		got := waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)
		copied := getTemporalSecret(t, taskNamespace, task.Name)
		require.Equal(t, map[string][]byte{"tls.crt": []byte("cert"), "token": []byte("tok")}, copied.Data)
		require.Equal(t, corev1.SecretTypeOpaque, copied.Type)
		require.True(t, metav1.IsControlledBy(copied, got), "the Task owns its copy")
		require.NotContains(t, copied.Labels, "source")
		require.NotContains(t, copied.Annotations, "source")

		job := getJob(t, taskNamespace, task.Name)
		vol := job.Spec.Template.Spec.Volumes[slices.IndexFunc(job.Spec.Template.Spec.Volumes,
			func(v corev1.Volume) bool { return v.Name == taskjobs.TemporalVolumeName })]
		require.Equal(t, copied.Name, vol.Secret.SecretName, "the Job mounts the copy")
	})

	t.Run("the copy is deleted when the Job finishes, even if the report fails", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-finish", "temporal-finish-creds")
		createTemporalCredentials(t, "temporal-finish-creds", map[string][]byte{"token": []byte("tok")})
		id := uuid.NewString()
		fakeDP.answer(id, func(r dataplane.Report) error {
			if r.State == "SUCCEEDED" {
				return status.Error(codes.Unavailable, "try again later")
			}
			return nil
		})
		createTemporalTask(t, taskNamespace, id, "temporal-finish", manifest(temporalImage))
		waitForPhase(t, taskNamespace, id, v1alpha1.TaskPhaseRunning)
		getTemporalSecret(t, taskNamespace, id)

		finishJob(t, taskNamespace, id, batchv1.JobComplete, "")

		require.Eventually(t, func() bool {
			err := k8sClient.Get(t.Context(), temporalSecretKey(taskNamespace, id), &corev1.Secret{})
			return apierrors.IsNotFound(err)
		}, 10*time.Second, 20*time.Millisecond, "the copy goes as soon as the Job finishes")
		require.Equal(t, v1alpha1.TaskPhaseRunning, getTask(t, taskNamespace, id).Status.Phase,
			"the SUCCEEDED report hasn't been acknowledged")
	})

	t.Run("the copy is deleted when the task is cancelled", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-cancel", "temporal-cancel-creds")
		createTemporalCredentials(t, "temporal-cancel-creds", map[string][]byte{"token": []byte("tok")})
		id := uuid.NewString()
		fakeDP.answer(id, func(r dataplane.Report) error {
			if r.State == "CANCELLED" {
				return status.Error(codes.Unavailable, "try again later")
			}
			return nil
		})
		task := createTemporalTask(t, taskNamespace, id, "temporal-cancel", manifest(temporalImage))
		waitForPhase(t, taskNamespace, id, v1alpha1.TaskPhaseRunning)
		getTemporalSecret(t, taskNamespace, id)

		patch := client.MergeFrom(task.DeepCopy())
		task.Spec.Cancel = true
		require.NoError(t, k8sClient.Patch(t.Context(), task, patch))

		require.Eventually(t, func() bool {
			err := k8sClient.Get(t.Context(), temporalSecretKey(taskNamespace, id), &corev1.Secret{})
			return apierrors.IsNotFound(err)
		}, 10*time.Second, 20*time.Millisecond, "the copy goes with the cancelled Job")
		requireNoJob(t, taskNamespace, id)
		require.Equal(t, v1alpha1.TaskPhaseRunning, getTask(t, taskNamespace, id).Status.Phase,
			"the CANCELLED report hasn't been acknowledged")
	})

	t.Run("a copy owned by something else refuses the task", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-squatted", "temporal-squatted-creds")
		createTemporalCredentials(t, "temporal-squatted-creds", map[string][]byte{"token": []byte("tok")})
		id := uuid.NewString()
		foreign := &corev1.Secret{
			Namespace: taskNamespace, Name: taskjobs.TemporalSecretName(id),
			Data: map[string][]byte{"token": []byte("forged")},
		}
		require.NoError(t, k8sClient.Create(t.Context(), foreign))
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), foreign) })

		createTemporalTask(t, taskNamespace, id, "temporal-squatted", manifest(temporalImage))
		got := waitForPhase(t, taskNamespace, id, v1alpha1.TaskPhaseFailed)
		require.Equal(t, "a Job or Secret not created for the task already has its name", got.Status.Reason)
		requireNoJob(t, taskNamespace, id)

		require.NoError(t, k8sClient.Get(t.Context(), client.ObjectKeyFromObject(foreign), foreign))
		require.Nil(t, foreign.GetDeletionTimestamp(), "the foreign Secret is left alone")
		require.Empty(t, foreign.GetOwnerReferences())
		require.Equal(t, []byte("forged"), foreign.Data["token"])
	})

	t.Run("a retry reuses the Task's own copy", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-retry", "temporal-retry-creds")
		createTemporalCredentials(t, "temporal-retry-creds", map[string][]byte{"token": []byte("first")})
		clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
		r := directReconciler(clock)
		task := createTemporalTask(t, directNamespace, uuid.NewString(), "temporal-retry", manifest(temporalImage))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseAccepted)

		// The RUNNING report fails after the copy and Job exist: the same
		// state a crash before recording Running leaves.
		var down atomic.Bool
		down.Store(true)
		fakeDP.answer(task.Name, func(rep dataplane.Report) error {
			if down.Load() && rep.State == "RUNNING" {
				return status.Error(codes.Unavailable, "try again later")
			}
			return nil
		})
		_, err := reconcileErr(t, r, task)
		require.Error(t, err)
		before := getTemporalSecret(t, directNamespace, task.Name)

		source := &corev1.Secret{}
		require.NoError(t, k8sClient.Get(t.Context(),
			types.NamespacedName{Namespace: namespace, Name: "temporal-retry-creds"}, source))
		source.Data = map[string][]byte{"token": []byte("second")}
		require.NoError(t, k8sClient.Update(t.Context(), source))

		down.Store(false)
		reconcile(t, r, task)
		require.Equal(t, v1alpha1.TaskPhaseRunning, getTask(t, directNamespace, task.Name).Status.Phase)
		after := getTemporalSecret(t, directNamespace, task.Name)
		require.Equal(t, before.UID, after.UID, "the copy from before the crash is kept")
		require.Equal(t, []byte("first"), after.Data["token"], "an edited source isn't copied again")
	})

	t.Run("a name-taken refusal leaves no copy", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-refused", "temporal-refused-creds")
		createTemporalCredentials(t, "temporal-refused-creds", map[string][]byte{"token": []byte("tok")})
		clock := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
		r := directReconciler(clock)
		id := uuid.NewString()

		// A Job the Task doesn't own holds the task's Job name.
		createForeignJob(t, directNamespace, id)

		task := createTemporalTask(t, directNamespace, id, "temporal-refused", manifest(temporalImage))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseAccepted)
		reconcile(t, r, task)

		got := getTask(t, directNamespace, id)
		require.Equal(t, v1alpha1.TaskPhaseFailed, got.Status.Phase)
		require.Equal(t, "a Job or Secret not created for the task already has its name", got.Status.Reason)
		requireNoTemporalSecret(t, directNamespace, id)
	})

	t.Run("a name-taken refusal whose report fails leaves no copy", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-taken-down", "temporal-taken-down-creds")
		createTemporalCredentials(t, "temporal-taken-down-creds", map[string][]byte{"token": []byte("tok")})
		r := directReconciler(&fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)})
		id := uuid.NewString()
		createForeignJob(t, directNamespace, id)
		failReports(id, "FAILED")

		task := createTemporalTask(t, directNamespace, id, "temporal-taken-down", manifest(temporalImage))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseAccepted)
		_, err := reconcileErr(t, r, task)
		require.Error(t, err, "the FAILED report failed")

		require.Equal(t, v1alpha1.TaskPhaseAccepted, getTask(t, directNamespace, id).Status.Phase)
		requireNoTemporalSecret(t, directNamespace, id)
	})

	t.Run("a Job deleted out of band whose report fails leaves no copy", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-jobgone", "temporal-jobgone-creds")
		createTemporalCredentials(t, "temporal-jobgone-creds", map[string][]byte{"token": []byte("tok")})
		r := directReconciler(&fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)})
		id := uuid.NewString()
		task := createTemporalTask(t, directNamespace, id, "temporal-jobgone", manifest(temporalImage))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)
		getTemporalSecret(t, directNamespace, id)

		failReports(id, "FAILED")
		require.NoError(t, k8sClient.Delete(t.Context(), getJob(t, directNamespace, id),
			client.PropagationPolicy(metav1.DeletePropagationBackground)))
		_, err := reconcileErr(t, r, task)
		require.Error(t, err, "the FAILED report failed")

		require.Equal(t, v1alpha1.TaskPhaseRunning, getTask(t, directNamespace, id).Status.Phase)
		requireNoTemporalSecret(t, directNamespace, id)
	})

	t.Run("a cancel whose report fails leaves no copy", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-cancel-down", "temporal-cancel-down-creds")
		createTemporalCredentials(t, "temporal-cancel-down-creds", map[string][]byte{"token": []byte("tok")})
		r := directReconciler(&fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)})
		id := uuid.NewString()
		task := createTemporalTask(t, directNamespace, id, "temporal-cancel-down", manifest(temporalImage))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)

		failReports(id, "CANCELLED")
		patch := client.MergeFrom(task.DeepCopy())
		task.Spec.Cancel = true
		require.NoError(t, k8sClient.Patch(t.Context(), task, patch))
		_, err := reconcileErr(t, r, task)
		require.Error(t, err, "the CANCELLED report failed")
		requireNoJob(t, directNamespace, id)
		requireNoTemporalSecret(t, directNamespace, id)

		// A copy whose delete failed is retried with the Job already gone,
		// even while the Site's credentials can't be used to report.
		owned := &corev1.Secret{Namespace: directNamespace, Name: taskjobs.TemporalSecretName(id)}
		require.NoError(t, controllerutil.SetControllerReference(getTask(t, directNamespace, id), owned,
			k8sClient.Scheme()))
		require.NoError(t, k8sClient.Create(t.Context(), owned))
		require.NoError(t, k8sClient.Delete(t.Context(),
			&corev1.Secret{Namespace: namespace, Name: "temporal-cancel-down-tls"}))
		reconcile(t, r, task)
		requireNoTemporalSecret(t, directNamespace, id)
	})

	t.Run("a Job that finishes before RUNNING is acknowledged leaves no copy", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-early", "temporal-early-creds")
		createTemporalCredentials(t, "temporal-early-creds", map[string][]byte{"token": []byte("tok")})
		r := directReconciler(&fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)})
		id := uuid.NewString()
		task := createTemporalTask(t, directNamespace, id, "temporal-early", manifest(temporalImage))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseAccepted)

		failReports(id, "RUNNING")
		_, err := reconcileErr(t, r, task)
		require.Error(t, err, "the RUNNING report failed")
		getTemporalSecret(t, directNamespace, id)

		finishJob(t, directNamespace, id, batchv1.JobComplete, "")
		_, err = reconcileErr(t, r, task)
		require.Error(t, err, "the RUNNING report failed again")

		require.Equal(t, v1alpha1.TaskPhaseAccepted, getTask(t, directNamespace, id).Status.Phase)
		getJob(t, directNamespace, id)
		requireNoTemporalSecret(t, directNamespace, id)
	})

	t.Run("a finished Job whose report fails leaves no copy", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-done-down", "temporal-done-down-creds")
		createTemporalCredentials(t, "temporal-done-down-creds", map[string][]byte{"token": []byte("tok")})
		r := directReconciler(&fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)})
		id := uuid.NewString()
		task := createTemporalTask(t, directNamespace, id, "temporal-done-down", manifest(temporalImage))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseRunning)
		getTemporalSecret(t, directNamespace, id)

		failReports(id, "SUCCEEDED")
		finishJob(t, directNamespace, id, batchv1.JobComplete, "")
		_, err := reconcileErr(t, r, task)
		require.ErrorContains(t, err, "reporting Task "+id+" as SUCCEEDED", "the SUCCEEDED report failed")

		require.Equal(t, v1alpha1.TaskPhaseRunning, getTask(t, directNamespace, id).Status.Phase)
		requireNoTemporalSecret(t, directNamespace, id)
	})

	t.Run("a refusal whose report fails leaves no copy from a crashed attempt", func(t *testing.T) {
		t.Parallel()

		site := createTemporalSite(t, "temporal-crash-refused", "temporal-crash-refused-creds")
		createTemporalCredentials(t, "temporal-crash-refused-creds", map[string][]byte{"token": []byte("tok")})
		r := directReconciler(&fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)})
		id := uuid.NewString()
		task := createTemporalTask(t, directNamespace, id, "temporal-crash-refused", manifest(temporalImage))
		reconcileUntil(t, r, task, v1alpha1.TaskPhaseAccepted)

		// The RUNNING report fails after the copy and Job exist: the state
		// a crash before recording Running leaves.
		failReports(id, "RUNNING")
		_, err := reconcileErr(t, r, task)
		require.Error(t, err, "the RUNNING report failed")
		getTemporalSecret(t, directNamespace, id)
		getJob(t, directNamespace, id)

		// The Site stops allowing the image, so the retry refuses the task,
		// and the FAILED report fails too.
		patch := client.MergeFrom(site.DeepCopy())
		site.Spec.Tasks.AllowedImages = []string{image}
		site.Spec.Temporal.AllowedImages = []string{image}
		require.NoError(t, k8sClient.Patch(t.Context(), site, patch))
		failReports(id, "FAILED")
		_, err = reconcileErr(t, r, task)
		require.ErrorContains(t, err, "reporting Task "+id+" as FAILED", "the FAILED report failed")

		require.Equal(t, v1alpha1.TaskPhaseAccepted, getTask(t, directNamespace, id).Status.Phase)
		requireNoJob(t, directNamespace, id)
		requireNoTemporalSecret(t, directNamespace, id)
	})

	t.Run("a site with no credentials Secret shares env only", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-noauth", "")
		task := createTemporalTask(t, taskNamespace, uuid.NewString(), "temporal-noauth", manifest(temporalImage))

		waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)
		requireNoTemporalSecret(t, taskNamespace, task.Name)
		spec := getJob(t, taskNamespace, task.Name).Spec.Template.Spec
		require.Empty(t, spec.Volumes)
		require.Empty(t, spec.Containers[0].VolumeMounts)

		env := map[string]string{}
		for _, e := range spec.Containers[0].Env {
			env[e.Name] = e.Value
		}
		require.Equal(t, "temporal-frontend.temporal.svc:7233", env["TMPRL_TEMPORAL_HOST_PORT"])
		require.Equal(t, "true", env["TMPRL_TEMPORAL_TLS"])
		require.NotContains(t, env, "TMPRL_TEMPORAL_CREDENTIALS_DIR")
	})

	t.Run("a task without temporal access gets no copy", func(t *testing.T) {
		t.Parallel()

		createTemporalSite(t, "temporal-unasked", "temporal-unasked-creds")
		createTemporalCredentials(t, "temporal-unasked-creds", map[string][]byte{"token": []byte("tok")})
		task := createTask(t, taskNamespace, uuid.NewString(), "temporal-unasked", manifest(temporalImage))

		waitForPhase(t, taskNamespace, task.Name, v1alpha1.TaskPhaseRunning)
		requireNoTemporalSecret(t, taskNamespace, task.Name)
		spec := getJob(t, taskNamespace, task.Name).Spec.Template.Spec
		for _, v := range spec.Volumes {
			require.NotEqual(t, taskjobs.TemporalVolumeName, v.Name)
		}
		for _, c := range spec.Containers {
			for _, e := range c.Env {
				require.False(t, strings.HasPrefix(e.Name, "TMPRL_TEMPORAL_") ||
					strings.HasPrefix(e.Name, "TMPRL_PROMETHEUS_"), "unexpected env %s", e.Name)
			}
		}
	})
}

func TestSetupWithManagerRequiresItsDependencies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*tasks.Reconciler)
	}{
		{name: "no data plane", mutate: func(r *tasks.Reconciler) { r.DataPlane = nil }},
		{name: "no access reviewer", mutate: func(r *tasks.Reconciler) { r.Access = nil }},
		{name: "no namespace", mutate: func(r *tasks.Reconciler) { r.Namespace = "" }},
		{name: "no task namespace", mutate: func(r *tasks.Reconciler) { r.TaskNamespace = "" }},
		{
			name:   "the task namespace is the operator's",
			mutate: func(r *tasks.Reconciler) { r.TaskNamespace = r.Namespace },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := directReconciler(&fakeClock{})
			tt.mutate(r)
			require.Error(t, r.SetupWithManager(nil))
		})
	}
}

// createSite creates a Site named name that runs tasks as serviceAccount
// with image allowed, and its credentials Secret, all deleted when the test
// ends.
func createSite(t *testing.T, name string) *v1alpha1.Site {
	t.Helper()

	createSecret(t, name+"-tls", newIssuing(t).IssueSite(t, "acmeco", name))
	return createSiteObject(t, name)
}

// createSiteObject creates a Site named name using Secret <name>-tls,
// deleted when the test ends.
func createSiteObject(t *testing.T, name string) *v1alpha1.Site {
	t.Helper()

	site := &v1alpha1.Site{
		Name: name,
		Spec: v1alpha1.SiteSpec{
			CredentialsSecretName: name + "-tls",
			Tasks: &v1alpha1.SiteTasks{
				ServiceAccountName: serviceAccount,
				AllowedImages:      []string{image},
			},
		},
	}
	require.NoError(t, k8sClient.Create(t.Context(), site))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })
	return site
}

// createTemporalSite creates a Site named name, like createSite, that
// shares its Temporal with tasks running temporalImage, using the
// credentials Secret secretName ("" for none).
func createTemporalSite(t *testing.T, name, secretName string) *v1alpha1.Site {
	t.Helper()

	createSecret(t, name+"-tls", newIssuing(t).IssueSite(t, "acmeco", name))
	site := &v1alpha1.Site{
		Name: name,
		Spec: v1alpha1.SiteSpec{
			CredentialsSecretName: name + "-tls",
			Tasks: &v1alpha1.SiteTasks{
				ServiceAccountName: serviceAccount,
				AllowedImages:      []string{image, temporalImage},
			},
			Temporal: &v1alpha1.SiteTemporal{
				HostPort:              "temporal-frontend.temporal.svc:7233",
				TLS:                   true,
				CredentialsSecretName: secretName,
				AllowedImages:         []string{temporalImage},
			},
		},
	}
	require.NoError(t, k8sClient.Create(t.Context(), site))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), site) })
	return site
}

// createTemporalCredentials creates a Temporal credentials Secret named
// name holding data in the operator's namespace, deleted when the test
// ends.
func createTemporalCredentials(t *testing.T, name string, data map[string][]byte) {
	t.Helper()

	secret := &corev1.Secret{Namespace: namespace, Name: name, Type: corev1.SecretTypeOpaque, Data: data}
	require.NoError(t, k8sClient.Create(t.Context(), secret))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), secret) })
}

// createSecret creates a credentials Secret holding cert in the operator's
// namespace, deleted when the test ends.
func createSecret(t *testing.T, name string, cert tls.Certificate) {
	t.Helper()

	certPEM, keyPEM := identitytest.KeyPairPEM(t, cert)
	secret := &corev1.Secret{
		Namespace: namespace, Name: name,
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM},
	}
	require.NoError(t, k8sClient.Create(t.Context(), secret))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), secret) })
}

// newIssuing returns an issuing CA for the test's site certificates. The
// fake data plane never verifies chains, so any CA will do.
func newIssuing(t *testing.T) *identitytest.CA {
	t.Helper()

	return identitytest.NewRoot(t, "root").NewIssuingCA(t, "issuing")
}

// manifest returns a Job manifest running image.
func manifest(image string) string {
	return `{"apiVersion":"batch/v1","kind":"Job","spec":{"template":{"spec":{` +
		`"restartPolicy":"Never","containers":[{"name":"main","image":"` + image + `"}]}}}}`
}

// newTaskObject returns a Task named id in ns for site, running manifest.
func newTaskObject(ns, id, site, manifest string, perms ...v1alpha1.TaskPermission) *v1alpha1.Task {
	return &v1alpha1.Task{
		Namespace: ns, Name: id,
		Spec: v1alpha1.TaskSpec{SiteName: site, Kind: "test", Manifest: manifest, Permissions: perms},
	}
}

// createTaskObject creates task, deleted when the test ends.
func createTaskObject(t *testing.T, task *v1alpha1.Task) {
	t.Helper()

	require.NoError(t, k8sClient.Create(t.Context(), task))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), task) })
}

// createTask creates a Task named id in ns for site, deleted when the test
// ends.
func createTask(t *testing.T, ns, id, site, manifest string, perms ...v1alpha1.TaskPermission) *v1alpha1.Task {
	t.Helper()

	task := newTaskObject(ns, id, site, manifest, perms...)
	createTaskObject(t, task)
	return task
}

// createTemporalTask creates a Task named id in ns for site that asks for
// Temporal access, deleted when the test ends.
func createTemporalTask(t *testing.T, ns, id, site, manifest string) *v1alpha1.Task {
	t.Helper()

	task := newTaskObject(ns, id, site, manifest)
	task.Spec.TemporalAccess = true
	createTaskObject(t, task)
	return task
}

// temporalSecretKey is the key of the Temporal credentials copy of the
// task named id.
func temporalSecretKey(ns, id string) types.NamespacedName {
	return types.NamespacedName{Namespace: ns, Name: taskjobs.TemporalSecretName(id)}
}

// createForeignJob creates a Job no Task owns under the name of the task
// named id in ns, deleted when the test ends.
func createForeignJob(t *testing.T, ns, id string) {
	t.Helper()

	foreign := &batchv1.Job{
		Namespace: ns, Name: taskjobs.JobName(id),
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers:    []corev1.Container{{Name: "main", Image: image}},
		}}},
	}
	require.NoError(t, k8sClient.Create(t.Context(), foreign))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), foreign) })
}

// failReports makes the data plane fail every report of state for the
// task named id, as if it were down.
func failReports(id, state string) {
	fakeDP.answer(id, func(r dataplane.Report) error {
		if string(r.State) == state {
			return status.Error(codes.Unavailable, "try again later")
		}
		return nil
	})
}

// getTemporalSecret returns the Temporal credentials copy of the task
// named id in ns.
func getTemporalSecret(t *testing.T, ns, id string) *corev1.Secret {
	t.Helper()

	var secret corev1.Secret
	require.NoError(t, k8sClient.Get(t.Context(), temporalSecretKey(ns, id), &secret))
	return &secret
}

// requireNoTemporalSecret asserts the task named id in ns has no copy of
// the Site's Temporal credentials.
func requireNoTemporalSecret(t *testing.T, ns, id string) {
	t.Helper()

	err := k8sClient.Get(t.Context(), temporalSecretKey(ns, id), &corev1.Secret{})
	require.True(t, apierrors.IsNotFound(err), "expected no Temporal Secret, got: %v", err)
}

// getTask returns the Task named id in ns.
func getTask(t *testing.T, ns, id string) *v1alpha1.Task {
	t.Helper()

	var task v1alpha1.Task
	require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: id}, &task))
	return &task
}

// waitForPhase waits until the Task named id in ns reaches phase, and
// returns it.
func waitForPhase(t *testing.T, ns, id, phase string) *v1alpha1.Task {
	t.Helper()

	var task v1alpha1.Task
	require.Eventually(t, func() bool {
		err := k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: id}, &task)
		return err == nil && task.Status.Phase == phase
	}, 10*time.Second, 20*time.Millisecond, "task %s never reached %s; status: %+v", id, phase, task.Status)
	return &task
}

// requireReported asserts task's Reported condition is True.
func requireReported(t *testing.T, task *v1alpha1.Task) {
	t.Helper()

	c := meta.FindStatusCondition(task.Status.Conditions, v1alpha1.ConditionReported)
	require.NotNil(t, c, "no Reported condition; conditions: %+v", task.Status.Conditions)
	require.Equal(t, metav1.ConditionTrue, c.Status)
	require.Equal(t, v1alpha1.ReasonReported, c.Reason)
}

// getJob returns the Job of the task named id in ns.
func getJob(t *testing.T, ns, id string) *batchv1.Job {
	t.Helper()

	var job batchv1.Job
	require.NoError(t, k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: taskjobs.JobName(id)}, &job))
	return &job
}

// requireNoJob asserts the task named id in ns has no Job.
func requireNoJob(t *testing.T, ns, id string) {
	t.Helper()

	err := k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: taskjobs.JobName(id)}, &batchv1.Job{})
	require.True(t, apierrors.IsNotFound(err), "expected no Job, got: %v", err)
}

// resultSecretKey is the key of the result Secret of the task named id.
func resultSecretKey(ns, id string) types.NamespacedName {
	return types.NamespacedName{Namespace: ns, Name: taskjobs.ResultSecretName(id)}
}

// getResultSecret returns the result Secret of the task named id in ns.
func getResultSecret(t *testing.T, ns, id string) *corev1.Secret {
	t.Helper()

	var secret corev1.Secret
	require.NoError(t, k8sClient.Get(t.Context(), resultSecretKey(ns, id), &secret))
	return &secret
}

// writeResult writes result into the task's result Secret, as a task would.
func writeResult(t *testing.T, ns, id string, result []byte) {
	t.Helper()

	secret := getResultSecret(t, ns, id)
	secret.Data = map[string][]byte{taskruntime.ResultKey: result}
	require.NoError(t, k8sClient.Update(t.Context(), secret))
}

// finishJob marks the task's Job finished, as the Job controller would:
// condType is batchv1.JobComplete or batchv1.JobFailed.
func finishJob(t *testing.T, ns, id string, condType batchv1.JobConditionType, msg string) {
	t.Helper()

	job := getJob(t, ns, id)
	now := metav1.Now()
	start := metav1.NewTime(now.Add(-time.Minute))
	job.Status.StartTime = &start

	switch condType {
	case batchv1.JobComplete:
		job.Status.CompletionTime = &now
		job.Status.Succeeded = 1
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue, LastTransitionTime: now},
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: now},
		}
	case batchv1.JobFailed:
		job.Status.Failed = 1
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, LastTransitionTime: now,
				Reason: "BackoffLimitExceeded", Message: msg},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: now,
				Reason: "BackoffLimitExceeded", Message: msg},
		}
	}
	require.NoError(t, k8sClient.Status().Update(t.Context(), job))
}

// directReconciler returns a reconciler for directNamespace, using clock,
// that tests drive by calling Reconcile themselves.
func directReconciler(clock *fakeClock) *tasks.Reconciler {
	return &tasks.Reconciler{
		Client:        k8sClient,
		Scheme:        k8sClient.Scheme(),
		DataPlane:     fakeDP,
		Access:        access,
		Namespace:     namespace,
		TaskNamespace: directNamespace,
		Now:           clock.Now,
	}
}

// request is the reconcile request for task.
func request(task *v1alpha1.Task) ctrl.Request {
	return ctrl.Request{NamespacedName: client.ObjectKeyFromObject(task)}
}

// reconcile reconciles task once with r, which must succeed.
func reconcile(t *testing.T, r *tasks.Reconciler, task *v1alpha1.Task) ctrl.Result {
	t.Helper()

	res, err := reconcileErr(t, r, task)
	require.NoError(t, err)
	return res
}

// reconcileErr reconciles task once with r and returns what Reconcile did,
// then checks the copy invariant: a Temporal credentials copy the Task
// controls never outlives the work that needs it. It's checked whether or
// not Reconcile failed, since the rule matters most when a report does.
// With such a copy, all of these hold:
//
//   - the Task hasn't finished;
//   - spec.cancel isn't set on a Task that has a phase (a cancel request
//     deletes the copy before anything else);
//   - a Job the Task controls, if any, hasn't finished;
//   - without a Job the Task controls, the Task is Accepted (the copy is
//     made just before the Job, so a crash or a failed Job create leaves
//     exactly that).
//
// A Task that's gone passes, and a Secret the Task doesn't control at the
// copy's name isn't a copy.
//
// Tests that drive Reconcile themselves use this. Tests that rely on the
// manager must not: there, a Job can change between a reconcile returning
// and the check reading it, which would make the check flaky.
func reconcileErr(t *testing.T, r *tasks.Reconciler, task *v1alpha1.Task) (ctrl.Result, error) {
	t.Helper()

	res, err := r.Reconcile(t.Context(), request(task))
	requireCopyInvariant(t, task)
	return res, err
}

// requireCopyInvariant asserts the copy invariant for task, reading
// everything from the API server.
func requireCopyInvariant(t *testing.T, task *v1alpha1.Task) {
	t.Helper()

	var current v1alpha1.Task
	err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(task), &current)
	if apierrors.IsNotFound(err) {
		return
	}
	require.NoError(t, err)

	var secret corev1.Secret
	err = k8sClient.Get(t.Context(), temporalSecretKey(task.Namespace, task.Name), &secret)
	if apierrors.IsNotFound(err) || (err == nil && !metav1.IsControlledBy(&secret, &current)) {
		return
	}
	require.NoError(t, err)

	phase := current.Status.Phase
	require.NotContains(t, []string{
		v1alpha1.TaskPhaseSucceeded, v1alpha1.TaskPhaseFailed, v1alpha1.TaskPhaseCancelled, v1alpha1.TaskPhaseEnded,
	}, phase, "task %s is finished but its Temporal credentials copy remains", task.Name)
	require.False(t, current.Spec.Cancel && phase != "",
		"task %s has a cancel request (phase %q) but its Temporal credentials copy remains", task.Name, phase)

	var job batchv1.Job
	err = k8sClient.Get(t.Context(),
		types.NamespacedName{Namespace: task.Namespace, Name: taskjobs.JobName(task.Name)}, &job)
	switch {
	case err == nil && metav1.IsControlledBy(&job, &current):
		for _, c := range job.Status.Conditions {
			finished := (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) &&
				c.Status == corev1.ConditionTrue
			require.False(t, finished,
				"task %s's Job finished (%s) but its Temporal credentials copy remains", task.Name, c.Type)
		}
	case err == nil || apierrors.IsNotFound(err):
		require.Equal(t, v1alpha1.TaskPhaseAccepted, phase,
			"task %s has a Temporal credentials copy but no Job it controls, and isn't Accepted", task.Name)
	default:
		require.NoError(t, err)
	}
}

// reconcileUntil reconciles task with r until it reaches phase, a step at
// a time.
func reconcileUntil(t *testing.T, r *tasks.Reconciler, task *v1alpha1.Task, phase string) {
	t.Helper()

	for range 5 {
		reconcile(t, r, task)
		if getTask(t, task.Namespace, task.Name).Status.Phase == phase {
			return
		}
	}
	require.Failf(t, "task never reached its phase", "phase %s; status: %+v", phase,
		getTask(t, task.Namespace, task.Name).Status)
}
