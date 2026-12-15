package build

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

const (
	// ClusterLabel names the TemporalCluster an object belongs to.
	ClusterLabel = "tmprl.pseudomuto.com/cluster"
	// ComponentLabel names the part of the cluster an object is.
	ComponentLabel = "app.kubernetes.io/component"
	// ConfigHashAnnotation is the pod annotation that holds a hash of the
	// config, so a config change rolls the pods.
	ConfigHashAnnotation = "tmprl.pseudomuto.com/config-hash"

	// The database Secret's optional serverName key is mapped to this env var
	// by every pod that connects to the database.
	envServerName = "SQL_TLS_SERVER_NAME"

	// The images run as this user and group. Their USER is a name, which
	// runAsNonRoot can't verify, so the ID is set here.
	runAsID = 1000

	volTmp       = "tmp"
	volConfig    = "config"
	volDynamic   = "dynamic-config"
	volInternode = "internode-tls"
	volFrontend  = "frontend-tls"
	volDBCA      = "db-ca"
	volUI        = "ui-tls"

	schemaRoot = "/etc/temporal/schema/postgresql/v12"
)

// Services are the Temporal services, each its own Deployment.
var Services = []string{"frontend", "history", "matching", "worker"}

// ServerDeployment returns the Deployment for one of Services. configHash
// changes whenever the config does, which rolls the pods. dbTLS mounts the
// database's CA. The pods read the database password through a
// secretKeyRef, so the operator never holds it.
func ServerDeployment(tc *v1alpha1.TemporalCluster, service string, dbTLS bool, configHash string) *appsv1.Deployment {
	p := ports[service]

	replicas := map[string]int32{
		"frontend": tc.Spec.Replicas.Frontend,
		"history":  tc.Spec.Replicas.History,
		"matching": tc.Spec.Replicas.Matching,
		"worker":   tc.Spec.Replicas.Worker,
	}[service]

	containerPorts := []corev1.ContainerPort{
		{Name: "rpc", ContainerPort: p.rpc},
		{Name: "membership", ContainerPort: p.membership},
	}
	if p.http != 0 {
		containerPorts = append(containerPorts, corev1.ContainerPort{Name: "http", ContainerPort: p.http})
	}
	containerPorts = append(containerPorts, corev1.ContainerPort{Name: "metrics", ContainerPort: MetricsPort})

	env := []corev1.EnvVar{
		{Name: "TEMPORAL_SERVER_CONFIG_FILE_PATH", Value: ConfigPath},
		{Name: "SERVICES", Value: service},
		{Name: "TEMPORAL_SERVICES", Value: service},
		{Name: "POD_IP", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.podIP"},
		}},
	}
	env = append(env, dbEnv(tc, "TEMPORAL_STORE_PASSWORD",
		secretEnv(tc, "SQL_DATABASE", "database", false),
		secretEnv(tc, "SQL_VISIBILITY_DATABASE", "visibilityDatabase", false))...)

	mounts := []corev1.VolumeMount{
		{Name: volConfig, MountPath: ConfigDir, ReadOnly: true},
		{Name: volDynamic, MountPath: DynamicConfigDir, ReadOnly: true},
		{Name: volInternode, MountPath: InternodeTLSDir, ReadOnly: true},
		{Name: volFrontend, MountPath: FrontendTLSDir, ReadOnly: true},
		{Name: volTmp, MountPath: "/tmp"},
	}
	volumes := []corev1.Volume{
		configMapVolume(volConfig, Name(tc.Name, "config"), ConfigFile),
		configMapVolume(volDynamic, Name(tc.Name, "dynamicconfig"), DynamicConfigFile),
		secretVolume(volInternode, Name(tc.Name, "internode")),
		secretVolume(volFrontend, Name(tc.Name, "frontend-tls")),
		tmpVolume(),
	}
	if dbTLS {
		mounts = append(mounts, corev1.VolumeMount{Name: volDBCA, MountPath: DBTLSDir, ReadOnly: true})
		volumes = append(volumes, dbCAVolume(tc))
	}

	c := corev1.Container{
		Name:            service,
		Image:           tc.Spec.Images.Server,
		Env:             env,
		Ports:           containerPorts,
		VolumeMounts:    mounts,
		SecurityContext: containerSecurity(),
	}
	if service != "worker" {
		c.ReadinessProbe = &corev1.Probe{
			TCPSocket:     &corev1.TCPSocketAction{Port: intstr.FromString("rpc")},
			PeriodSeconds: 10,
		}
	}

	return deployment(tc, service, replicas, configHash, c, volumes)
}

// SchemaJob returns the Job that sets up and updates both databases' schemas,
// named for the version so a new version runs it again. The default store's
// step is the init container and the visibility store's is the main one (a
// Job needs a container). Both run setup-schema, which does nothing once a
// database is set up, then update-schema; neither creates a database, since
// the customer does.
func SchemaJob(tc *v1alpha1.TemporalCluster, dbTLS bool) *batchv1.Job {
	step := func(name, dbKey, dir string) corev1.Container {
		env := []corev1.EnvVar{{Name: "SQL_PLUGIN", Value: "postgres12"}}
		env = append(env, dbEnv(tc, "SQL_PASSWORD", secretEnv(tc, "SQL_DATABASE", dbKey, false))...)

		mounts := []corev1.VolumeMount{{Name: volTmp, MountPath: "/tmp"}}
		script := "temporal-sql-tool setup-schema -v 0.0 && " +
			"temporal-sql-tool update-schema --schema-dir " + schemaRoot + "/" + dir + "/versioned"

		if dbTLS {
			env = append(env,
				corev1.EnvVar{Name: "SQL_TLS", Value: "true"},
				corev1.EnvVar{Name: "SQL_TLS_CA_FILE", Value: DBTLSDir + "/ca.crt"},
				corev1.EnvVar{Name: "SQL_TLS_DISABLE_HOST_VERIFICATION", Value: "false"},
			)
			mounts = append(mounts, corev1.VolumeMount{Name: volDBCA, MountPath: DBTLSDir, ReadOnly: true})
			script = "export " + envServerName + `="${` + envServerName + ":-$SQL_HOST}\"; " + script
		}

		return corev1.Container{
			Name:            name,
			Image:           tc.Spec.Images.AdminTools,
			Command:         []string{"sh", "-c", script},
			Env:             env,
			VolumeMounts:    mounts,
			SecurityContext: containerSecurity(),
		}
	}

	volumes := []corev1.Volume{tmpVolume()}
	if dbTLS {
		volumes = append(volumes, dbCAVolume(tc))
	}

	labels := labelsFor(tc, "schema")
	spec := podSpec(volumes)
	spec.RestartPolicy = corev1.RestartPolicyNever
	spec.InitContainers = []corev1.Container{step("default-store", "database", "temporal")}
	spec.Containers = []corev1.Container{step("visibility-store", "visibilityDatabase", "visibility")}

	return &batchv1.Job{
		Name:      Name(tc.Name, "schema-"+strings.ReplaceAll(tc.Spec.Version, ".", "-")),
		Namespace: tc.Namespace,
		Labels:    labels,
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](3),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       spec,
			},
		},
	}
}

// UIDeployment returns the web UI's Deployment. It reaches the frontend over
// mTLS with its own client certificate and verifies the frontend's name.
// certHash is a hash of that certificate (never its key), carried on the Pod
// template so a renewed certificate restarts the Pods that hold the old one.
func UIDeployment(tc *v1alpha1.TemporalCluster, certHash string) *appsv1.Deployment {
	host := FrontendHost(tc)

	c := corev1.Container{
		Name:  "ui",
		Image: tc.Spec.Images.UI,
		Env: []corev1.EnvVar{
			{Name: "TEMPORAL_ADDRESS", Value: fmt.Sprintf("%s:%d", host, ports["frontend"].rpc)},
			{Name: "TEMPORAL_TLS_CA", Value: UITLSDir + "/ca.crt"},
			{Name: "TEMPORAL_TLS_CERT", Value: UITLSDir + "/tls.crt"},
			{Name: "TEMPORAL_TLS_KEY", Value: UITLSDir + "/tls.key"},
			{Name: "TEMPORAL_TLS_SERVER_NAME", Value: host},
			{Name: "TEMPORAL_TLS_ENABLE_HOST_VERIFICATION", Value: "true"},
		},
		Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: UIPort}},
		VolumeMounts: []corev1.VolumeMount{
			{Name: volUI, MountPath: UITLSDir, ReadOnly: true},
			{Name: volTmp, MountPath: "/tmp"},
		},
		ReadinessProbe: &corev1.Probe{
			HTTPGet:       &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromString("http")},
			PeriodSeconds: 10,
		},
		SecurityContext: containerSecurity(),
	}

	return deployment(tc, "ui", 1, certHash, c, []corev1.Volume{
		secretVolume(volUI, Name(tc.Name, "ui-tls")),
		tmpVolume(),
	})
}

// ServicesFor returns the cluster's Services: the frontend and the UI
// (ClusterIP) and a headless one per server service for membership. None is
// reachable from outside the cluster.
func ServicesFor(tc *v1alpha1.TemporalCluster) []*corev1.Service {
	svc := func(name, component, clusterIP string, notReady bool, sp ...corev1.ServicePort) *corev1.Service {
		labels := labelsFor(tc, component)
		return &corev1.Service{
			Name: name, Namespace: tc.Namespace, Labels: labels,
			Spec: corev1.ServiceSpec{
				Type:                     corev1.ServiceTypeClusterIP,
				ClusterIP:                clusterIP,
				PublishNotReadyAddresses: notReady,
				Selector:                 labelsFor(tc, component),
				Ports:                    sp,
			},
		}
	}
	port := func(name string, n int32) corev1.ServicePort {
		return corev1.ServicePort{Name: name, Port: n, TargetPort: intstr.FromString(name)}
	}

	fe := ports["frontend"]
	out := []*corev1.Service{
		svc(Name(tc.Name, "frontend"), "frontend", "", false, port("rpc", fe.rpc), port("http", fe.http)),
		svc(Name(tc.Name, "ui"), "ui", "", false, port("http", UIPort)),
	}
	// Membership needs peers' addresses before they are ready: a pod becomes
	// ready only after it has joined the ring.
	for _, s := range Services {
		p := ports[s]
		out = append(out, svc(Name(tc.Name, s+"-headless"), s, corev1.ClusterIPNone, true,
			port("rpc", p.rpc), port("membership", p.membership)))
	}

	return out
}

// deployment wraps c, the only container, in a Deployment for component.
func deployment(
	tc *v1alpha1.TemporalCluster, component string, replicas int32, configHash string,
	c corev1.Container, volumes []corev1.Volume,
) *appsv1.Deployment {
	labels := labelsFor(tc, component)
	spec := podSpec(volumes)
	spec.Containers = []corev1.Container{c}

	meta := metav1.ObjectMeta{Labels: labelsFor(tc, component)}
	if configHash != "" {
		meta.Annotations = map[string]string{ConfigHashAnnotation: configHash}
	}

	return &appsv1.Deployment{
		Name:      Name(tc.Name, component),
		Namespace: tc.Namespace,
		Labels:    labels,
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: labelsFor(tc, component)},
			Template: corev1.PodTemplateSpec{ObjectMeta: meta, Spec: spec},
		},
	}
}

// podSpec returns a pod spec that passes Pod Security restricted, with
// volumes. The caller adds the containers.
func podSpec(volumes []corev1.Volume) corev1.PodSpec {
	return corev1.PodSpec{
		AutomountServiceAccountToken: new(false),
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot:   new(true),
			RunAsUser:      ptr.To[int64](runAsID),
			RunAsGroup:     ptr.To[int64](runAsID),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Volumes: volumes,
	}
}

func containerSecurity() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		RunAsNonRoot:             new(true),
		RunAsUser:                ptr.To[int64](runAsID),
		RunAsGroup:               ptr.To[int64](runAsID),
		AllowPrivilegeEscalation: new(false),
		ReadOnlyRootFilesystem:   new(true),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

// dbEnv returns the env vars that read the database connection from the
// cluster's database Secret, then databases. passwordEnv is the name the
// consumer expects the password under.
func dbEnv(tc *v1alpha1.TemporalCluster, passwordEnv string, databases ...corev1.EnvVar) []corev1.EnvVar {
	out := []corev1.EnvVar{
		secretEnv(tc, "SQL_HOST", "host", false),
		secretEnv(tc, "SQL_PORT", "port", false),
		secretEnv(tc, "SQL_USER", "user", false),
		secretEnv(tc, passwordEnv, "password", false),
	}
	out = append(out, databases...)

	return append(out, secretEnv(tc, envServerName, "serverName", true))
}

// secretEnv returns an env var read from key of the database Secret.
func secretEnv(tc *v1alpha1.TemporalCluster, name, key string, optional bool) corev1.EnvVar {
	ref := &corev1.SecretKeySelector{
		Name: tc.Spec.Database.SecretName,
		Key:  key,
	}
	if optional {
		ref.Optional = new(true)
	}
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: ref}}
}

// dbCAVolume projects only the database Secret's CA, never the whole Secret
// (which holds the password).
func dbCAVolume(tc *v1alpha1.TemporalCluster) corev1.Volume {
	return corev1.Volume{
		Name: volDBCA,
		Secret: &corev1.SecretVolumeSource{
			SecretName: tc.Spec.Database.SecretName,
			Items:      []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}},
		},
	}
}

func configMapVolume(name, configMap, key string) corev1.Volume {
	return corev1.Volume{
		Name: name,
		ConfigMap: &corev1.ConfigMapVolumeSource{
			Name:  configMap,
			Items: []corev1.KeyToPath{{Key: key, Path: key}},
		},
	}
}

func secretVolume(name, secret string) corev1.Volume {
	return corev1.Volume{
		Name:   name,
		Secret: &corev1.SecretVolumeSource{SecretName: secret},
	}
}

func tmpVolume() corev1.Volume {
	return corev1.Volume{
		Name:     volTmp,
		EmptyDir: &corev1.EmptyDirVolumeSource{},
	}
}

// labelsFor returns the labels every object of component carries. They're
// also its selector.
func labelsFor(tc *v1alpha1.TemporalCluster, component string) map[string]string {
	return map[string]string{ClusterLabel: tc.Name, ComponentLabel: component}
}
