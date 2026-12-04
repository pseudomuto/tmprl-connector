// Package tasks turns the tasks a site receives from the data plane into
// the Kubernetes objects that run them.
//
// A task's Job manifest comes from the control plane, which the cluster
// doesn't fully trust, so BuildJob is the cluster's last check before the
// manifest reaches the API server. It decodes the manifest strictly as a
// batch/v1 Job, rejects anything that could run an image outside the site's
// allowlist or reach past the pod's own namespaces (host namespaces and
// ports, host and other node-level volumes, privileged or escalating
// containers, unconfined seccomp, AppArmor, or SELinux, and the like), and
// then overrides where the Job runs and as whom: its namespace, name,
// ServiceAccount, labels, and owner come from the operator, never the
// manifest. Pod Security admission on the task namespace is the second layer,
// not a substitute.
//
// A task finds its result Secret through the environment variables BuildJob
// sets on every container and init container: TMPRL_TASK_ID and
// TMPRL_RESULT_SECRET.
package tasks
