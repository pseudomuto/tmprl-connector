// Package tasks contains the reconciler for the Task custom resource: it
// runs each task the Site reconciler delivered as a Job in the operator's
// task namespace and reports its progress to the data plane.
//
// A Task moves one step per reconcile, and its status is written after
// each:
//
//  1. A new Task is reported ACCEPTED.
//  2. An Accepted Task's manifest is checked (tasks.BuildJob, against its
//     Site's allowed images and ServiceAccount), then each permission it
//     asked for is checked against that ServiceAccount with a
//     SubjectAccessReview. A refusal reports FAILED and nothing runs.
//     Otherwise the operator creates the empty result Secret and the Job,
//     both owned by the Task, and reports RUNNING.
//  3. A Running Task's Job is watched. When it finishes, the result the
//     task wrote to its Secret is checked and SUCCEEDED or FAILED is
//     reported. Until then RUNNING is reported again every hour.
//  4. A Task with spec.cancel that hasn't finished has its Job deleted,
//     even while its Site's credentials can't be used, and is reported
//     CANCELLED once they can. A Job that already finished is reported as
//     it ended instead.
//  5. A finished Task is deleted, with its Job and result Secret, once its
//     retention has passed since it finished.
//
// A Task with spec.temporalAccess is refused unless its Site has
// spec.temporal and some container's image is in its allowedImages. When
// the Site names a credentials Secret, it must exist in the operator's
// namespace with at least one recognized key; the operator copies only
// those keys into an Opaque Secret the Task owns (tasks.TemporalSecretName),
// which only the gated containers mount. The copy is made once: a retry
// keeps the Task's own copy, and one the Task doesn't own refuses the task.
// It's deleted wherever the Job is deleted, found missing, or found
// finished, always before the report that follows, so a report that fails
// never keeps it alive; and again on every reconcile of a finished Task.
// A Job the Task doesn't own refuses the task before the copy is made.
//
// A phase changes only when the data plane acknowledges the report, so a
// report that fails is worked out again and retried, and a Task is never
// finished, nor deleted, before its final report is acknowledged. A report
// answered NotFound or FailedPrecondition (dataplane.ErrTaskGone) means the
// control plane already finished the task: the operator deletes its Job,
// stops reporting, and marks the Task Ended.
//
// A Task is always reported with its own Site's credentials. When they're
// unusable or for another site, nothing is reported and the Task waits,
// with a Reported condition saying why. When the Site no longer exists,
// there's nothing to report with: the Job is deleted and the Task Ended,
// then kept for its own retention, else the default.
//
// A result is reported only if the control plane would accept it (a JSON
// object of at most 256 KiB, with no NUL, no number outside float64's
// range, and at most 64 levels of nesting); anything else is reported
// FAILED "invalid result" with no result. When the Job had also failed, the
// reason is its failure message followed by "; invalid result".
//
// Reasons sent to the data plane are fixed, or come from tasks.BuildJob's
// RejectedError, the denied permission, or the Job's failure message, and
// are capped at 1024 characters. Internal errors never reach the data plane.
//
// A Task a user deletes isn't reported: nothing is left to report from, and
// the control plane fails the task after 24 hours of silence.
package tasks
