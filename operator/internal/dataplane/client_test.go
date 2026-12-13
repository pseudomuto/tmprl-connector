package dataplane_test

import (
	"context"
	"crypto/tls"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
	statusv1 "github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	taskreportsv1 "github.com/pseudomuto/tmprl-connector/dataplane/api/taskreports/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
)

type (
	// heartbeatCall is one call the fake status service saw.
	heartbeatCall struct {
		accountID, siteID, version string
		serial                     string
		tasksEnabled               bool
		allowedImages              []string
		health                     *statusv1.SiteHealth
	}

	// fakeStatus records heartbeats with the caller's verified identity.
	fakeStatus struct {
		statusv1.UnimplementedStatusServiceServer

		mu    sync.Mutex
		calls []heartbeatCall

		// hang makes Heartbeat block until the call is canceled.
		hang bool

		// response is what Heartbeat answers with; nil answers empty.
		response *statusv1.HeartbeatResponse
	}

	// fakeTaskReports records reports and answers each with err.
	fakeTaskReports struct {
		taskreportsv1.UnimplementedTaskReportsServiceServer

		mu      sync.Mutex
		reports []*taskreportsv1.ReportRequest
		serials []string
		err     error

		// hang makes Report block until the call is canceled.
		hang bool
	}

	// fakeCertificates renews through the real signer, as the data plane does.
	fakeCertificates struct {
		certificates.UnimplementedCertificatesServiceServer

		signer *server.CertificateSigner
	}

	// testServer is a data plane stand-in with the real trust stack.
	testServer struct {
		addr    string
		env     *servertest.Env
		status  *fakeStatus
		reports *fakeTaskReports
	}
)

func TestClientHeartbeats(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	client := newClient(t, srv)
	creds := siteCredentials(t, srv.env, "acme", "1")

	heartbeat(t, client, "acme", creds, "v1.2.3", dataplane.HeartbeatTasks{})

	calls := srv.status.heartbeats()
	require.Len(t, calls, 1)
	require.Equal(t, "acmeco", calls[0].accountID)
	require.Equal(t, "acme", calls[0].siteID)
	require.Equal(t, "v1.2.3", calls[0].version)
}

func TestClientRenews(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	client := newClient(t, srv)
	creds := siteCredentials(t, srv.env, "acme", "1")

	renewed, err := client.Renew(t.Context(), "acme", creds)
	require.NoError(t, err)
	require.Equal(t, "acmeco", renewed.AccountID)
	require.Equal(t, "acme", renewed.SiteID)
	require.NotEqual(t, creds.KeyPEM, renewed.KeyPEM, "renewal uses a new key")
	require.NotEqual(t, creds.Certificate.Leaf.SerialNumber, renewed.Certificate.Leaf.SerialNumber)
	require.Empty(t, renewed.Version)

	heartbeat(t, client, "acme", renewed, "v1", dataplane.HeartbeatTasks{})
	calls := srv.status.heartbeats()
	require.Equal(t, renewed.Certificate.Leaf.SerialNumber.Text(16), calls[len(calls)-1].serial)
}

func TestClientReconnectsWhenCredentialsChange(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	client := newClient(t, srv)
	first := siteCredentials(t, srv.env, "acme", "1")
	second := siteCredentials(t, srv.env, "acme", "2")

	heartbeat(t, client, "acme", first, "v1", dataplane.HeartbeatTasks{})
	heartbeat(t, client, "acme", second, "v1", dataplane.HeartbeatTasks{})

	calls := srv.status.heartbeats()
	require.Len(t, calls, 2)
	require.Equal(t, first.Certificate.Leaf.SerialNumber.Text(16), calls[0].serial)
	require.Equal(t, second.Certificate.Leaf.SerialNumber.Text(16), calls[1].serial)
}

func TestClientTimesOutHungCalls(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	srv.status.hang = true
	client := newClient(t, srv)
	client.CallTimeout = 200 * time.Millisecond

	start := time.Now()
	_, err := client.Heartbeat(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"), "v1", dataplane.HeartbeatTasks{}, nil)

	require.Equal(t, codes.DeadlineExceeded, status.Code(err), "error: %v", err)
	require.Less(t, time.Since(start), 5*time.Second)
}

func TestClientReturnsRejections(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "site acmeco/acme\n")
	client := newClient(t, srv)

	_, err := client.Heartbeat(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"), "v1", dataplane.HeartbeatTasks{}, nil)

	// The data plane checks the denylist at the TLS handshake, so a denied
	// site never gets as far as an RPC: the call fails as Unavailable.
	require.Equal(t, codes.Unavailable, status.Code(err), "error: %v", err)
}

func TestClientHeartbeatsTasks(t *testing.T) {
	t.Parallel()

	taskID := "0b0a4e3e-5d37-4c0a-9a6e-0d5f3c1f7a11"
	otherID := "7c2f5d1e-1c64-4b1b-8d1e-5a3a9f0b2c22"

	t.Run("the request carries the flag and the allowed images", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)
		creds := siteCredentials(t, srv.env, "acme", "1")

		images := []string{
			"busybox@sha256:" + strings.Repeat("a", 64),
			"ghcr.io/acme/job@sha256:" + strings.Repeat("b", 64),
		}
		heartbeat(t, client, "acme", creds, "v1", dataplane.HeartbeatTasks{Enabled: true, AllowedImages: images})

		calls := srv.status.heartbeats()
		require.Len(t, calls, 1)
		require.True(t, calls[0].tasksEnabled)
		require.Equal(t, images, calls[0].allowedImages)
	})

	t.Run("a disabled request sends no flag and no images", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)

		heartbeat(t, client, "acme", siteCredentials(t, srv.env, "acme", "1"), "v1", dataplane.HeartbeatTasks{})

		calls := srv.status.heartbeats()
		require.Len(t, calls, 1)
		require.False(t, calls[0].tasksEnabled)
		require.Empty(t, calls[0].allowedImages)
	})

	t.Run("deliveries and cancellations map across", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		srv.status.response = statusv1.HeartbeatResponse_builder{
			Tasks: []*statusv1.DeliveredTask{
				statusv1.DeliveredTask_builder{
					Id:       new(taskID),
					Kind:     new("noop"),
					Manifest: []byte("{\"a\": 1}\n"),
					Permissions: []*statusv1.Permission{
						statusv1.Permission_builder{
							Verb: new("get"), Group: new(""), Resource: new("configmaps"),
							Name: new("cfg"),
						}.Build(),
						statusv1.Permission_builder{
							Verb: new("list"), Group: new("apps"), Resource: new("deployments"),
						}.Build(),
					},
					Retention:      durationpb.New(2 * time.Hour),
					TemporalAccess: new(true),
				}.Build(),
				statusv1.DeliveredTask_builder{Id: new(otherID), Kind: new("other")}.Build(),
			},
			CancelTaskIds: []string{"c1", "c2"},
		}.Build()
		client := newClient(t, srv)

		res := heartbeat(t, client, "acme", siteCredentials(t, srv.env, "acme", "1"), "v1",
			dataplane.HeartbeatTasks{Enabled: true})

		two := 2 * time.Hour
		require.Equal(t, []dataplane.Delivery{
			{
				ID:       taskID,
				Kind:     "noop",
				Manifest: []byte("{\"a\": 1}\n"),
				Permissions: []dataplane.Permission{
					{Verb: "get", Resource: "configmaps", Name: "cfg"},
					{Verb: "list", Group: "apps", Resource: "deployments"},
				},
				Retention:      &two,
				TemporalAccess: true,
			},
			{ID: otherID, Kind: "other"},
		}, res.Tasks)
		require.Nil(t, res.Tasks[1].Retention, "an unset retention is nil")
		require.Equal(t, []string{"c1", "c2"}, res.Cancel)
	})

	t.Run("an empty response has no deliveries", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)

		res := heartbeat(t, client, "acme", siteCredentials(t, srv.env, "acme", "1"), "v1", dataplane.HeartbeatTasks{})

		require.Empty(t, res.Tasks)
		require.Empty(t, res.Cancel)
	})
}

func TestClientReports(t *testing.T) {
	t.Parallel()

	taskID := "0b0a4e3e-5d37-4c0a-9a6e-0d5f3c1f7a11"

	t.Run("each state maps to its enum", func(t *testing.T) {
		t.Parallel()

		want := map[string]taskreportsv1.ReportState{
			"ACCEPTED":  taskreportsv1.ReportState_REPORT_STATE_ACCEPTED,
			"RUNNING":   taskreportsv1.ReportState_REPORT_STATE_RUNNING,
			"SUCCEEDED": taskreportsv1.ReportState_REPORT_STATE_SUCCEEDED,
			"FAILED":    taskreportsv1.ReportState_REPORT_STATE_FAILED,
			"CANCELLED": taskreportsv1.ReportState_REPORT_STATE_CANCELLED,
		}

		for state, enum := range want {
			t.Run(state, func(t *testing.T) {
				t.Parallel()

				srv := startServer(t, "")
				client := newClient(t, srv)

				err := client.Report(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"),
					dataplane.Report{TaskID: taskID, State: taskstate.State(state), Reason: "because"})
				require.NoError(t, err)

				got := srv.reports.only(t)
				require.Equal(t, taskID, got.GetTaskId())
				require.Equal(t, enum, got.GetState())
				require.Equal(t, "because", got.GetReason())
				require.Empty(t, got.GetResult())
			})
		}
	})

	t.Run("every reportable state is sent", func(t *testing.T) {
		t.Parallel()

		for _, s := range taskstate.All() {
			t.Run(string(s), func(t *testing.T) {
				t.Parallel()

				srv := startServer(t, "")
				client := newClient(t, srv)

				_, verr := taskstate.Report{State: s}.Validate()
				err := client.Report(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"),
					dataplane.Report{TaskID: taskID, State: s})
				if verr != nil {
					require.ErrorContains(t, err, "unknown state")
					require.Empty(t, srv.reports.seen())
					return
				}

				require.NoError(t, err)
				require.NotEqual(t, taskreportsv1.ReportState_REPORT_STATE_UNSPECIFIED, srv.reports.only(t).GetState())
			})
		}
	})

	t.Run("a result is sent as is", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)

		err := client.Report(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"),
			dataplane.Report{TaskID: taskID, State: "SUCCEEDED", Result: []byte(`{"ok":true}`)})
		require.NoError(t, err)

		require.Equal(t, []byte(`{"ok":true}`), srv.reports.only(t).GetResult())
	})

	t.Run("an unknown state is an error and nothing is sent", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)

		err := client.Report(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"),
			dataplane.Report{TaskID: taskID, State: "PAUSED"})

		require.ErrorContains(t, err, "PAUSED")
		require.NotErrorIs(t, err, dataplane.ErrTaskGone)
		require.Empty(t, srv.reports.seen())
	})

	for name, tc := range map[string]struct {
		err  error
		gone bool
	}{
		"a FailedPrecondition answer is ErrTaskGone": {status.Error(codes.FailedPrecondition, "finished"), true},
		"a NotFound answer is ErrTaskGone":           {status.Error(codes.NotFound, "no such task"), true},
		"an Unavailable answer is not ErrTaskGone":   {status.Error(codes.Unavailable, "down"), false},
		"a ResourceExhausted answer is not ErrTaskGone, so the report is retried": {
			status.Error(codes.ResourceExhausted, "too many requests, slow down"), false,
		},
		"an InvalidArgument answer is not ErrTaskGone": {
			status.Error(codes.InvalidArgument, "bad"), false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := startServer(t, "")
			srv.reports.err = tc.err
			client := newClient(t, srv)

			err := client.Report(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"),
				dataplane.Report{TaskID: taskID, State: "RUNNING"})

			require.Error(t, err)
			require.Equal(t, tc.gone, errors.Is(err, dataplane.ErrTaskGone), "error: %v", err)
			if !tc.gone {
				require.Equal(t, status.Code(tc.err), status.Code(err), "error: %v", err)
			}
		})
	}
}

func TestClientReportUsesTheGivenSitesCredentials(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	client := newClient(t, srv)
	acme := siteCredentials(t, srv.env, "acme", "1")
	other := siteCredentials(t, srv.env, "other", "1")
	require.NotEqual(t, acme.Certificate.Leaf.SerialNumber, other.Certificate.Leaf.SerialNumber)

	taskID := "0b0a4e3e-5d37-4c0a-9a6e-0d5f3c1f7a11"
	require.NoError(t, client.Report(t.Context(), "acme", acme, dataplane.Report{TaskID: taskID, State: "RUNNING"}))
	require.NoError(t, client.Report(t.Context(), "other", other, dataplane.Report{TaskID: taskID, State: "RUNNING"}))
	require.NoError(t, client.Report(t.Context(), "acme", acme, dataplane.Report{TaskID: taskID, State: "SUCCEEDED"}))

	srv.reports.mu.Lock()
	defer srv.reports.mu.Unlock()
	require.Equal(t, []string{
		acme.Certificate.Leaf.SerialNumber.Text(16),
		other.Certificate.Leaf.SerialNumber.Text(16),
		acme.Certificate.Leaf.SerialNumber.Text(16),
	}, srv.reports.serials)
}

func TestClientTimesOutHungReports(t *testing.T) {
	t.Parallel()

	srv := startServer(t, "")
	srv.reports.hang = true
	client := newClient(t, srv)
	client.CallTimeout = 200 * time.Millisecond

	start := time.Now()
	err := client.Report(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"),
		dataplane.Report{TaskID: "0b0a4e3e-5d37-4c0a-9a6e-0d5f3c1f7a11", State: "RUNNING"})

	require.Equal(t, codes.DeadlineExceeded, status.Code(err), "error: %v", err)
	require.NotErrorIs(t, err, dataplane.ErrTaskGone)
	require.Less(t, time.Since(start), 5*time.Second)
}

func (f *fakeStatus) Heartbeat(ctx context.Context, r *statusv1.HeartbeatRequest) (*statusv1.HeartbeatResponse, error) {
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	t, _ := identity.TenantFromContext(ctx)

	var serial string
	if p, ok := peer.FromContext(ctx); ok {
		if info, ok := p.AuthInfo.(credentials.TLSInfo); ok && len(info.State.PeerCertificates) > 0 {
			serial = info.State.PeerCertificates[0].SerialNumber.Text(16)
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, heartbeatCall{
		accountID: t.AccountID,
		siteID:    t.Principal.Name,
		version:   r.GetOperatorVersion(),
		serial:    serial,

		tasksEnabled:  r.GetTasksEnabled(),
		allowedImages: r.GetAllowedImages(),
		health:        r.GetHealth(),
	})

	if f.response != nil {
		return f.response, nil
	}
	return statusv1.HeartbeatResponse_builder{}.Build(), nil
}

func (f *fakeStatus) heartbeats() []heartbeatCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]heartbeatCall(nil), f.calls...)
}

func (f *fakeTaskReports) Report(ctx context.Context, r *taskreportsv1.ReportRequest) (*taskreportsv1.ReportResponse, error) {
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	var serial string
	if p, ok := peer.FromContext(ctx); ok {
		if info, ok := p.AuthInfo.(credentials.TLSInfo); ok && len(info.State.PeerCertificates) > 0 {
			serial = info.State.PeerCertificates[0].SerialNumber.Text(16)
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.reports = append(f.reports, r)
	f.serials = append(f.serials, serial)
	if f.err != nil {
		return nil, f.err
	}
	return taskreportsv1.ReportResponse_builder{}.Build(), nil
}

func (f *fakeTaskReports) seen() []*taskreportsv1.ReportRequest {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]*taskreportsv1.ReportRequest(nil), f.reports...)
}

// only returns the one report the service saw.
func (f *fakeTaskReports) only(t *testing.T) *taskreportsv1.ReportRequest {
	t.Helper()

	seen := f.seen()
	require.Len(t, seen, 1)
	return seen[0]
}

func (f *fakeCertificates) Renew(ctx context.Context, r *certificates.RenewRequest) (*certificates.RenewResponse, error) {
	t, _ := identity.TenantFromContext(ctx)
	issued, err := f.signer.Sign(ctx, t.Principal.Name, r.GetCsr())
	if err != nil {
		return nil, err
	}

	return certificates.RenewResponse_builder{
		Certificate: certificates.Certificate_builder{Chain: issued.ChainPEM}.Build(),
	}.Build(), nil
}

// heartbeat sends a heartbeat that must succeed.
func heartbeat(t *testing.T, c *dataplane.Client, site string, creds *dataplane.Credentials, version string,
	tasks dataplane.HeartbeatTasks) *dataplane.HeartbeatResult {
	t.Helper()

	res, err := c.Heartbeat(t.Context(), site, creds, version, tasks, nil)
	require.NoError(t, err)
	return res
}

// startServer runs a data plane stand-in: mTLS against env's root, the
// denylist in denied, and the fake services.
func startServer(t *testing.T, denied string) *testServer {
	t.Helper()

	env := servertest.NewEnv(t)
	denyFile := filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(denyFile, []byte(denied), 0o600))

	trust, err := identity.NewTrustStore(env.RootFile, denyFile, logr.Discard())
	require.NoError(t, err)

	certFile, keyFile := env.IssuingCAFiles(t)
	issuer, err := server.NewCertificateIssuer(certFile, keyFile, time.Hour)
	require.NoError(t, err)

	fs := &fakeStatus{}
	fr := &fakeTaskReports{}
	srv, err := server.New(env.Config(t), server.Plane{
		ClientAuth:    tls.RequireAndVerifyClientCert,
		Trust:         trust,
		Authenticator: identity.NewSiteAuthenticator(nil, logr.Discard()),
		Policy:        server.Policy{Tenant: identity.RequireSite},
		Register: func(r grpc.ServiceRegistrar) {
			statusv1.RegisterStatusServiceServer(r, fs)
			taskreportsv1.RegisterTaskReportsServiceServer(r, fr)
			certificates.RegisterCertificatesServiceServer(r, &fakeCertificates{
				signer: server.NewCertificateSigner(issuer, trust, logr.Discard()),
			})
		},
		Background: []func(context.Context) error{issuer.Start},
	})
	require.NoError(t, err)

	return &testServer{addr: servertest.Start(t, srv), env: env, status: fs, reports: fr}
}

// newClient returns a client for srv that trusts its root.
func newClient(t *testing.T, srv *testServer) *dataplane.Client {
	t.Helper()

	c := dataplane.NewClient(srv.addr, identitytest.Pool(srv.env.Root))
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	return c
}

// siteCredentials issues a certificate for site in acmeco from env's issuing
// CA and parses it as a Secret at version would hold it.
func siteCredentials(t *testing.T, env *servertest.Env, site, version string) *dataplane.Credentials {
	t.Helper()

	certPEM, keyPEM := identitytest.KeyPairPEM(t, env.Issuing.IssueSite(t, "acmeco", site))
	creds, err := dataplane.ParseCredentials(certPEM, keyPEM, version)
	require.NoError(t, err)
	return creds
}

func TestClientHeartbeatsHealth(t *testing.T) {
	t.Parallel()

	t.Run("health is sent with mapped states and its age", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)
		_, err := client.Heartbeat(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"), "v1",
			dataplane.HeartbeatTasks{}, &dataplane.HeartbeatHealth{Age: 20 * time.Second, Checks: []sitehealth.Check{
				{Name: "frontend", State: sitehealth.Healthy, Reason: "frontend is answering"},
				{Name: "persistence", State: sitehealth.Degraded, Reason: "persistence is slow"},
				{Name: "shards", State: sitehealth.Unhealthy, Reason: "every shard moved recently"},
				{Name: "backlog", State: sitehealth.Unknown, Reason: "no metrics for this cluster"},
			}})
		require.NoError(t, err)

		calls := srv.status.heartbeats()
		require.Len(t, calls, 1)
		h := calls[0].health
		require.NotNil(t, h)
		require.Equal(t, 20*time.Second, h.GetAge().AsDuration())
		var got []string
		for _, c := range h.GetChecks() {
			got = append(got, c.GetName()+"="+c.GetState().String()+"="+c.GetReason())
		}
		require.Equal(t, []string{
			"frontend=HEALTH_STATE_HEALTHY=frontend is answering",
			"persistence=HEALTH_STATE_DEGRADED=persistence is slow",
			"shards=HEALTH_STATE_UNHEALTHY=every shard moved recently",
			"backlog=HEALTH_STATE_UNKNOWN=no metrics for this cluster",
		}, got)
	})

	t.Run("nil health sends no health field", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)
		heartbeat(t, client, "acme", siteCredentials(t, srv.env, "acme", "1"), "v1", dataplane.HeartbeatTasks{})

		calls := srv.status.heartbeats()
		require.Len(t, calls, 1)
		require.Nil(t, calls[0].health)
	})

	t.Run("a state the client can't map is refused before anything is sent", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)
		_, err := client.Heartbeat(t.Context(), "acme", siteCredentials(t, srv.env, "acme", "1"), "v1",
			dataplane.HeartbeatTasks{}, &dataplane.HeartbeatHealth{Checks: []sitehealth.Check{
				{Name: "frontend", State: "OK"},
			}})
		// Refused by the client itself, not the data plane's validation.
		require.ErrorContains(t, err, "can't send site health")
		_, isStatus := status.FromError(err)
		require.False(t, isStatus, "the data plane shouldn't have been called: %v", err)
		require.Empty(t, srv.status.heartbeats())
	})

	t.Run("every sitehealth state maps to a wire state", func(t *testing.T) {
		t.Parallel()

		srv := startServer(t, "")
		client := newClient(t, srv)
		creds := siteCredentials(t, srv.env, "acme", "1")
		for _, state := range sitehealth.States() {
			_, err := client.Heartbeat(t.Context(), "acme", creds, "v1", dataplane.HeartbeatTasks{},
				&dataplane.HeartbeatHealth{Checks: []sitehealth.Check{{Name: "frontend", State: state}}})
			require.NoError(t, err, state)
		}

		seen := map[statusv1.HealthState]bool{}
		for _, c := range srv.status.heartbeats() {
			seen[c.health.GetChecks()[0].GetState()] = true
		}
		require.Len(t, seen, len(sitehealth.States()))
		require.False(t, seen[statusv1.HealthState_HEALTH_STATE_UNSPECIFIED])
	})
}
