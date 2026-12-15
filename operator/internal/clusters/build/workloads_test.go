package build_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/pod-security-admission/api"
	"k8s.io/pod-security-admission/policy"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters/build"
)

func workloadCluster() *v1alpha1.TemporalCluster {
	tc := testCluster()
	tc.Spec.Version = "1.29.1"
	tc.Spec.Images = v1alpha1.ClusterImages{
		Server:     "example.com/server@sha256:" + strings.Repeat("a", 64),
		AdminTools: "example.com/admin-tools@sha256:" + strings.Repeat("b", 64),
		UI:         "example.com/ui@sha256:" + strings.Repeat("c", 64),
	}
	tc.Spec.Replicas = v1alpha1.ClusterReplicas{Frontend: 2, History: 3, Matching: 4, Worker: 1}
	tc.Spec.Database = v1alpha1.ClusterDatabase{SecretName: "prod-db"}
	return tc
}

func envOf(c corev1.Container) map[string]corev1.EnvVar {
	out := map[string]corev1.EnvVar{}
	for _, e := range c.Env {
		out[e.Name] = e
	}
	return out
}

func serverDeployments(dbTLS bool) map[string]*appsv1.Deployment {
	out := map[string]*appsv1.Deployment{}
	for _, svc := range build.Services {
		out[svc] = build.ServerDeployment(workloadCluster(), svc, dbTLS, "hash1")
	}
	return out
}

func TestPodsPassRestricted(t *testing.T) {
	t.Parallel()

	eval, err := policy.NewEvaluator(policy.DefaultChecks(), nil)
	require.NoError(t, err)
	lv := api.LevelVersion{Level: api.LevelRestricted, Version: api.LatestVersion()}

	pods := map[string]*corev1.PodTemplateSpec{}
	for _, dbTLS := range []bool{false, true} {
		for svc, d := range serverDeployments(dbTLS) {
			pods[fmt.Sprintf("%s dbTLS=%v", svc, dbTLS)] = &d.Spec.Template
		}
		pods[fmt.Sprintf("schema dbTLS=%v", dbTLS)] = &build.SchemaJob(workloadCluster(), dbTLS).Spec.Template
	}
	pods["ui"] = &build.UIDeployment(workloadCluster(), "h").Spec.Template

	for name, tpl := range pods {
		t.Run(name+" passes the restricted policy", func(t *testing.T) {
			t.Parallel()
			results := eval.EvaluatePod(lv, &tpl.ObjectMeta, &tpl.Spec)
			agg := policy.AggregateCheckResults(results)
			require.True(t, agg.Allowed, "%v", agg.ForbiddenDetails)

			require.NotNil(t, tpl.Spec.AutomountServiceAccountToken)
			require.False(t, *tpl.Spec.AutomountServiceAccountToken)
			all := append(append([]corev1.Container{}, tpl.Spec.InitContainers...), tpl.Spec.Containers...)
			for _, c := range all {
				sc := c.SecurityContext
				require.NotNil(t, sc, c.Name)
				require.EqualValues(t, 1000, *sc.RunAsUser, c.Name)
				require.EqualValues(t, 1000, *sc.RunAsGroup, c.Name)
				require.True(t, *sc.ReadOnlyRootFilesystem, c.Name)
			}
			var hasTmp bool
			for _, v := range tpl.Spec.Volumes {
				hasTmp = hasTmp || (v.Name == "tmp" && v.EmptyDir != nil)
			}
			require.True(t, hasTmp, "a /tmp emptyDir is required")
		})
	}
}

func TestServerDeployment(t *testing.T) {
	t.Parallel()

	replicas := map[string]int32{"frontend": 2, "history": 3, "matching": 4, "worker": 1}

	t.Run("each service gets its replicas, name, labels, and no owner", func(t *testing.T) {
		t.Parallel()
		for svc, d := range serverDeployments(false) {
			require.Equal(t, "prod-"+svc, d.Name, svc)
			require.Equal(t, "temporal-a", d.Namespace, svc)
			require.EqualValues(t, replicas[svc], *d.Spec.Replicas, svc)
			require.Empty(t, d.OwnerReferences, svc)

			want := map[string]string{
				"tmprl.pseudomuto.com/cluster": "prod",
				"app.kubernetes.io/component":  svc,
			}
			require.Equal(t, want, d.Spec.Selector.MatchLabels, svc)
			for k, v := range want {
				require.Equal(t, v, d.Labels[k], svc)
				require.Equal(t, v, d.Spec.Template.Labels[k], svc)
			}
			require.Equal(t, "hash1",
				d.Spec.Template.Annotations["tmprl.pseudomuto.com/config-hash"], svc)
		}
	})

	t.Run("the image's entrypoint runs with the service named in env", func(t *testing.T) {
		t.Parallel()
		for svc, d := range serverDeployments(false) {
			c := d.Spec.Template.Spec.Containers[0]
			require.Equal(t, workloadCluster().Spec.Images.Server, c.Image, svc)
			require.Empty(t, c.Command, svc)
			require.Empty(t, c.Args, svc)

			env := envOf(c)
			require.Equal(t, build.ConfigPath, env["TEMPORAL_SERVER_CONFIG_FILE_PATH"].Value, svc)
			require.Equal(t, svc, env["SERVICES"].Value, svc)
			require.Equal(t, svc, env["TEMPORAL_SERVICES"].Value, svc)
			require.Equal(t, "status.podIP", env["POD_IP"].ValueFrom.FieldRef.FieldPath, svc)
		}
	})

	t.Run("database settings come from the database Secret by reference", func(t *testing.T) {
		t.Parallel()
		keys := map[string]string{
			"SQL_HOST":                "host",
			"SQL_PORT":                "port",
			"SQL_USER":                "user",
			"TEMPORAL_STORE_PASSWORD": "password",
			"SQL_DATABASE":            "database",
			"SQL_VISIBILITY_DATABASE": "visibilityDatabase",
		}
		for svc, d := range serverDeployments(false) {
			env := envOf(d.Spec.Template.Spec.Containers[0])
			for name, key := range keys {
				e, ok := env[name]
				require.True(t, ok, "%s: %s", svc, name)
				require.Empty(t, e.Value, "%s: %s must not be a literal", svc, name)
				ref := e.ValueFrom.SecretKeyRef
				require.Equal(t, "prod-db", ref.Name, "%s: %s", svc, name)
				require.Equal(t, key, ref.Key, "%s: %s", svc, name)
			}
			_, plainTLS := env["SQL_TLS_SERVER_NAME"]
			require.True(t, plainTLS, svc)
			require.True(t, *env["SQL_TLS_SERVER_NAME"].ValueFrom.SecretKeyRef.Optional, svc)
		}
	})

	t.Run("the worker has no readiness probe and the others check rpc", func(t *testing.T) {
		t.Parallel()
		for svc, d := range serverDeployments(false) {
			probe := d.Spec.Template.Spec.Containers[0].ReadinessProbe
			if svc == "worker" {
				require.Nil(t, probe)
				continue
			}
			require.NotNil(t, probe, svc)
			require.Equal(t, "rpc", probe.TCPSocket.Port.StrVal, svc)
		}
	})

	t.Run("ports match the generated config", func(t *testing.T) {
		t.Parallel()
		cfg := parse(t, build.Config(workloadCluster(), false))
		for svc, d := range serverDeployments(false) {
			got := map[string]int32{}
			for _, p := range d.Spec.Template.Spec.Containers[0].Ports {
				got[p.Name] = p.ContainerPort
			}
			rpc := dig(t, cfg, "services", svc, "rpc").(map[string]any)
			require.EqualValues(t, rpc["grpcPort"], got["rpc"], svc)
			require.EqualValues(t, rpc["membershipPort"], got["membership"], svc)
			require.EqualValues(t, 9090, got["metrics"], svc)
			if svc == "frontend" {
				require.EqualValues(t, rpc["httpPort"], got["http"])
			} else {
				require.NotContains(t, got, "http", svc)
			}
		}
	})

	t.Run("ports are pinned", func(t *testing.T) {
		t.Parallel()
		want := map[string][3]int32{
			"frontend": {7233, 6933, 7243}, "history": {7234, 6934, 0},
			"matching": {7235, 6935, 0}, "worker": {7239, 6939, 0},
		}
		for svc, d := range serverDeployments(false) {
			got := map[string]int32{}
			for _, p := range d.Spec.Template.Spec.Containers[0].Ports {
				got[p.Name] = p.ContainerPort
			}
			require.Equal(t, want[svc][0], got["rpc"], svc)
			require.Equal(t, want[svc][1], got["membership"], svc)
			require.Equal(t, want[svc][2], got["http"], svc)
		}
	})

	t.Run("config is mounted as directories, never with subPath", func(t *testing.T) {
		t.Parallel()
		for svc, d := range serverDeployments(false) {
			spec := d.Spec.Template.Spec
			mounts := map[string]string{}
			for _, m := range spec.Containers[0].VolumeMounts {
				require.Empty(t, m.SubPath, "%s: %s", svc, m.Name)
				mounts[m.MountPath] = m.Name
			}
			for _, dir := range []string{
				build.ConfigDir, build.DynamicConfigDir, build.InternodeTLSDir,
				build.FrontendTLSDir, "/tmp",
			} {
				require.Contains(t, mounts, dir, svc)
			}
			require.NotContains(t, mounts, build.DBTLSDir, svc)

			vols := map[string]corev1.Volume{}
			for _, v := range spec.Volumes {
				vols[v.Name] = v
			}
			require.Equal(t, "prod-config", vols[mounts[build.ConfigDir]].ConfigMap.Name, svc)
			require.Equal(t, "prod-dynamicconfig", vols[mounts[build.DynamicConfigDir]].ConfigMap.Name, svc)
			require.Equal(t, "prod-internode", vols[mounts[build.InternodeTLSDir]].Secret.SecretName, svc)
			require.Equal(t, "prod-frontend-tls", vols[mounts[build.FrontendTLSDir]].Secret.SecretName, svc)
		}
	})

	t.Run("database TLS mounts only the CA item of the database Secret", func(t *testing.T) {
		t.Parallel()
		for svc, d := range serverDeployments(true) {
			spec := d.Spec.Template.Spec
			var name string
			for _, m := range spec.Containers[0].VolumeMounts {
				if m.MountPath == build.DBTLSDir {
					name = m.Name
				}
			}
			require.NotEmpty(t, name, svc)
			for _, v := range spec.Volumes {
				if v.Name != name {
					continue
				}
				require.Equal(t, "prod-db", v.Secret.SecretName, svc)
				require.Equal(t, []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}, v.Secret.Items, svc)
			}
		}
	})
}

func TestSchemaJob(t *testing.T) {
	t.Parallel()

	const (
		defaultDir    = "--schema-dir /etc/temporal/schema/postgresql/v12/temporal/versioned"
		visibilityDir = "--schema-dir /etc/temporal/schema/postgresql/v12/visibility/versioned"
	)

	t.Run("the name carries the version with dashes", func(t *testing.T) {
		t.Parallel()
		job := build.SchemaJob(workloadCluster(), false)
		require.Equal(t, "prod-schema-1-29-1", job.Name)
		require.Equal(t, "temporal-a", job.Namespace)
		require.Empty(t, job.OwnerReferences)
		require.Equal(t, "prod", job.Labels["tmprl.pseudomuto.com/cluster"])
		require.Equal(t, "schema", job.Labels["app.kubernetes.io/component"])
		require.EqualValues(t, 3, *job.Spec.BackoffLimit)
		require.Equal(t, corev1.RestartPolicyNever, job.Spec.Template.Spec.RestartPolicy)
	})

	t.Run("the default store runs first, then visibility, and nothing creates a database", func(t *testing.T) {
		t.Parallel()
		spec := build.SchemaJob(workloadCluster(), false).Spec.Template.Spec
		require.Len(t, spec.InitContainers, 1)
		require.Len(t, spec.Containers, 1)

		steps := []struct {
			c   corev1.Container
			dir string
			db  string
		}{
			{spec.InitContainers[0], defaultDir, "database"},
			{spec.Containers[0], visibilityDir, "visibilityDatabase"},
		}
		for _, s := range steps {
			require.Equal(t, workloadCluster().Spec.Images.AdminTools, s.c.Image)
			require.Equal(t, []string{"sh", "-c"}, s.c.Command[:2])
			script := s.c.Command[2]
			require.Contains(t, script, "temporal-sql-tool")
			require.Contains(t, script, "setup-schema -v 0.0")
			require.Contains(t, script, "update-schema "+s.dir)
			require.NotContains(t, script, "create-database")
			require.NotContains(t, script, "--password")

			env := envOf(s.c)
			require.Equal(t, s.db, env["SQL_DATABASE"].ValueFrom.SecretKeyRef.Key)
			require.Equal(t, "password", env["SQL_PASSWORD"].ValueFrom.SecretKeyRef.Key)
			require.Empty(t, env["SQL_PASSWORD"].Value)
			require.Equal(t, "postgres12", env["SQL_PLUGIN"].Value)
			require.NotContains(t, env, "SQL_TLS")
		}
	})

	t.Run("database TLS sets the TLS env and the server name fallback", func(t *testing.T) {
		t.Parallel()
		spec := build.SchemaJob(workloadCluster(), true).Spec.Template.Spec
		for _, c := range []corev1.Container{spec.InitContainers[0], spec.Containers[0]} {
			env := envOf(c)
			require.Equal(t, "true", env["SQL_TLS"].Value)
			require.Equal(t, build.DBTLSDir+"/ca.crt", env["SQL_TLS_CA_FILE"].Value)
			require.Equal(t, "false", env["SQL_TLS_DISABLE_HOST_VERIFICATION"].Value)
			require.True(t, *env["SQL_TLS_SERVER_NAME"].ValueFrom.SecretKeyRef.Optional)
			require.Contains(t, c.Command[2], "${SQL_TLS_SERVER_NAME:-$SQL_HOST}")
		}
	})
}

func TestServicesFor(t *testing.T) {
	t.Parallel()

	svcs := map[string]*corev1.Service{}
	for _, s := range build.ServicesFor(workloadCluster()) {
		svcs[s.Name] = s
		require.Equal(t, "temporal-a", s.Namespace, s.Name)
		require.Empty(t, s.OwnerReferences, s.Name)
		require.Equal(t, "prod", s.Labels["tmprl.pseudomuto.com/cluster"], s.Name)
		require.NotEmpty(t, s.Labels["app.kubernetes.io/component"], s.Name)
		require.Contains(t,
			[]corev1.ServiceType{"", corev1.ServiceTypeClusterIP}, s.Spec.Type, s.Name)
		require.Equal(t, s.Labels, s.Spec.Selector, s.Name)
	}

	t.Run("every Service is ClusterIP or headless", func(t *testing.T) {
		t.Parallel()
		for name, s := range svcs {
			if strings.HasSuffix(name, "-headless") {
				require.Equal(t, corev1.ClusterIPNone, s.Spec.ClusterIP, name)
				require.True(t, s.Spec.PublishNotReadyAddresses, name)
			} else {
				require.Empty(t, s.Spec.ClusterIP, name)
			}
		}
	})

	t.Run("it has a frontend, a UI, and a headless Service per server service", func(t *testing.T) {
		t.Parallel()
		require.Len(t, svcs, 6)
		for _, svc := range build.Services {
			require.Contains(t, svcs, "prod-"+svc+"-headless")
		}
		require.Contains(t, svcs, "prod-frontend")
		require.Contains(t, svcs, "prod-ui")
		require.EqualValues(t, 8080, svcs["prod-ui"].Spec.Ports[0].Port)
		require.Equal(t, "ui", svcs["prod-ui"].Spec.Selector["app.kubernetes.io/component"])
	})

	t.Run("the frontend serves gRPC and HTTP", func(t *testing.T) {
		t.Parallel()
		var got []int32
		for _, p := range svcs["prod-frontend"].Spec.Ports {
			got = append(got, p.Port)
		}
		require.Equal(t, []int32{7233, 7243}, got)
		require.Equal(t, "frontend", svcs["prod-frontend"].Spec.Selector["app.kubernetes.io/component"])
	})
}

func TestUIDeployment(t *testing.T) {
	t.Parallel()

	d := build.UIDeployment(workloadCluster(), "cert-hash")
	c := d.Spec.Template.Spec.Containers[0]
	env := envOf(c)

	require.Equal(t, "prod-ui", d.Name)
	require.Empty(t, d.OwnerReferences)
	require.EqualValues(t, 1, *d.Spec.Replicas)
	require.Equal(t, workloadCluster().Spec.Images.UI, c.Image)

	t.Run("a renewed certificate rolls the Pods", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "cert-hash", d.Spec.Template.Annotations[build.ConfigHashAnnotation])
		require.Equal(t, "other",
			build.UIDeployment(workloadCluster(), "other").Spec.Template.Annotations[build.ConfigHashAnnotation])
	})

	t.Run("it verifies the frontend's host", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "true", env["TEMPORAL_TLS_ENABLE_HOST_VERIFICATION"].Value)
		require.Equal(t, "prod-frontend.temporal-a.svc:7233", env["TEMPORAL_ADDRESS"].Value)
		require.Equal(t, "prod-frontend.temporal-a.svc", env["TEMPORAL_TLS_SERVER_NAME"].Value)
	})

	t.Run("it uses the UI client certificate", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, build.UITLSDir+"/ca.crt", env["TEMPORAL_TLS_CA"].Value)
		require.Equal(t, build.UITLSDir+"/tls.crt", env["TEMPORAL_TLS_CERT"].Value)
		require.Equal(t, build.UITLSDir+"/tls.key", env["TEMPORAL_TLS_KEY"].Value)

		var secret string
		for _, v := range d.Spec.Template.Spec.Volumes {
			if v.Secret != nil {
				secret = v.Secret.SecretName
			}
		}
		require.Equal(t, "prod-ui-tls", secret)
	})

	t.Run("it listens on 8080 and checks /healthz", func(t *testing.T) {
		t.Parallel()
		require.EqualValues(t, 8080, c.Ports[0].ContainerPort)
		require.Equal(t, "/healthz", c.ReadinessProbe.HTTPGet.Path)
	})
}

func TestNamesFitTheLimit(t *testing.T) {
	t.Parallel()

	tc := workloadCluster()
	tc.Name = strings.Repeat("a", build.MaxClusterNameLength)
	tc.Spec.Version = "1.32.12345"
	require.Len(t, tc.Spec.Version, build.MaxVersionLength)

	names := map[string]string{}
	for _, s := range build.ServicesFor(tc) {
		names["service "+s.Name] = s.Name
	}
	for _, svc := range build.Services {
		names["deployment "+svc] = build.ServerDeployment(tc, svc, true, "h").Name
	}
	names["deployment ui"] = build.UIDeployment(tc, "h").Name
	names["job"] = build.SchemaJob(tc, true).Name
	for _, part := range []string{"ca", "internode", "frontend-tls", "ui-tls", "config", "dynamicconfig"} {
		names["object "+part] = build.Name(tc.Name, part)
	}

	longest := 0
	for what, name := range names {
		longest = max(longest, len(name))
		require.LessOrEqual(t, len(name), 63, what)
	}
	// The limit is tight: the longest name (matching-headless) is 63 long.
	require.Equal(t, 63, longest)
}
