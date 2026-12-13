package dataplane

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
	statusv1 "github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/api/taskreports/v1"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
)

// DefaultCallTimeout is how long a call to the data plane may take.
const DefaultCallTimeout = 10 * time.Second

var (
	// ErrTaskGone is returned (wrapped) by Report when the data plane doesn't
	// accept the report for good: the task is unknown, or the control plane
	// already finished it. Retrying can't help, so callers stop reporting.
	ErrTaskGone = errors.New("the control plane already finished the task")

	// reportStates maps Report.State to the data plane's enum.
	reportStates = map[taskstate.State]taskreports.ReportState{
		taskstate.Accepted:  taskreports.ReportState_REPORT_STATE_ACCEPTED,
		taskstate.Running:   taskreports.ReportState_REPORT_STATE_RUNNING,
		taskstate.Succeeded: taskreports.ReportState_REPORT_STATE_SUCCEEDED,
		taskstate.Failed:    taskreports.ReportState_REPORT_STATE_FAILED,
		taskstate.Cancelled: taskreports.ReportState_REPORT_STATE_CANCELLED,
	}

	// healthStates maps sitehealth's states to the data plane's enum; a test
	// pins it to sitehealth.States().
	healthStates = map[sitehealth.State]statusv1.HealthState{
		sitehealth.Unknown:   statusv1.HealthState_HEALTH_STATE_UNKNOWN,
		sitehealth.Healthy:   statusv1.HealthState_HEALTH_STATE_HEALTHY,
		sitehealth.Degraded:  statusv1.HealthState_HEALTH_STATE_DEGRADED,
		sitehealth.Unhealthy: statusv1.HealthState_HEALTH_STATE_UNHEALTHY,
	}
)

type (
	// Client calls the data plane on behalf of sites. It keeps one
	// connection per site, presenting that site's certificate, and replaces
	// it when the site's credentials change. It's safe for concurrent use.
	Client struct {
		// CallTimeout bounds each call to the data plane, so one that accepts
		// a connection but never answers can't stall the caller. NewClient
		// sets it to DefaultCallTimeout.
		CallTimeout time.Duration

		addr    string
		rootCAs *x509.CertPool

		mu    sync.Mutex
		conns map[string]siteConn
	}

	// HeartbeatHealth is the site health a heartbeat relays: the monitor's
	// checks and how long ago it observed them, measured here, so clock skew
	// with the platform doesn't matter.
	HeartbeatHealth struct {
		Age    time.Duration
		Checks []sitehealth.Check
	}

	// HeartbeatTasks is what a Site tells the data plane about its tasks.
	HeartbeatTasks struct {
		// Enabled is whether the Site runs tasks.
		Enabled bool

		// AllowedImages are the images the Site's tasks may run.
		AllowedImages []string
	}

	// Delivery is a task the data plane wants a site to run.
	Delivery struct {
		ID, Kind string

		// Manifest is the task's manifest, exactly as the control plane
		// stored it.
		Manifest []byte

		// Permissions are what the task needs to be able to do.
		Permissions []Permission

		// Retention overrides how long to keep the task after it finishes;
		// nil means the site's default applies.
		Retention *time.Duration

		// TemporalAccess says the task asked for the site's Temporal
		// connection details. It only asks: the Site decides which
		// containers get them.
		TemporalAccess bool
	}

	// Permission is one thing a task needs to be allowed to do.
	Permission struct{ Verb, Group, Resource, Name string }

	// HeartbeatResult is what the data plane answers a heartbeat with.
	HeartbeatResult struct {
		// Tasks are tasks to run. Deliveries repeat until the task is
		// reported, so the same task can arrive more than once.
		Tasks []Delivery

		// Cancel holds the IDs of tasks to cancel.
		Cancel []string
	}

	// Report is a task's state, for Client.Report.
	Report struct {
		TaskID string

		// State must be a reportable state (see taskstate.Report.Validate).
		State taskstate.State

		// Reason says why the task is in State, such as why it failed.
		Reason string

		// Result is a JSON object, allowed only with SUCCEEDED or FAILED.
		// Nil means none.
		Result []byte
	}

	// siteConn is a site's connection and the credentials it presents.
	siteConn struct {
		conn    *grpc.ClientConn
		version string
		serial  string
	}
)

// NewClient returns a client for the data plane at addr (host:port). The
// server's certificate must chain to rootCAs, or to the system roots when
// rootCAs is nil.
func NewClient(addr string, rootCAs *x509.CertPool) *Client {
	return &Client{CallTimeout: DefaultCallTimeout, addr: addr, rootCAs: rootCAs, conns: make(map[string]siteConn)}
}

// Close closes every connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	var errs []error
	for site, sc := range c.conns {
		errs = append(errs, sc.conn.Close())
		delete(c.conns, site)
	}

	return errors.Join(errs...)
}

// Heartbeat reports that site's operator is alive, presenting creds, and
// tells the data plane about the site's tasks. It returns the tasks to run and
// cancel. The error is the data plane's gRPC status error.
func (c *Client) Heartbeat(ctx context.Context, site string, creds *Credentials, operatorVersion string,
	tasks HeartbeatTasks, health *HeartbeatHealth) (*HeartbeatResult, error) {
	wireHealth, err := health.proto()
	if err != nil {
		return nil, err
	}

	conn, err := c.conn(site, creds)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, c.CallTimeout)
	defer cancel()

	resp, err := statusv1.NewStatusServiceClient(conn).Heartbeat(ctx, statusv1.HeartbeatRequest_builder{
		OperatorVersion: &operatorVersion,
		TasksEnabled:    &tasks.Enabled,
		AllowedImages:   tasks.AllowedImages,
		Health:          wireHealth,
	}.Build())
	if err != nil {
		return nil, err
	}

	result := &HeartbeatResult{Cancel: resp.GetCancelTaskIds()}
	for _, t := range resp.GetTasks() {
		d := Delivery{ID: t.GetId(), Kind: t.GetKind(), Manifest: t.GetManifest(), TemporalAccess: t.GetTemporalAccess()}
		for _, p := range t.GetPermissions() {
			d.Permissions = append(d.Permissions, Permission{
				Verb: p.GetVerb(), Group: p.GetGroup(), Resource: p.GetResource(), Name: p.GetName(),
			})
		}
		if t.HasRetention() {
			retention := t.GetRetention().AsDuration()
			d.Retention = &retention
		}
		result.Tasks = append(result.Tasks, d)
	}

	return result, nil
}

// Report tells the data plane a task's state, presenting creds. It returns
// ErrTaskGone (wrapped) when the data plane answers NotFound or
// FailedPrecondition, and the data plane's gRPC status error otherwise. An
// unknown r.State is an error and nothing is sent.
func (c *Client) Report(ctx context.Context, site string, creds *Credentials, r Report) error {
	state, ok := reportStates[r.State]
	if !ok {
		return fmt.Errorf("reporting task %s: unknown state %q", r.TaskID, r.State)
	}

	conn, err := c.conn(site, creds)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, c.CallTimeout)
	defer cancel()

	_, err = taskreports.NewTaskReportsServiceClient(conn).Report(ctx, taskreports.ReportRequest_builder{
		TaskId: &r.TaskID,
		State:  &state,
		Reason: &r.Reason,
		Result: r.Result,
	}.Build())
	switch status.Code(err) {
	case codes.OK:
		return nil
	case codes.NotFound, codes.FailedPrecondition:
		return fmt.Errorf("reporting task %s as %s: %w (%s)", r.TaskID, r.State, ErrTaskGone, err)
	default:
		return err
	}
}

// Renew gets a new certificate for site with a new P-256 key, presenting
// creds, and returns the new credentials. The data plane keeps the identity;
// only the key and validity change.
func (c *Client) Renew(ctx context.Context, site string, creds *Credentials) (*Credentials, error) {
	conn, err := c.conn(site, creds)
	if err != nil {
		return nil, err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating a key: %w", err)
	}

	csrDER, err := x509.CreateCertificateRequest(rand.Reader,
		&x509.CertificateRequest{Subject: pkix.Name{CommonName: creds.SiteID}}, key)
	if err != nil {
		return nil, fmt.Errorf("creating a CSR: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, c.CallTimeout)
	defer cancel()

	resp, err := certificates.NewCertificatesServiceClient(conn).Renew(ctx, certificates.RenewRequest_builder{
		Csr: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}),
	}.Build())
	if err != nil {
		return nil, err
	}

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encoding the new key: %w", err)
	}

	renewed, err := ParseCredentials(resp.GetCertificate().GetChain(),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), "")
	if err != nil {
		return nil, fmt.Errorf("reading the renewed certificate: %w", err)
	}

	return renewed, nil
}

// conn returns site's connection, replacing it if creds differ from the ones
// it presents.
func (c *Client) conn(site string, creds *Credentials) (*grpc.ClientConn, error) {
	serial := creds.Certificate.Leaf.SerialNumber.Text(16)

	c.mu.Lock()
	defer c.mu.Unlock()

	if sc, ok := c.conns[site]; ok {
		if sc.version == creds.Version && sc.serial == serial {
			return sc.conn, nil
		}
		_ = sc.conn.Close()
		delete(c.conns, site)
	}

	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      c.rootCAs,
		Certificates: []tls.Certificate{creds.Certificate},
	}
	conn, err := grpc.NewClient(c.addr, grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)))
	if err != nil {
		return nil, fmt.Errorf("connecting to the data plane at %s: %w", c.addr, err)
	}

	c.conns[site] = siteConn{conn: conn, version: creds.Version, serial: serial}
	return conn, nil
}

// proto is h on the wire, or nil (no health) when h is nil. A state with no
// wire form is an error rather than UNSPECIFIED, which the data plane would
// refuse along with the whole heartbeat.
func (h *HeartbeatHealth) proto() (*statusv1.SiteHealth, error) {
	if h == nil {
		return nil, nil
	}
	checks := make([]*statusv1.SiteHealth_Check, 0, len(h.Checks))
	for _, c := range h.Checks {
		state, ok := healthStates[c.State]
		if !ok {
			return nil, fmt.Errorf("can't send site health: check %q has an unknown state %q", c.Name, c.State)
		}
		checks = append(checks, statusv1.SiteHealth_Check_builder{
			Name:   &c.Name,
			State:  state.Enum(),
			Reason: &c.Reason,
		}.Build())
	}
	return statusv1.SiteHealth_builder{Age: durationpb.New(h.Age), Checks: checks}.Build(), nil
}
