// Package tasks turns the tasks a site receives from the data plane into
// the Kubernetes objects that run them.
//
// A task's Job manifest comes from the control plane, which the cluster
// doesn't fully trust, so BuildJob is the cluster's last check before the
// manifest reaches the API server. It decodes the manifest strictly as a
// batch/v1 Job, rejects anything that could run an image outside the site's
// allowlist or reach past the pod's own namespaces (host namespaces and
// ports, node-level volumes, privileged or escalating containers, unconfined
// seccomp, AppArmor, or SELinux, and the like), and rejects references the
// kubelet resolves under the node's authority rather than the task's
// ServiceAccount (Secret, ConfigMap, claim, and CSI volumes, Secret and
// ConfigMap env vars, and image pull Secrets). It then builds the Job's and pod
// template's metadata itself (namespace, name, labels, and owner; nothing
// else survives), sets the ServiceAccount, and turns off privilege
// escalation. Pod Security admission on the task namespace is the second
// layer, not a substitute.
//
// A task finds its result Secret through the environment variables BuildJob
// sets on every container and init container: TMPRL_TASK_ID and
// TMPRL_RESULT_SECRET.
package tasks
