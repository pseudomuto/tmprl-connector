package tasks

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sigsjson "sigs.k8s.io/json"
)

const (
	envTaskID       = "TMPRL_TASK_ID"
	envResultSecret = "TMPRL_RESULT_SECRET"

	labelManagedBy = "app.kubernetes.io/managed-by"
	labelTask      = "tmprl.pseudomuto.com/task"
	labelSite      = "tmprl.pseudomuto.com/site"
	managedBy      = "tmprl-connector"

	// maxNameInReason caps how much of a manifest-supplied name a reason
	// quotes. Valid names are DNS labels (at most 63 characters); this keeps
	// a bogus one from pushing a report's reason past its 1024 limit.
	maxNameInReason = 63

	annotationAppArmorPrefix      = "container.apparmor.security.beta.kubernetes.io/"
	annotationSeccompPod          = "seccomp.security.alpha.kubernetes.io/pod"
	annotationSeccompPrefix       = "container.seccomp.security.alpha.kubernetes.io/"
	annotationUnconfined          = "unconfined"
	volumeTypeHostPath            = "hostPath"
	reasonNotJSON                 = "manifest is not valid JSON"
	reasonNotJob                  = "manifest is not a batch/v1 Job"
	reasonStrict                  = "manifest has unknown or duplicate fields"
	reasonHostNetwork             = "hostNetwork isn't allowed"
	reasonHostPID                 = "hostPID isn't allowed"
	reasonHostIPC                 = "hostIPC isn't allowed"
	reasonNodeName                = "nodeName isn't allowed"
	reasonManualSelector          = "manualSelector isn't allowed"
	reasonPodSeccompUnconfined    = "the pod has an unconfined seccomp profile, which isn't allowed"
	reasonPodAppArmorUnconfined   = "the pod has an unconfined AppArmor profile, which isn't allowed"
	reasonPodSELinux              = "the pod sets SELinux options that aren't allowed"
	reasonPodWindowsHostProcess   = "the pod is a Windows HostProcess pod, which isn't allowed"
	reasonFmtAnnotationUnconfined = "pod annotation %s sets an unconfined profile, which isn't allowed"
	reasonFmtHostPath             = "volume %s is a hostPath volume, which isn't allowed"
	reasonFmtVolumeType           = "volume %s has type %s, which isn't allowed"
	reasonFmtProjectedCredential  = "volume %s projects a credential other than the task's token, which isn't allowed"
	reasonFmtImage                = "%s %s uses an image that isn't allowed"
	reasonFmtPrivileged           = "%s %s is privileged, which isn't allowed"
	reasonFmtEscalation           = "%s %s allows privilege escalation, which isn't allowed"
	reasonFmtCapabilities         = "%s %s adds capabilities, which isn't allowed"
	reasonFmtHostPort             = "%s %s uses a hostPort, which isn't allowed"
	reasonFmtProcMount            = "%s %s sets procMount, which isn't allowed"
	reasonFmtSeccompUnconfined    = "%s %s has an unconfined seccomp profile, which isn't allowed"
	reasonFmtAppArmorUnconfined   = "%s %s has an unconfined AppArmor profile, which isn't allowed"
	reasonFmtSELinux              = "%s %s sets SELinux options that aren't allowed"
	reasonFmtWindowsHostProcess   = "%s %s is a Windows HostProcess container, which isn't allowed"
	reasonFmtHandlerHost          = "%s %s has a probe or lifecycle hook with a host, which isn't allowed"
)

var (
	// allowedVolumeTypes are the VolumeSource fields (by JSON name) a task
	// may use: the ones Pod Security's restricted profile allows. Each is
	// either scoped to the pod or to objects in the task namespace. Every
	// other type, including ones added to the API later, mounts something
	// from the node or from outside the namespace, so it's rejected.
	allowedVolumeTypes = map[string]bool{
		"configMap":             true,
		"csi":                   true,
		"downwardAPI":           true,
		"emptyDir":              true,
		"ephemeral":             true,
		"persistentVolumeClaim": true,
		"projected":             true,
		"secret":                true,
	}

	// allowedSELinuxTypes are the SELinux types Pod Security's baseline
	// profile allows. Others, like spc_t, run unconfined.
	allowedSELinuxTypes = map[string]bool{
		"":                   true,
		"container_t":        true,
		"container_init_t":   true,
		"container_kvm_t":    true,
		"container_engine_t": true,
	}
)

type (
	// JobParams is what BuildJob needs from the operator to build a task's
	// Job. Every string field is required.
	JobParams struct {
		// TaskID is the task's ID, which names the Job and its result
		// Secret.
		TaskID string

		// Site is the name of the Site the task was delivered to.
		Site string

		// Namespace is the task namespace, where the Job runs.
		Namespace string

		// ServiceAccount is the Site's task ServiceAccount, which the Job's
		// pods run as.
		ServiceAccount string

		// AllowedImages are the Site's allowed images. Every container's
		// image must be one of them, compared as exact strings.
		AllowedImages []string

		// Owner is the Job's only owner reference (the task's Task).
		Owner metav1.OwnerReference
	}

	// RejectedError is returned by BuildJob when a manifest breaks one of
	// its rules. Reason names the rule and the container or volume that
	// broke it, and nothing else from the manifest, so it's safe to report
	// to the control plane.
	RejectedError struct {
		Reason string
	}

	// container is the part of a container, init container, or ephemeral
	// container that the rules check, with the kind of container it is so
	// reasons can name it.
	container struct {
		kind string
		corev1.Container
	}
)

// BuildJob decodes manifest as a batch/v1 Job, validates it, and returns
// the Job to create with the operator's overrides applied. A
// *RejectedError says which rule the manifest broke; its message is safe
// to report. Any other error means p is incomplete.
//
// The manifest is decoded the way the API server decodes it (case-sensitive
// keys) and strictly: an unknown or duplicate field is rejected rather than
// dropped, so the rules check exactly the Job the operator creates and the
// manifest's author learns about fields this operator doesn't support.
func BuildJob(manifest []byte, p JobParams) (*batchv1.Job, error) {
	if err := p.validate(); err != nil {
		return nil, fmt.Errorf("building a task's Job: %w", err)
	}

	job, err := decodeJob(manifest)
	if err != nil {
		return nil, err
	}

	if err := checkJob(job, p.AllowedImages); err != nil {
		return nil, err
	}

	applyOverrides(job, p)
	return job, nil
}

// JobName returns the name of a task's Job.
func JobName(taskID string) string {
	return "task-" + taskID
}

// ResultSecretName returns the name of the Secret a task writes its result
// to.
func ResultSecretName(taskID string) string {
	return JobName(taskID) + "-result"
}

func (p JobParams) validate() error {
	switch {
	case p.TaskID == "":
		return errors.New("no task ID")
	case p.Site == "":
		return errors.New("no site")
	case p.Namespace == "":
		return errors.New("no task namespace")
	case p.ServiceAccount == "":
		return errors.New("no task ServiceAccount")
	}
	return nil
}

// Error implements error.
func (e *RejectedError) Error() string {
	return "task manifest rejected: " + e.Reason
}

func decodeJob(manifest []byte) (*batchv1.Job, error) {
	job := &batchv1.Job{}
	strictErrs, err := sigsjson.UnmarshalStrict(
		manifest,
		job,
		sigsjson.DisallowDuplicateFields,
		sigsjson.DisallowUnknownFields,
	)
	switch {
	case err != nil:
		return nil, reject(reasonNotJSON)
	case len(strictErrs) > 0:
		return nil, reject(reasonStrict)
	case job.APIVersion != "batch/v1" || job.Kind != "Job":
		return nil, reject(reasonNotJob)
	}
	return job, nil
}

func checkJob(job *batchv1.Job, allowedImages []string) error {
	if job.Spec.ManualSelector != nil && *job.Spec.ManualSelector {
		// A manual selector can match other tasks' pods, which the Job
		// controller would then count and delete as its own.
		return reject(reasonManualSelector)
	}

	pod := &job.Spec.Template
	if err := checkPodSpec(&pod.Spec); err != nil {
		return err
	}
	if err := checkPodAnnotations(pod.Annotations); err != nil {
		return err
	}
	for _, v := range pod.Spec.Volumes {
		if err := checkVolume(v); err != nil {
			return err
		}
	}
	for _, c := range containers(&pod.Spec) {
		if err := checkContainer(c, allowedImages); err != nil {
			return err
		}
	}
	return nil
}

func checkPodSpec(spec *corev1.PodSpec) error {
	switch {
	case spec.HostNetwork:
		return reject(reasonHostNetwork)
	case spec.HostPID:
		return reject(reasonHostPID)
	case spec.HostIPC:
		return reject(reasonHostIPC)
	case spec.NodeName != "":
		// nodeName bypasses the scheduler, and with it the taints that keep
		// workloads off nodes like the control plane's.
		return reject(reasonNodeName)
	}

	sc := spec.SecurityContext
	if sc == nil {
		return nil
	}
	switch {
	case sc.SeccompProfile != nil &&
		sc.SeccompProfile.Type == corev1.SeccompProfileTypeUnconfined:
		return reject(reasonPodSeccompUnconfined)
	case sc.AppArmorProfile != nil &&
		sc.AppArmorProfile.Type == corev1.AppArmorProfileTypeUnconfined:
		return reject(reasonPodAppArmorUnconfined)
	case !seLinuxAllowed(sc.SELinuxOptions):
		return reject(reasonPodSELinux)
	case windowsHostProcess(sc.WindowsOptions):
		return reject(reasonPodWindowsHostProcess)
	}
	return nil
}

// checkPodAnnotations rejects the annotation forms of an unconfined
// seccomp or AppArmor profile. Kubernetes has honored these annotations
// before the fields existed, so they're rejected as if they were the
// fields rather than relying on a given version ignoring them.
func checkPodAnnotations(annotations map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(annotations)) {
		isProfile := key == annotationSeccompPod ||
			strings.HasPrefix(key, annotationSeccompPrefix) ||
			strings.HasPrefix(key, annotationAppArmorPrefix)
		if isProfile && annotations[key] == annotationUnconfined {
			return reject(fmt.Sprintf(reasonFmtAnnotationUnconfined, quote(key)))
		}
	}
	return nil
}

func checkVolume(v corev1.Volume) error {
	if v.HostPath != nil {
		return reject(fmt.Sprintf(reasonFmtHostPath, quote(v.Name)))
	}

	// Walk every VolumeSource field rather than listing the forbidden ones,
	// so a volume type added to the API later is rejected until someone
	// decides it's safe.
	src := reflect.ValueOf(v.VolumeSource)
	for i := range src.NumField() {
		if src.Field(i).IsZero() {
			continue
		}
		name, _, _ := strings.Cut(src.Type().Field(i).Tag.Get("json"), ",")
		if !allowedVolumeTypes[name] {
			return reject(fmt.Sprintf(reasonFmtVolumeType, quote(v.Name), name))
		}
	}

	if v.Projected == nil {
		return nil
	}
	for _, s := range v.Projected.Sources {
		// A token for the API server's own audience is the one the pod is
		// mounted anyway. One for another audience, or a pod certificate,
		// would let the task present its identity to systems outside the
		// cluster that trust it.
		otherToken := s.ServiceAccountToken != nil &&
			s.ServiceAccountToken.Audience != ""
		if otherToken || s.PodCertificate != nil {
			return reject(fmt.Sprintf(reasonFmtProjectedCredential, quote(v.Name)))
		}
	}
	return nil
}

func checkContainer(c container, allowedImages []string) error {
	name := quote(c.Name)
	if !slices.Contains(allowedImages, c.Image) {
		return reject(fmt.Sprintf(reasonFmtImage, c.kind, name))
	}

	for _, port := range c.Ports {
		if port.HostPort != 0 {
			return reject(fmt.Sprintf(reasonFmtHostPort, c.kind, name))
		}
	}

	if handlersHaveHost(c.Container) {
		// The kubelet runs probes and hooks from the node's network, so a
		// host would let the task reach anything the node can.
		return reject(fmt.Sprintf(reasonFmtHandlerHost, c.kind, name))
	}

	sc := c.SecurityContext
	if sc == nil {
		return nil
	}
	reason := ""
	switch {
	case sc.Privileged != nil && *sc.Privileged:
		reason = reasonFmtPrivileged
	case sc.AllowPrivilegeEscalation != nil && *sc.AllowPrivilegeEscalation:
		reason = reasonFmtEscalation
	case sc.Capabilities != nil && len(sc.Capabilities.Add) > 0:
		reason = reasonFmtCapabilities
	case sc.ProcMount != nil && *sc.ProcMount != corev1.DefaultProcMount:
		reason = reasonFmtProcMount
	case sc.SeccompProfile != nil &&
		sc.SeccompProfile.Type == corev1.SeccompProfileTypeUnconfined:
		reason = reasonFmtSeccompUnconfined
	case sc.AppArmorProfile != nil &&
		sc.AppArmorProfile.Type == corev1.AppArmorProfileTypeUnconfined:
		reason = reasonFmtAppArmorUnconfined
	case !seLinuxAllowed(sc.SELinuxOptions):
		reason = reasonFmtSELinux
	case windowsHostProcess(sc.WindowsOptions):
		reason = reasonFmtWindowsHostProcess
	default:
		return nil
	}
	return reject(fmt.Sprintf(reason, c.kind, name))
}

func applyOverrides(job *batchv1.Job, p JobParams) {
	labels := map[string]string{
		labelManagedBy: managedBy,
		labelTask:      p.TaskID,
		labelSite:      p.Site,
	}

	job.Namespace = p.Namespace
	job.Name = JobName(p.TaskID)
	job.Labels = withLabels(job.Labels, labels)
	job.OwnerReferences = []metav1.OwnerReference{p.Owner}

	pod := &job.Spec.Template
	pod.Labels = withLabels(pod.Labels, labels)
	pod.Spec.ServiceAccountName = p.ServiceAccount
	pod.Spec.DeprecatedServiceAccount = ""
	// The task needs its token to write its result Secret.
	pod.Spec.AutomountServiceAccountToken = new(true)

	env := []corev1.EnvVar{
		{Name: envTaskID, Value: p.TaskID},
		{Name: envResultSecret, Value: ResultSecretName(p.TaskID)},
	}
	for _, list := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
		for i := range list {
			list[i].Env = withEnv(list[i].Env, env)
		}
	}
}

// containers returns every container in spec, of every kind, for checking.
func containers(spec *corev1.PodSpec) []container {
	all := make([]container, 0,
		len(spec.InitContainers)+len(spec.Containers)+len(spec.EphemeralContainers))
	for _, c := range spec.InitContainers {
		all = append(all, container{kind: "init container", Container: c})
	}
	for _, c := range spec.Containers {
		all = append(all, container{kind: "container", Container: c})
	}
	for _, c := range spec.EphemeralContainers {
		all = append(all, container{
			kind:      "ephemeral container",
			Container: corev1.Container(c.EphemeralContainerCommon),
		})
	}
	return all
}

func handlersHaveHost(c corev1.Container) bool {
	var handlers []corev1.LifecycleHandler
	for _, probe := range []*corev1.Probe{c.LivenessProbe, c.ReadinessProbe, c.StartupProbe} {
		if probe != nil {
			handlers = append(handlers, corev1.LifecycleHandler{
				HTTPGet:   probe.HTTPGet,
				TCPSocket: probe.TCPSocket,
			})
		}
	}
	if c.Lifecycle != nil {
		for _, h := range []*corev1.LifecycleHandler{c.Lifecycle.PostStart, c.Lifecycle.PreStop} {
			if h != nil {
				handlers = append(handlers, *h)
			}
		}
	}

	return slices.ContainsFunc(handlers, func(h corev1.LifecycleHandler) bool {
		return (h.HTTPGet != nil && h.HTTPGet.Host != "") ||
			(h.TCPSocket != nil && h.TCPSocket.Host != "")
	})
}

func seLinuxAllowed(opts *corev1.SELinuxOptions) bool {
	return opts == nil ||
		(opts.User == "" && opts.Role == "" && allowedSELinuxTypes[opts.Type])
}

func windowsHostProcess(opts *corev1.WindowsSecurityContextOptions) bool {
	return opts != nil && opts.HostProcess != nil && *opts.HostProcess
}

// withLabels returns labels with want set, replacing any values already
// there.
func withLabels(labels, want map[string]string) map[string]string {
	if labels == nil {
		labels = make(map[string]string, len(want))
	}
	maps.Copy(labels, want)
	return labels
}

// withEnv returns env without any variables named in want, then want.
func withEnv(env, want []corev1.EnvVar) []corev1.EnvVar {
	env = slices.DeleteFunc(env, func(e corev1.EnvVar) bool {
		return slices.ContainsFunc(want, func(w corev1.EnvVar) bool {
			return w.Name == e.Name
		})
	})
	return append(env, want...)
}

// quote quotes a manifest-supplied name for a reason, truncated to
// maxNameInReason characters.
func quote(name string) string {
	if runes := []rune(name); len(runes) > maxNameInReason {
		name = string(runes[:maxNameInReason])
	}
	return fmt.Sprintf("%q", name)
}

func reject(reason string) error {
	return &RejectedError{Reason: reason}
}
