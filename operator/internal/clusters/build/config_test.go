package build_test

import (
	"bytes"
	"strings"
	"testing"
	"text/template"

	"github.com/Masterminds/sprig/v3"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/clusters/build"
)

func testCluster() *v1alpha1.TemporalCluster {
	return &v1alpha1.TemporalCluster{
		Name: "prod", Namespace: "temporal-a",
		Spec: v1alpha1.TemporalClusterSpec{SiteName: "s", HistoryShards: 512},
	}
}

func parse(t *testing.T, b []byte) map[string]any {
	t.Helper()
	_, body, ok := bytes.Cut(b, []byte("\n"))
	require.True(t, ok)
	var out map[string]any
	require.NoError(t, yaml.Unmarshal(body, &out))
	return out
}

func dig(t *testing.T, m map[string]any, path ...string) any {
	t.Helper()
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		require.True(t, ok, "%v: not a map at %q", path, p)
		cur, ok = mm[p]
		require.True(t, ok, "%v: missing %q", path, p)
	}
	return cur
}

func TestName(t *testing.T) {
	t.Parallel()
	require.Equal(t, "prod-frontend-headless", build.Name("prod", "frontend-headless"))
}

func TestFrontendHost(t *testing.T) {
	t.Parallel()
	require.Equal(t, "prod-frontend.temporal-a.svc", build.FrontendHost(testCluster()))
}

func TestConfig(t *testing.T) {
	t.Parallel()

	t.Run("it is a template", func(t *testing.T) {
		t.Parallel()
		out := build.Config(testCluster(), false)
		require.True(t, strings.HasPrefix(string(out), "# enable-template\n"))
	})

	t.Run("it uses the cluster's settings", func(t *testing.T) {
		t.Parallel()
		cfg := parse(t, build.Config(testCluster(), false))

		require.EqualValues(t, 512, dig(t, cfg, "persistence", "numHistoryShards"))
		require.Equal(t, "prod-frontend.temporal-a.svc:7233",
			dig(t, cfg, "publicClient", "hostPort"))
		require.Equal(t, true,
			dig(t, cfg, "global", "tls", "frontend", "server", "requireClientAuth"))
		require.Equal(t, true,
			dig(t, cfg, "global", "tls", "internode", "server", "requireClientAuth"))
		require.Equal(t, "prod-internode",
			dig(t, cfg, "global", "tls", "internode", "client", "serverName"))
		require.Equal(t, "prod-frontend.temporal-a.svc",
			dig(t, cfg, "global", "tls", "frontend", "client", "serverName"))
	})

	t.Run("both stores use postgres12 and the password comes from env", func(t *testing.T) {
		t.Parallel()
		cfg := parse(t, build.Config(testCluster(), false))

		for _, store := range []string{"default", "visibility"} {
			sql := dig(t, cfg, "persistence", "datastores", store, "sql")
			m := sql.(map[string]any)
			require.Equal(t, "postgres12", m["pluginName"])
			require.Contains(t, m["password"], "env `TEMPORAL_STORE_PASSWORD`")
		}
	})

	t.Run("database TLS is present only when asked for", func(t *testing.T) {
		t.Parallel()
		for dbTLS, want := range map[bool]bool{false: false, true: true} {
			cfg := parse(t, build.Config(testCluster(), dbTLS))
			sql := dig(t, cfg, "persistence", "datastores", "default", "sql").(map[string]any)
			tls, has := sql["tls"].(map[string]any)
			require.Equal(t, want, has)
			if want {
				require.Equal(t, build.DBTLSDir+"/ca.crt", tls["caFile"])
				require.Equal(t, true, tls["enabled"])
			}
		}
	})

	t.Run("it holds no literal secret", func(t *testing.T) {
		t.Parallel()
		out := string(build.Config(testCluster(), true))
		require.Contains(t, out, "env `POD_IP`")
		require.Contains(t, out, "env `SQL_HOST`")
	})

	t.Run("env values survive rendering as quoted YAML scalars", func(t *testing.T) {
		t.Parallel()
		const nasty = `it's "a" #pass: word {{x}}`
		vars := map[string]string{
			"SQL_HOST": "db.example", "SQL_PORT": "5432", "SQL_USER": nasty,
			"SQL_DATABASE": nasty, "SQL_VISIBILITY_DATABASE": nasty,
			"TEMPORAL_STORE_PASSWORD": nasty, "POD_IP": "10.0.0.1",
		}
		funcs := sprig.FuncMap()
		funcs["env"] = func(k string) string { return vars[k] }

		// Temporal renders the file with text/template and sprig, then parses it.
		tpl, err := template.New("config").Funcs(funcs).
			Parse(string(build.Config(testCluster(), true)))
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, tpl.Execute(&buf, nil))

		cfg := parse(t, buf.Bytes())
		for _, store := range []string{"default", "visibility"} {
			sql := dig(t, cfg, "persistence", "datastores", store, "sql").(map[string]any)
			require.Equal(t, nasty, sql["password"])
			require.Equal(t, nasty, sql["user"])
		}
	})

	t.Run("the database server name falls back to the host", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct{ serverName, want string }{
			"unset":    {"", "db.example"},
			"override": {"pg.internal", "pg.internal"},
		} {
			vars := map[string]string{"SQL_HOST": "db.example", "SQL_TLS_SERVER_NAME": tc.serverName}
			funcs := sprig.FuncMap()
			funcs["env"] = func(k string) string { return vars[k] }

			tpl, err := template.New("config").Funcs(funcs).
				Parse(string(build.Config(testCluster(), true)))
			require.NoError(t, err, name)
			var buf bytes.Buffer
			require.NoError(t, tpl.Execute(&buf, nil), name)

			cfg := parse(t, buf.Bytes())
			sql := dig(t, cfg, "persistence", "datastores", "default", "sql").(map[string]any)
			require.Equal(t, tc.want, sql["tls"].(map[string]any)["serverName"], name)
		}
	})
}
