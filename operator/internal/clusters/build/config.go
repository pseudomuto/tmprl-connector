package build

import (
	"fmt"

	"sigs.k8s.io/yaml"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

// Names and paths every builder shares.
const (
	// ConfigFile is the server config file's name in ConfigDir.
	ConfigFile = "config.yaml"
	// ConfigDir is where the server config file is mounted.
	ConfigDir = "/etc/temporal/config"
	// ConfigPath is the server config file's path.
	ConfigPath = ConfigDir + "/" + ConfigFile
	// DynamicConfigFile is the dynamic config file's name in DynamicConfigDir.
	DynamicConfigFile = "dynamic_config.yaml"
	// DynamicConfigDir is where the dynamic config file is mounted.
	DynamicConfigDir = "/etc/temporal/dynamic_config"
	// InternodeTLSDir holds the internode certificate, key, and CA.
	InternodeTLSDir = "/etc/temporal/tls/internode"
	// FrontendTLSDir holds the frontend certificate, key, and CA.
	FrontendTLSDir = "/etc/temporal/tls/frontend"
	// DBTLSDir holds the CA the database's certificate is checked against.
	DBTLSDir = "/etc/temporal/tls/db"
	// UITLSDir holds the UI's client certificate, key, and the CA.
	UITLSDir = "/etc/temporal/tls/ui"
	// MetricsPort is the port every server service serves Prometheus
	// metrics on.
	MetricsPort = 9090
	// UIPort is the web UI's port.
	UIPort = 8080
	// MaxClusterNameLength is the longest TemporalCluster name the operator
	// accepts. Services are DNS-1035 labels (at most 63 characters) and the
	// longest name built from a cluster's is "<cluster>-matching-headless",
	// which adds 18, so 63 - 18 = 45.
	MaxClusterNameLength = 45
	// MaxVersionLength is the longest spec.version the operator accepts (the
	// CRD's maxLength must match). The schema Job is named
	// "<cluster>-schema-<version>", so with a cluster name of
	// MaxClusterNameLength: 45 + len("-schema-") + 10 = 63.
	MaxVersionLength = 10
)

// ports maps each server service to its ports. http is 0 for a service with
// no HTTP API.
var ports = map[string]servicePorts{
	"frontend": {rpc: 7233, membership: 6933, http: 7243},
	"history":  {rpc: 7234, membership: 6934},
	"matching": {rpc: 7235, membership: 6935},
	"worker":   {rpc: 7239, membership: 6939},
}

// servicePorts are the ports of one server service. The config and the
// workloads both read them from here, so they can't disagree.
type servicePorts struct {
	rpc, membership, http int32
}

// Name returns the name of cluster's object for part ("frontend", "ca",
// "config", "schema-1.2.3", "history-headless", ...): "<cluster>-<part>".
// Every object a cluster owns is named through it, so builders and the
// controller agree on names.
func Name(cluster, part string) string {
	return cluster + "-" + part
}

// FrontendHost is the frontend Service's in-cluster name:
// <cluster>-frontend.<namespace>.svc.
func FrontendHost(tc *v1alpha1.TemporalCluster) string {
	return fmt.Sprintf("%s.%s.svc", Name(tc.Name, "frontend"), tc.Namespace)
}

// Config returns the server config file for tc. It starts with
// "# enable-template", so the server renders it at startup, and it reads the
// database connection (SQL_HOST, SQL_PORT, SQL_USER, SQL_DATABASE,
// SQL_VISIBILITY_DATABASE, TEMPORAL_STORE_PASSWORD) and the pod's address
// (POD_IP) from env. It never holds a secret value. dbTLS turns on TLS, with
// host verification, to the database.
func Config(tc *v1alpha1.TemporalCluster, dbTLS bool) []byte {
	type m = map[string]any

	store := func(dbEnv string) m {
		sql := m{
			"pluginName":      "postgres12",
			"databaseName":    env(dbEnv),
			"connectAddr":     env("SQL_HOST") + ":" + env("SQL_PORT"),
			"connectProtocol": "tcp",
			"user":            env("SQL_USER"),
			"password":        env("TEMPORAL_STORE_PASSWORD"),
			"maxConns":        20,
			"maxIdleConns":    20,
			"maxConnLifetime": "1h",
		}
		if dbTLS {
			sql["tls"] = m{
				"enabled":                true,
				"caFile":                 DBTLSDir + "/ca.crt",
				"serverName":             envOr("SQL_TLS_SERVER_NAME", "SQL_HOST"),
				"enableHostVerification": true,
			}
		}
		return m{"sql": sql}
	}

	tlsFiles := func(dir string) m {
		return m{
			"certFile":          dir + "/tls.crt",
			"keyFile":           dir + "/tls.key",
			"requireClientAuth": true,
			"clientCaFiles":     []string{dir + "/ca.crt"},
		}
	}

	service := func(name string) m {
		p := ports[name]
		rpc := m{
			"grpcPort":       p.rpc,
			"membershipPort": p.membership,
			"bindOnIP":       "0.0.0.0",
		}
		if p.http != 0 {
			rpc["httpPort"] = p.http
		}
		return m{"rpc": rpc}
	}

	frontendHost := FrontendHost(tc)

	cfg := m{
		"persistence": m{
			"defaultStore":     "default",
			"visibilityStore":  "visibility",
			"numHistoryShards": tc.Spec.HistoryShards,
			"datastores": m{
				"default":    store("SQL_DATABASE"),
				"visibility": store("SQL_VISIBILITY_DATABASE"),
			},
		},
		"global": m{
			"membership": m{
				"maxJoinDuration":  "30s",
				"broadcastAddress": env("POD_IP"),
			},
			"tls": m{
				"internode": m{
					"server": tlsFiles(InternodeTLSDir),
					"client": m{
						"serverName":  Name(tc.Name, "internode"),
						"rootCaFiles": []string{InternodeTLSDir + "/ca.crt"},
					},
				},
				"frontend": m{
					"server": tlsFiles(FrontendTLSDir),
					"client": m{
						"serverName":  frontendHost,
						"rootCaFiles": []string{FrontendTLSDir + "/ca.crt"},
					},
				},
			},
			"metrics": m{
				"prometheus": m{
					"timerType":     "histogram",
					"listenAddress": fmt.Sprintf("0.0.0.0:%d", MetricsPort),
				},
			},
		},
		"services": m{
			"frontend": service("frontend"),
			"history":  service("history"),
			"matching": service("matching"),
			"worker":   service("worker"),
		},
		"clusterMetadata": m{
			"enableGlobalNamespace":    false,
			"failoverVersionIncrement": 10,
			"masterClusterName":        "active",
			"currentClusterName":       "active",
			"clusterInformation": m{
				"active": m{
					"enabled":                true,
					"initialFailoverVersion": 1,
					"rpcName":                "frontend",
					"rpcAddress":             fmt.Sprintf("127.0.0.1:%d", ports["frontend"].rpc),
				},
			},
		},
		"dcRedirectionPolicy": m{"policy": "noop"},
		"archival": m{
			"history":    m{"state": "disabled"},
			"visibility": m{"state": "disabled"},
		},
		"publicClient": m{"hostPort": fmt.Sprintf("%s:%d", frontendHost, ports["frontend"].rpc)},
		"dynamicConfigClient": m{
			"filepath":     DynamicConfigDir + "/" + DynamicConfigFile,
			"pollInterval": "10s",
		},
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		// Only strings, numbers, bools, and nested maps go in; this can't fail.
		panic(fmt.Sprintf("marshaling server config: %v", err))
	}

	return append([]byte("# enable-template\n"), out...)
}

// escape doubles each ' in a piped value, using no ' or " itself.
const escape = "replace (printf `%c` 39) (printf `%c%c` 39 39)"

// env returns the template expression that reads name from the environment,
// for use as a whole YAML string value. The YAML encoder wraps it in single
// quotes and Temporal renders the template before parsing, so the value must
// be safe inside single quotes: each ' is doubled. The expression itself
// avoids ' and " (it uses backquotes and character codes), so the encoder
// leaves it untouched. Temporal's loader provides sprig's replace.
func env(name string) string {
	return "{{ env `" + name + "` | " + escape + " }}"
}

// envOr is env(name), or env(fallback) when name is unset or empty. Like
// env, it's safe inside single quotes.
func envOr(name, fallback string) string {
	return "{{ env `" + name + "` | default (env `" + fallback + "`) | " + escape + " }}"
}
