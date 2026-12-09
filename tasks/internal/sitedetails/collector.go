package sitedetails

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// schemaVersion is the report's format version. Bump it when a change
	// would break a reader of the previous format.
	schemaVersion = 1

	// callTimeout bounds each call to the cluster's APIs on its own, so one
	// slow namespace can't use up the whole run's budget.
	callTimeout = 30 * time.Second
)

var (
	// errRepeatedToken and errTooManyPages end a listing whose server
	// won't stop paging. Their sections report them by name: neither
	// carries anything from the server.
	errRepeatedToken = errors.New("the server repeated a page token")
	errTooManyPages  = errors.New("the server returned too many pages")
)

type (
	// Collector gathers the report from a cluster's APIs. Dial builds one.
	Collector struct {
		Frontend   workflowservice.WorkflowServiceClient
		Operator   operatorservice.OperatorServiceClient
		Admin      NodeCounter // nil means not available
		Prometheus PromQuerier // nil when not configured
		Selector   string
		Window     time.Duration
		Now        func() time.Time
		Log        *slog.Logger
	}

	// NodeCounter counts the cluster's nodes per role (service name).
	NodeCounter interface {
		NodeCounts(ctx context.Context) (map[string]int, error)
	}

	// PromQuerier is the part of the Prometheus API the report uses.
	PromQuerier interface {
		Query(
			ctx context.Context,
			query string,
			ts time.Time,
			opts ...promv1.Option,
		) (model.Value, promv1.Warnings, error)
	}

	// Report is the get-site-details result. Each section that can fail on
	// its own carries an Error, one of a fixed set of messages; the cause
	// goes only to the log.
	Report struct {
		SchemaVersion       int         `json:"schemaVersion"`
		CollectedAt         time.Time   `json:"collectedAt"`
		Window              string      `json:"window"`
		Cluster             Cluster     `json:"cluster"`
		Nodes               Nodes       `json:"nodes"`
		Versions            []Version   `json:"versions"`
		Throughput          Throughput  `json:"throughput"`
		Namespaces          []Namespace `json:"namespaces"`
		NamespacesError     string      `json:"namespacesError,omitempty"`
		NamespacesTruncated int         `json:"namespacesTruncated"`
	}

	// Cluster describes the cluster the frontend belongs to. Error is only
	// ever about Clusters: without the rest, there's no report.
	Cluster struct {
		Name              string            `json:"name"`
		ID                string            `json:"id"`
		ServerVersion     string            `json:"serverVersion"`
		HistoryShardCount int32             `json:"historyShardCount"`
		PersistenceStore  string            `json:"persistenceStore"`
		VisibilityStore   string            `json:"visibilityStore"`
		SupportedClients  map[string]string `json:"supportedClients,omitempty"`
		Clusters          []RemoteCluster   `json:"clusters,omitempty"`
		Error             string            `json:"error"`
	}

	// RemoteCluster is one cluster a multi-cluster setup knows of, the local
	// one included. Its addresses are left out.
	RemoteCluster struct {
		Name               string `json:"name"`
		ConnectionEnabled  bool   `json:"connectionEnabled"`
		ReplicationEnabled bool   `json:"replicationEnabled"`
	}

	// Nodes counts the cluster's nodes per role, keyed by the role as the
	// server names it ("frontend", "history", ...). It marshals flat: each
	// role is a key next to "error".
	Nodes struct {
		Counts map[string]int
		Error  string
	}

	// Version counts the nodes running one server version. Nodes is nil
	// when unknown: without the build-info metric, the version is the
	// frontend's, and which nodes run it can't be told.
	Version struct {
		Version string `json:"version"`
		Nodes   *int   `json:"nodes"`
	}

	// Throughput is the cluster's total actions per second over the window.
	// A nil rate is unknown, which is never the same as zero.
	Throughput struct {
		Source       string   `json:"source"`
		TotalAvgAps  *float64 `json:"totalAvgAps"`
		TotalPeakAps *float64 `json:"totalPeakAps"`
		// Coverage is how much of the window the measured averages span:
		// Prometheus can hold less than the window (its retention, or a
		// server that started since). Set only when measured.
		Coverage string `json:"coverage,omitempty"`
		Error    string `json:"error"`
	}

	// Namespace describes one namespace and its load. A nil count or rate is
	// unknown, which is never the same as zero.
	Namespace struct {
		Name                   string `json:"name"`
		State                  string `json:"state"`
		Retention              string `json:"retention"`
		Archival               bool   `json:"archival"`
		Global                 bool   `json:"global"`
		CustomSearchAttributes int    `json:"customSearchAttributes"`
		OpenWorkflows          *int64 `json:"openWorkflows"`
		StartedInWindow        *int64 `json:"startedInWindow"`
		// CountedOver is what StartedInWindow (and the estimate) span when
		// the namespace's retention is shorter than the window: workflows
		// that closed before it are gone, so only the retention is counted.
		// Empty when it's the whole window.
		CountedOver string   `json:"countedOver,omitempty"`
		AvgAps      *float64 `json:"avgAps"`
		PeakAps     *float64 `json:"peakAps"`
		// ApsSource says where AvgAps came from: "prometheus" or
		// "estimate". Empty when AvgAps is unknown.
		ApsSource string `json:"apsSource,omitempty"`
		Error     string `json:"error"`

		// MeanHistoryLength is the mean event count of a sample of the
		// workflows that closed in the window, for the APS estimate. Nil
		// when unknown or the sample was empty. It isn't in the report.
		MeanHistoryLength *float64 `json:"-"`

		// span is how far back StartedInWindow and the sample reach: the
		// window, or the retention when that's shorter.
		span time.Duration
	}
)

// Collect gathers the report. It fails only when GetClusterInfo does, since
// without it the frontend isn't reachable or isn't a Temporal server, or
// when the report can't be encoded within the size limit even without
// namespaces; every other section that fails records its error and the rest
// still go out. Namespaces past the cap or the size limit are dropped, least
// busy first, and counted in NamespacesTruncated.
func (c *Collector) Collect(ctx context.Context) (*Report, error) {
	r := &Report{
		SchemaVersion: schemaVersion,
		CollectedAt:   c.Now().UTC().Truncate(time.Second),
		Window:        formatWindow(c.Window),
	}

	cluster, err := c.cluster(ctx)
	if err != nil {
		return nil, err
	}
	r.Cluster = cluster
	r.Nodes = c.nodes(ctx)
	r.Namespaces, r.NamespacesError = c.namespaces(ctx)
	r.Throughput = c.throughput(ctx, r.Namespaces)
	r.Versions = c.versions(ctx, r.Cluster.ServerVersion)

	// The throughput needs every namespace, so the cap comes last.
	r.Namespaces, r.NamespacesTruncated = finalizeNamespaces(r.Namespaces)
	if err := fitReport(r); err != nil {
		return nil, err
	}
	return r, nil
}

// MarshalJSON writes the counts and the error as one flat object, as in
// {"frontend": 3, "history": 6, "error": ""}.
func (n Nodes) MarshalJSON() ([]byte, error) {
	flat := make(map[string]any, len(n.Counts)+1)
	for role, count := range n.Counts {
		flat[role] = count
	}
	flat["error"] = n.Error
	return json.Marshal(flat)
}

// callContext returns ctx bounded by callTimeout, for one API call.
func callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, callTimeout)
}

// sectionError is the fixed message a section reports for err. The cause
// isn't in it: it can carry addresses or other details from the server, so
// it only goes to the log.
func sectionError(err error) string {
	switch {
	case errors.Is(err, errRepeatedToken):
		return errRepeatedToken.Error()
	case errors.Is(err, errTooManyPages):
		return errTooManyPages.Error()
	}

	switch status.Code(err) {
	case codes.PermissionDenied:
		return "permission denied"
	case codes.Unimplemented:
		return "not supported by this server"
	default:
		return "request failed"
	}
}

// formatWindow writes whole hours as "168h", the way the spec shows them,
// and anything else as time.Duration does.
func formatWindow(d time.Duration) string {
	if d > 0 && d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return d.String()
}
