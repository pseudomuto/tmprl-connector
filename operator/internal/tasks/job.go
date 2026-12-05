package tasks

import (
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sigsjson "sigs.k8s.io/json"
)

const (
	envTaskID       = "TMPRL_TASK_ID"
	envResultSecret = "TMPRL_RESULT_SECRET"
	envTaskUID      = "TMPRL_TASK_UID"

	envTemporalHostPort   = "TMPRL_TEMPORAL_HOST_PORT"
	envTemporalServerName = "TMPRL_TEMPORAL_SERVER_NAME"
	envTemporalTLS        = "TMPRL_TEMPORAL_TLS"
	envTemporalCredsDir   = "TMPRL_TEMPORAL_CREDENTIALS_DIR"
	envPrometheusURL      = "TMPRL_PROMETHEUS_URL"
	envPrometheusSelector = "TMPRL_PROMETHEUS_SELECTOR"

	// TemporalVolumeName is the name of the pod volume that holds a task's
	// copy of the Site's Temporal credentials. Manifests can't use it.
	TemporalVolumeName = "tmprl-temporal"

	// TemporalMountPath is where gated containers see the credentials copy
	// (see TemporalCredentialKeys). Manifests can't mount anything at or
	// under reservedMountRoot.
	TemporalMountPath = "/var/run/tmprl/temporal"

	reservedMountRoot = "/var/run/tmprl"

	kindInit      = "init container"
	kindContainer = "container"
	kindEphemeral = "ephemeral container"

	// reservedEnvPrefix starts the name of every variable the operator sets.
	// Manifests can't set any, so a task's settings and Temporal access only
	// ever come from the operator.
	reservedEnvPrefix = "TMPRL_"

	labelManagedBy = "app.kubernetes.io/managed-by"
	labelTask      = "tmprl.pseudomuto.com/task"
	labelSite      = "tmprl.pseudomuto.com/site"
	managedBy      = "tmprl-connector"

	// maxNameInReason caps how much of a manifest-supplied name a reason
	// quotes. Valid names are DNS labels (at most 63 characters); this keeps
	// a bogus one from pushing a report's reason past its 1024 limit.
	maxNameInReason = 63

	reasonReservedVolume         = "volume name tmprl-temporal is reserved"
	reasonFmtReservedVolumeMount = "%s %s mounts volume tmprl-temporal, which is reserved"
	reasonFmtReservedMount       = "%s %s mounts under /var/run/tmprl, which is reserved"
	reasonFmtReservedTermination = "%s %s sets a terminationMessagePath under /var/run/tmprl, which is reserved"
	reasonNoTemporalImage        = "no container's image may use the site's Temporal access"
	reasonFmtReservedEnv         = "%s %s sets a TMPRL_ environment variable, which is reserved"
	reasonFmtGatedField          = "%s %s uses the site's Temporal access, so it can't set %s"
	reasonFmtGatedExec           = "%s %s uses the site's Temporal access, so it can't run an exec probe or lifecycle hook"
	reasonTemporalHostAliases    = "hostAliases aren't allowed with Temporal access"
	reasonTemporalDNSConfig      = "dnsConfig isn't allowed with Temporal access"
	reasonTemporalDNSPolicy      = "dnsPolicy must be ClusterFirst or Default with Temporal access"
	reasonTemporalShareProcesses = "shareProcessNamespace isn't allowed with Temporal access"
	reasonTemporalHostname       = "hostname isn't allowed with Temporal access"
	reasonTemporalSubdomain      = "subdomain isn't allowed with Temporal access"
	reasonTemporalParallelism    = "parallelism above 1 isn't allowed with Temporal access"
	reasonTemporalCompletions    = "completions above 1 aren't allowed with Temporal access"

	reasonNotJSON                = "manifest is not valid JSON"
	reasonNotJob                 = "manifest is not a batch/v1 Job"
	reasonStrict                 = "manifest has unknown or duplicate fields"
	reasonHostNetwork            = "hostNetwork isn't allowed"
	reasonHostPID                = "hostPID isn't allowed"
	reasonHostIPC                = "hostIPC isn't allowed"
	reasonNodeName               = "nodeName isn't allowed"
	reasonManualSelector         = "manualSelector isn't allowed"
	reasonManagedBy              = "managedBy isn't allowed"
	reasonSuspend                = "suspend isn't allowed"
	reasonImagePullSecrets       = "imagePullSecrets isn't allowed"
	reasonTolerations            = "tolerations aren't allowed"
	reasonPriorityClassName      = "priorityClassName isn't allowed"
	reasonRuntimeClassName       = "runtimeClassName isn't allowed"
	reasonResourceClaims         = "resourceClaims aren't allowed"
	reasonSchedulingGates        = "schedulingGates aren't allowed"
	reasonOS                     = "os must be linux"
	reasonPodSeccompUnconfined   = "the pod has an unconfined seccomp profile, which isn't allowed"
	reasonPodAppArmorUnconfined  = "the pod has an unconfined AppArmor profile, which isn't allowed"
	reasonPodSELinux             = "the pod sets SELinux options that aren't allowed"
	reasonPodWindowsHostProcess  = "the pod is a Windows HostProcess pod, which isn't allowed"
	reasonFmtHostPath            = "volume %s is a hostPath volume, which isn't allowed"
	reasonFmtVolumeType          = "volume %s has type %s, which isn't allowed"
	reasonFmtProjectedCredential = "volume %s projects a credential other than the task's token, which isn't allowed"
	reasonFmtProjectedSource     = "volume %s projects a %s source, which isn't allowed"
	reasonFmtExistingStorage     = "volume %s claims existing storage, which isn't allowed"
	reasonFmtEnvReference        = "%s %s reads a Secret or ConfigMap into its environment, which isn't allowed"
	reasonFmtImage               = "%s %s uses an image that isn't allowed"
	reasonFmtPrivileged          = "%s %s is privileged, which isn't allowed"
	reasonFmtEscalation          = "%s %s allows privilege escalation, which isn't allowed"
	reasonFmtCapabilities        = "%s %s adds capabilities, which isn't allowed"
	reasonFmtHostPort            = "%s %s uses a hostPort, which isn't allowed"
	reasonFmtProcMount           = "%s %s sets procMount, which isn't allowed"
	reasonFmtSeccompUnconfined   = "%s %s has an unconfined seccomp profile, which isn't allowed"
	reasonFmtAppArmorUnconfined  = "%s %s has an unconfined AppArmor profile, which isn't allowed"
	reasonFmtSELinux             = "%s %s sets SELinux options that aren't allowed"
	reasonFmtWindowsHostProcess  = "%s %s is a Windows HostProcess container, which isn't allowed"
	reasonFmtHandlerHost         = "%s %s has a probe or lifecycle hook with a host, which isn't allowed"
)

var (
	// TemporalCredentialKeys are the only keys of a Site's Temporal Secret
	// that are copied for a task, and so the files gated containers find in
	// TemporalMountPath.
	TemporalCredentialKeys = []string{
		"tls.crt", "tls.key", "ca.crt",
		"token", "prometheus-token", "prometheus-ca.crt",
	}

	// allowedVolumeTypes are the VolumeSource fields (by JSON name) a task
	// may use. Every other type, including ones added to the API later, is
	// rejected.
	//
	// It's narrower than Pod Security's restricted list on purpose. The
	// kubelet fetches secret, configMap, and persistentVolumeClaim volumes,
	// and a csi volume's nodePublishSecretRef, under the node's authority,
	// not the pod's ServiceAccount's, so they could read anything of their
	// kind in the task namespace, such as other tasks' result Secrets. A
	// task reads Secrets and ConfigMaps through the API, as its own
	// ServiceAccount. Never add "image": newer Pod Security allows it, but
	// it mounts an image the allowlist hasn't approved.
	allowedVolumeTypes = map[string]bool{
		"downwardAPI": true,
		"emptyDir":    true,
		"ephemeral":   true,
		"projected":   true,
	}

	// allowedProjections are the VolumeProjection fields (by JSON name) a
	// projected volume may use. Projected secret and configMap sources are
	// fetched under the node's authority, like the volumes, and a pod
	// certificate is a credential beyond the task's token.
	allowedProjections = map[string]bool{
		"clusterTrustBundle":  true,
		"downwardAPI":         true,
		"serviceAccountToken": true,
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

		// Temporal is the access to the Site's Temporal that the task gets,
		// or nil for none. When set, BuildJob refuses a manifest with no
		// container whose image is in Temporal.AllowedImages, or one that
		// could change a gated container's environment, files, or name
		// resolution, and gives only such containers the access.
		Temporal *TemporalAccess
	}

	// TemporalAccess is what a task's gated containers get to reach the
	// Site's Temporal: environment variables and, when SecretName is set, a
	// read-only mount of that Secret (the task's copy of the credentials).
	TemporalAccess struct {
		// HostPort is the Temporal frontend's address.
		HostPort string

		// ServerName is the TLS server name to verify, if any.
		ServerName string

		// TLS says whether the connection uses TLS.
		TLS bool

		// PrometheusURL and PrometheusSelector are the Site's metrics
		// endpoint and selector. Each is passed only when set.
		PrometheusURL, PrometheusSelector string

		// SecretName is the task's copy of the credentials, or "" when
		// there's none (nothing is then mounted).
		SecretName string

		// AllowedImages are the Site's spec.temporal.allowedImages. A
		// container is gated when its image is exactly one of them.
		AllowedImages []string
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

	if err := checkJob(job, p); err != nil {
		return nil, err
	}

	applyOverrides(job, p)
	return job, nil
}

// TemporalSecretName returns the name of a task's copy of the Site's
// Temporal credentials.
func TemporalSecretName(taskID string) string {
	return JobName(taskID) + "-temporal"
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

// gates reports whether c's image is one the Site allows Temporal access
// for.
func (a *TemporalAccess) gates(c *corev1.Container) bool {
	return slices.Contains(a.AllowedImages, c.Image)
}

// Error implements error.
func (e *RejectedError) Error() string {
	return "task manifest rejected: " + e.Reason
}

// gated reports whether c gets a's Temporal access. Ephemeral containers
// never do (see gatable).
func (c container) gated(a *TemporalAccess) bool {
	return a != nil && c.kind != kindEphemeral && a.gates(&c.Container)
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

func checkJob(job *batchv1.Job, p JobParams) error {
	if job.Spec.ManualSelector != nil && *job.Spec.ManualSelector {
		// A manual selector can match other tasks' pods, which the Job
		// controller would then count and delete as its own.
		return reject(reasonManualSelector)
	}
	if job.Spec.ManagedBy != nil {
		// Any value hands the Job to another controller, or to none.
		return reject(reasonManagedBy)
	}
	if job.Spec.Suspend != nil && *job.Spec.Suspend {
		// Nothing would ever resume it.
		return reject(reasonSuspend)
	}

	pod := &job.Spec.Template
	if err := checkPodSpec(&pod.Spec); err != nil {
		return err
	}
	if p.Temporal != nil {
		// Each pod gets the Site's credentials and writes the one result,
		// so a task with Temporal access runs one pod at a time and once.
		switch {
		case job.Spec.Parallelism != nil && *job.Spec.Parallelism > 1:
			return reject(reasonTemporalParallelism)
		case job.Spec.Completions != nil && *job.Spec.Completions > 1:
			return reject(reasonTemporalCompletions)
		}
		if err := checkTemporalPodSpec(&pod.Spec); err != nil {
			return err
		}
	}
	for _, v := range pod.Spec.Volumes {
		if err := checkVolume(v); err != nil {
			return err
		}
	}
	for _, c := range containers(&pod.Spec) {
		if err := checkContainer(c, p); err != nil {
			return err
		}
	}

	if p.Temporal != nil && !slices.ContainsFunc(gatable(&pod.Spec), p.Temporal.gates) {
		// Without a gated container the access would go to nobody, and the
		// task couldn't do what it was sent for.
		return reject(reasonNoTemporalImage)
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
		// nodeName bypasses the scheduler, and with it every taint. With
		// tolerations rejected too, a task only lands on untainted nodes;
		// nodeSelector and affinity only narrow which of those.
		return reject(reasonNodeName)
	case len(spec.Tolerations) > 0:
		return reject(reasonTolerations)
	case spec.PriorityClassName != "":
		// A high priority class lets a task preempt other workloads.
		return reject(reasonPriorityClassName)
	case spec.RuntimeClassName != nil:
		// The runtime handler is the cluster's choice, not the manifest's.
		return reject(reasonRuntimeClassName)
	case len(spec.ResourceClaims) > 0:
		// Device access (DRA) is the cluster's to grant, not the
		// manifest's.
		return reject(reasonResourceClaims)
	case len(spec.SchedulingGates) > 0:
		// Nothing would ever remove them, so the pod would never schedule.
		return reject(reasonSchedulingGates)
	case spec.OS != nil && spec.OS.Name != corev1.Linux:
		// BuildJob forces allowPrivilegeEscalation off, which the API server
		// refuses on Windows pods, so say so up front.
		return reject(reasonOS)
	case len(spec.ImagePullSecrets) > 0:
		// The kubelet reads these under the node's authority. Allowed
		// images must be pullable without them.
		return reject(reasonImagePullSecrets)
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

// checkTemporalPodSpec checks the pod of a task with Temporal access. Its
// gated containers take where to connect only from the operator's env, so
// the manifest can't change how those hosts resolve either, or let another
// container read a gated process's environment and files.
func checkTemporalPodSpec(spec *corev1.PodSpec) error {
	switch {
	case spec.ShareProcessNamespace != nil && *spec.ShareProcessNamespace:
		// An ungated container could read the gated process's
		// /proc/<pid>/environ and /proc/<pid>/root, which hold the env and
		// the credentials mount.
		return reject(reasonTemporalShareProcesses)
	case spec.Hostname != "":
		// The kubelet writes the pod's hostname and subdomain into
		// /etc/hosts, so a single-label host could resolve to the pod.
		return reject(reasonTemporalHostname)
	case spec.Subdomain != "":
		return reject(reasonTemporalSubdomain)
	case len(spec.HostAliases) > 0:
		return reject(reasonTemporalHostAliases)
	case spec.DNSConfig != nil:
		return reject(reasonTemporalDNSConfig)
	case spec.DNSPolicy != "" &&
		spec.DNSPolicy != corev1.DNSClusterFirst &&
		spec.DNSPolicy != corev1.DNSDefault:
		return reject(reasonTemporalDNSPolicy)
	}
	return nil
}

func checkVolume(v corev1.Volume) error {
	if v.Name == TemporalVolumeName {
		// Injection adds this volume itself, after the checks, so a
		// manifest's can never be taken for it.
		return reject(reasonReservedVolume)
	}

	if v.HostPath != nil {
		return reject(fmt.Sprintf(reasonFmtHostPath, quote(v.Name)))
	}

	if name := setField(v.VolumeSource, allowedVolumeTypes); name != "" {
		return reject(fmt.Sprintf(reasonFmtVolumeType, quote(v.Name), name))
	}

	if e := v.Ephemeral; e != nil && e.VolumeClaimTemplate != nil {
		// A new, empty claim is the pod's own. One cloned from a data
		// source, or bound to a named or selected volume (PersistentVolumes
		// aren't namespaced), would reach data the task doesn't own.
		spec := e.VolumeClaimTemplate.Spec
		if spec.DataSource != nil || spec.DataSourceRef != nil ||
			spec.VolumeName != "" || spec.Selector != nil {
			return reject(fmt.Sprintf(reasonFmtExistingStorage, quote(v.Name)))
		}
	}

	if v.Projected == nil {
		return nil
	}
	for _, s := range v.Projected.Sources {
		if name := setField(s, allowedProjections); name != "" {
			return reject(fmt.Sprintf(reasonFmtProjectedSource, quote(v.Name), name))
		}
		// A token for the API server's own audience is the one the pod is
		// mounted anyway. One for another audience would let the task
		// present its identity to systems outside the cluster that trust
		// it.
		if s.ServiceAccountToken != nil && s.ServiceAccountToken.Audience != "" {
			return reject(fmt.Sprintf(reasonFmtProjectedCredential, quote(v.Name)))
		}
	}
	return nil
}

func checkContainer(c container, p JobParams) error {
	name := quote(c.Name)
	if !slices.Contains(p.AllowedImages, c.Image) {
		return reject(fmt.Sprintf(reasonFmtImage, c.kind, name))
	}

	for _, m := range c.VolumeMounts {
		if mountsUnderReserved(m.MountPath) {
			return reject(fmt.Sprintf(reasonFmtReservedMount, c.kind, name))
		}
	}

	// The kubelet bind-mounts the termination log at this path after the
	// volume mounts, so one under the credentials mount would shadow a
	// credential file with an empty, writable one.
	if mountsUnderReserved(c.TerminationMessagePath) {
		return reject(fmt.Sprintf(reasonFmtReservedTermination, c.kind, name))
	}

	// Only injection may attach the credentials volume, and only to gated
	// containers; a manifest naming it would give any container the Secret.
	if slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == TemporalVolumeName
	}) || slices.ContainsFunc(c.VolumeDevices, func(d corev1.VolumeDevice) bool {
		return d.Name == TemporalVolumeName
	}) {
		return reject(fmt.Sprintf(reasonFmtReservedVolumeMount, c.kind, name))
	}

	if c.gated(p.Temporal) {
		if field := gatedField(c.Container); field != "" {
			return reject(fmt.Sprintf(reasonFmtGatedField, c.kind, name, field))
		}
		if handlersExec(c.Container) {
			// An exec probe or hook runs any binary in the gated image with
			// the operator's env and mount, which refusing command would
			// otherwise prevent.
			return reject(fmt.Sprintf(reasonFmtGatedExec, c.kind, name))
		}
	}

	if slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool {
		return strings.HasPrefix(e.Name, reservedEnvPrefix)
	}) {
		return reject(fmt.Sprintf(reasonFmtReservedEnv, c.kind, name))
	}

	for _, port := range c.Ports {
		if port.HostPort != 0 {
			return reject(fmt.Sprintf(reasonFmtHostPort, c.kind, name))
		}
	}

	if readsSecretOrConfigMap(c.Container) {
		// The kubelet resolves these under the node's authority, so they
		// could read any Secret or ConfigMap in the task namespace.
		return reject(fmt.Sprintf(reasonFmtEnvReference, c.kind, name))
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
	// The Job and its pod template get fresh metadata: nothing from the
	// manifest's survives. Labels opt pods into injecting webhooks (which
	// add containers with images off the allowlist) and into
	// NetworkPolicies and Services, annotations configure those webhooks,
	// and the rest (finalizers, owners, server-set fields) is the
	// operator's to decide.
	job.ObjectMeta = metav1.ObjectMeta{
		Name:            JobName(p.TaskID),
		Namespace:       p.Namespace,
		Labels:          taskLabels(p),
		OwnerReferences: []metav1.OwnerReference{p.Owner},
	}
	job.Status = batchv1.JobStatus{}
	// The operator's retention cleans up finished Jobs. A TTL could delete
	// one before the operator reads how it ended.
	job.Spec.TTLSecondsAfterFinished = nil

	pod := &job.Spec.Template
	pod.ObjectMeta = metav1.ObjectMeta{Labels: taskLabels(p)}
	for _, v := range pod.Spec.Volumes {
		// Some provisioners act on a claim's labels and annotations, the
		// only metadata a claim template may carry.
		if v.Ephemeral != nil && v.Ephemeral.VolumeClaimTemplate != nil {
			v.Ephemeral.VolumeClaimTemplate.ObjectMeta = metav1.ObjectMeta{}
		}
	}
	pod.Spec.ServiceAccountName = p.ServiceAccount
	pod.Spec.DeprecatedServiceAccount = ""
	// The task needs its token to write its result Secret.
	pod.Spec.AutomountServiceAccountToken = new(true)

	env := []corev1.EnvVar{
		{Name: envTaskID, Value: p.TaskID},
		{Name: envTaskUID, Value: string(p.Owner.UID)},
		{Name: envResultSecret, Value: ResultSecretName(p.TaskID)},
	}
	for _, list := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
		for i := range list {
			c := &list[i]
			c.Env = withEnv(c.Env, env)
			if c.SecurityContext == nil {
				c.SecurityContext = &corev1.SecurityContext{}
			}
			c.SecurityContext.AllowPrivilegeEscalation = new(false)
		}
	}

	if p.Temporal != nil {
		injectTemporal(&pod.Spec, p.Temporal)
	}
}

// injectTemporal gives the containers a's gate admits the Temporal env and,
// when there's a credentials copy, a read-only mount of it. It runs after
// every check, so the Secret volume it adds is never judged as the
// manifest's own.
func injectTemporal(spec *corev1.PodSpec, a *TemporalAccess) {
	env := []corev1.EnvVar{
		{Name: envTemporalHostPort, Value: a.HostPort},
		{Name: envTemporalTLS, Value: strconv.FormatBool(a.TLS)},
	}
	for _, opt := range []corev1.EnvVar{
		{Name: envTemporalServerName, Value: a.ServerName},
		{Name: envPrometheusURL, Value: a.PrometheusURL},
		{Name: envPrometheusSelector, Value: a.PrometheusSelector},
	} {
		if opt.Value != "" {
			env = append(env, opt)
		}
	}
	if a.SecretName != "" {
		env = append(env, corev1.EnvVar{Name: envTemporalCredsDir, Value: TemporalMountPath})
		spec.Volumes = append(spec.Volumes, corev1.Volume{
			Name: TemporalVolumeName,
			Secret: &corev1.SecretVolumeSource{
				SecretName: a.SecretName,
				// Task pods run non-root and Secret files are root-owned,
				// so 0400 would be unreadable; only gated containers mount
				// the volume.
				DefaultMode: new(int32(0o444)),
				Optional:    new(false),
			},
		})
	}

	// The loop variable is a pointer into spec's slices, so it edits them.
	for _, c := range gatable(spec) {
		if !a.gates(c) {
			continue
		}
		c.Env = withEnv(c.Env, env)
		if a.SecretName != "" {
			c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
				Name:      TemporalVolumeName,
				MountPath: TemporalMountPath,
				ReadOnly:  true,
			})
		}
	}
}

// containers returns every container in spec, of every kind, for checking.
func containers(spec *corev1.PodSpec) []container {
	all := make([]container, 0,
		len(spec.InitContainers)+len(spec.Containers)+len(spec.EphemeralContainers))
	for _, c := range spec.InitContainers {
		all = append(all, container{kind: kindInit, Container: c})
	}
	for _, c := range spec.Containers {
		all = append(all, container{kind: kindContainer, Container: c})
	}
	for _, c := range spec.EphemeralContainers {
		all = append(all, container{
			kind:      kindEphemeral,
			Container: corev1.Container(c.EphemeralContainerCommon),
		})
	}
	return all
}

// gatable returns pointers to the containers and init containers in spec,
// which are the ones that can get Temporal access. Ephemeral containers
// can't be part of a Job's pod template, so they never do.
func gatable(spec *corev1.PodSpec) []*corev1.Container {
	all := make([]*corev1.Container, 0, len(spec.InitContainers)+len(spec.Containers))
	for _, list := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for i := range list {
			all = append(all, &list[i])
		}
	}
	return all
}

// mountsUnderReserved reports whether a container path (a mount or a
// termination message path; "" is neither) is reservedMountRoot or below it,
// after cleaning, so "..", "." and trailing slashes don't hide it.
func mountsUnderReserved(mountPath string) bool {
	if mountPath == "" {
		return false
	}
	clean := path.Clean(mountPath)
	return clean == reservedMountRoot || strings.HasPrefix(clean, reservedMountRoot+"/")
}

// gatedField returns the JSON name of the first field c sets that a gated
// container can't, or "" if there's none. A gated container gets only the
// operator's env and mount: env could redirect or intercept where its
// credentials go (SSL_CERT_FILE, proxies, TMPRL_ settings the Site left
// unset), and a command or mount could swap the binary or its trust store.
// Kinds pass their parameters as args.
func gatedField(c corev1.Container) string {
	switch {
	case len(c.Env) > 0:
		return "env"
	case len(c.EnvFrom) > 0:
		return "envFrom"
	case len(c.Command) > 0:
		return "command"
	case len(c.VolumeMounts) > 0:
		return "volumeMounts"
	case len(c.VolumeDevices) > 0:
		return "volumeDevices"
	}
	return ""
}

// handlers returns c's probes and lifecycle hooks as lifecycle handlers.
// gRPC probes have no host or exec, so they're left out.
func handlers(c corev1.Container) []corev1.LifecycleHandler {
	var all []corev1.LifecycleHandler
	for _, probe := range []*corev1.Probe{c.LivenessProbe, c.ReadinessProbe, c.StartupProbe} {
		if probe != nil {
			all = append(all, corev1.LifecycleHandler{
				Exec:      probe.Exec,
				HTTPGet:   probe.HTTPGet,
				TCPSocket: probe.TCPSocket,
			})
		}
	}
	if c.Lifecycle != nil {
		for _, h := range []*corev1.LifecycleHandler{c.Lifecycle.PostStart, c.Lifecycle.PreStop} {
			if h != nil {
				all = append(all, *h)
			}
		}
	}
	return all
}

func handlersHaveHost(c corev1.Container) bool {
	return slices.ContainsFunc(handlers(c), func(h corev1.LifecycleHandler) bool {
		return (h.HTTPGet != nil && h.HTTPGet.Host != "") ||
			(h.TCPSocket != nil && h.TCPSocket.Host != "")
	})
}

func handlersExec(c corev1.Container) bool {
	return slices.ContainsFunc(handlers(c), func(h corev1.LifecycleHandler) bool {
		return h.Exec != nil
	})
}

func readsSecretOrConfigMap(c corev1.Container) bool {
	for _, e := range c.Env {
		if e.ValueFrom != nil &&
			(e.ValueFrom.SecretKeyRef != nil || e.ValueFrom.ConfigMapKeyRef != nil) {
			return true
		}
	}
	return slices.ContainsFunc(c.EnvFrom, func(e corev1.EnvFromSource) bool {
		return e.SecretRef != nil || e.ConfigMapRef != nil
	})
}

func seLinuxAllowed(opts *corev1.SELinuxOptions) bool {
	return opts == nil ||
		(opts.User == "" && opts.Role == "" && allowedSELinuxTypes[opts.Type])
}

func windowsHostProcess(opts *corev1.WindowsSecurityContextOptions) bool {
	return opts != nil && opts.HostProcess != nil && *opts.HostProcess
}

// taskLabels returns the labels a task's Job and pods carry, and no
// others.
func taskLabels(p JobParams) map[string]string {
	return map[string]string{
		labelManagedBy: managedBy,
		labelTask:      p.TaskID,
		labelSite:      p.Site,
	}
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

// setField returns the JSON name of the first field set in v (a struct
// with one field per kind, like VolumeSource) that allowed doesn't list,
// or "" if there's none. It walks every field rather than listing the
// forbidden ones, so a kind added to the API later is rejected until
// someone decides it's safe.
func setField(v any, allowed map[string]bool) string {
	rv := reflect.ValueOf(v)
	for i := range rv.NumField() {
		if rv.Field(i).IsZero() {
			continue
		}
		name, _, _ := strings.Cut(rv.Type().Field(i).Tag.Get("json"), ",")
		if !allowed[name] {
			return name
		}
	}
	return ""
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
