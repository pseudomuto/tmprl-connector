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
// sets on every container and init container: TMPRL_TASK_ID, TMPRL_TASK_UID
// (the Task's UID), and TMPRL_RESULT_SECRET. A task has only update on its
// result Secret, which replaces the object, so it needs the UID to write
// the Task's controller owner reference back; tasks/internal/result does.
//
// Every path under /var/run/tmprl, the volume name tmprl-temporal, and every
// environment variable starting with TMPRL_ are reserved: BuildJob rejects a
// manifest that mounts under that path (or puts a terminationMessagePath
// there, which the kubelet would mount over a credential file), names that
// volume, or sets such a variable in any container, whether or not the task
// has Temporal access.
//
// When JobParams.Temporal is set, the task gets access to the Site's
// Temporal, but only in gated containers: those (containers and init
// containers) whose image is exactly one of Temporal.AllowedImages. BuildJob
// rejects a manifest with no gated container. A gated container gets the
// TMPRL_TEMPORAL_HOST_PORT and TMPRL_TEMPORAL_TLS variables, plus
// TMPRL_TEMPORAL_SERVER_NAME, TMPRL_PROMETHEUS_URL, and
// TMPRL_PROMETHEUS_SELECTOR when set. When the task has a copy of the
// credentials (Temporal.SecretName), it also gets that Secret mounted
// read-only at TemporalMountPath, whose files are taskruntime.CredentialFiles,
// and TMPRL_TEMPORAL_CREDENTIALS_DIR names that path. Other containers get
// neither.
//
// A gated container's environment and files are the operator's alone, so
// the control plane can't redirect or intercept where the credentials go:
// BuildJob rejects a gated container that sets env, envFrom, command,
// volumeMounts, or volumeDevices (kinds pass their parameters as args), and
// a gated container that has an exec probe or lifecycle hook (which would
// run any binary in its image with that environment), and a pod with Temporal
// access that sets hostAliases, dnsConfig, a dnsPolicy other than
// ClusterFirst or Default, hostname, subdomain, or shareProcessNamespace.
package tasks
