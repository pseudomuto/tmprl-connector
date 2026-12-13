package ctl_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	accountsv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	callerv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/caller/v1"
	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	identityadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	siteadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/siteadmin/v1"
	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	taskadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/authhttp"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/auth"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

const (
	// harnessAccount is the account of the harness's current context.
	harnessAccount = "k3x9q"

	// harnessIDToken is the (opaque) ID token stored in that context.
	harnessIDToken = "stored-id-token"

	// harnessIssuer is the issuer the harness's discovery document names.
	harnessIssuer = "https://issuer.example.com/auth"
)

type (
	// harness is a ctl command wired to fake control plane services over
	// TLS, with a config file whose current context, harnessAccount, holds a
	// token that expires in an hour. Its contexts have no refresh token and
	// name an issuer that can't be reached, so a test that adds a refresh
	// token and then expires its ID token makes the session try to refresh
	// it and hit the network. Later tasks' tests reuse it: set a
	// fake's canned response (Respond) or error (Fail), call run, then
	// read what the fake saw (Requests).
	harness struct {
		// ConfigPath is the config file run passes as --config.
		ConfigPath string
		// CAFile holds the certificate of the gRPC server (and of the
		// discovery server), as stored in the context.
		CAFile string
		// GRPCAddress is the fake services' host:port.
		GRPCAddress string
		// DiscoveryURL is a TLS server answering the discovery document
		// with harnessIssuer and GRPCAddress; its certificate is in CAFile.
		DiscoveryURL string
		// Stdin is what the command reads as standard input.
		Stdin *bytes.Buffer
		// Interactive is Env.Interactive for run.
		Interactive bool
		// Login is the Loginer run passes in Env.
		Login *fakeLoginer
		// Sites, Identity, AdminIdentity, Accounts, and Caller are the fake
		// services.
		// Caller's WhoAmI answers a member of harnessAccount until told
		// otherwise.
		Sites    *fakeSites
		Identity *fakeIdentity
		Accounts *fakeAccounts
		Caller   *fakeCaller

		AdminIdentity *fakeAdminIdentity
		// TaskAdmin is the fake TaskAdminService.
		TaskAdmin *fakeTaskAdmin
		// SiteAdmin is the fake SiteAdminService.
		SiteAdmin *fakeSiteAdmin
		// Tasks is the fake TasksService.
		Tasks *fakeTasks

		t *testing.T

		mu   sync.Mutex
		auth []string
	}

	// call is the canned behavior and recorded requests of one RPC.
	call[Req, Resp proto.Message] struct {
		mu       sync.Mutex
		requests []Req
		resp     Resp
		err      error
		fn       func(Req) (Resp, error)
		set      bool
	}

	// fakeSites is a SitesService that records requests and returns
	// what each RPC was told to (UNIMPLEMENTED until told).
	fakeSites struct {
		sitesv1.UnimplementedSitesServiceServer

		Create *call[*sitesv1.CreateSiteRequest, *sitesv1.CreateSiteResponse]
		Get    *call[*sitesv1.GetSiteRequest, *sitesv1.GetSiteResponse]
		List   *call[*sitesv1.ListSitesRequest, *sitesv1.ListSitesResponse]
		Update *call[*sitesv1.UpdateSiteRequest, *sitesv1.UpdateSiteResponse]
		Delete *call[*sitesv1.DeleteSiteRequest, *sitesv1.DeleteSiteResponse]
		Issue  *call[*sitesv1.IssueCertificateRequest, *sitesv1.IssueCertificateResponse]
		Events *call[*sitesv1.ListSiteHealthEventsRequest, *sitesv1.ListSiteHealthEventsResponse]
	}

	// fakeIdentity is an IdentityService, like fakeSites.
	fakeIdentity struct {
		identityv1.UnimplementedIdentityServiceServer

		Create *call[*identityv1.CreateProviderRequest, *identityv1.CreateProviderResponse]
		Get    *call[*identityv1.GetProviderRequest, *identityv1.GetProviderResponse]
		List   *call[*identityv1.ListProvidersRequest, *identityv1.ListProvidersResponse]
		Update *call[*identityv1.UpdateProviderRequest, *identityv1.UpdateProviderResponse]
		Delete *call[*identityv1.DeleteProviderRequest, *identityv1.DeleteProviderResponse]
	}

	// fakeAdminIdentity is an IdentityAdminService, like fakeSites.
	fakeAdminIdentity struct {
		Create *call[*identityadminv1.CreateProviderRequest, *identityadminv1.CreateProviderResponse]
		Get    *call[*identityadminv1.GetProviderRequest, *identityadminv1.GetProviderResponse]
		List   *call[*identityadminv1.ListProvidersRequest, *identityadminv1.ListProvidersResponse]
		Update *call[*identityadminv1.UpdateProviderRequest, *identityadminv1.UpdateProviderResponse]
		Delete *call[*identityadminv1.DeleteProviderRequest, *identityadminv1.DeleteProviderResponse]
	}

	// fakeTaskAdmin is a TaskAdminService, like fakeAdminIdentity.
	fakeTaskAdmin struct {
		Create *call[*taskadminv1.CreateTaskRequest, *taskadminv1.CreateTaskResponse]
		Get    *call[*taskadminv1.GetTaskRequest, *taskadminv1.GetTaskResponse]
		List   *call[*taskadminv1.ListTasksRequest, *taskadminv1.ListTasksResponse]
		Cancel *call[*taskadminv1.CancelTaskRequest, *taskadminv1.CancelTaskResponse]
		Kinds  *call[*taskadminv1.ListTaskKindsRequest, *taskadminv1.ListTaskKindsResponse]
	}

	// fakeSiteAdmin is a SiteAdminService, like fakeAdminIdentity.
	fakeSiteAdmin struct {
		List   *call[*siteadminv1.ListSitesRequest, *siteadminv1.ListSitesResponse]
		Get    *call[*siteadminv1.GetSiteRequest, *siteadminv1.GetSiteResponse]
		Events *call[*siteadminv1.ListSiteHealthEventsRequest, *siteadminv1.ListSiteHealthEventsResponse]
		Health *call[*siteadminv1.ListSiteHealthRequest, *siteadminv1.ListSiteHealthResponse]
	}

	// siteAdminServer serves a fakeSiteAdmin, so the RPCs (ListSites, ...)
	// don't need to share the fields' names.
	siteAdminServer struct {
		siteadminv1.UnimplementedSiteAdminServiceServer

		f *fakeSiteAdmin
	}

	// fakeTasks is a TasksService, like fakeSites.
	fakeTasks struct {
		tasksv1.UnimplementedTasksServiceServer

		Get  *call[*tasksv1.GetTaskRequest, *tasksv1.GetTaskResponse]
		List *call[*tasksv1.ListTasksRequest, *tasksv1.ListTasksResponse]
	}

	// taskAdminServer serves a fakeTaskAdmin, so the RPCs (CreateTask, ...)
	// don't need to share the fields' names.
	taskAdminServer struct {
		taskadminv1.UnimplementedTaskAdminServiceServer

		f *fakeTaskAdmin
	}

	// adminIdentityServer serves a fakeAdminIdentity, so the RPCs
	// (CreateProvider, ...) don't need to share the fields' names.
	adminIdentityServer struct {
		identityadminv1.UnimplementedIdentityAdminServiceServer

		f *fakeAdminIdentity
	}

	// fakeAccounts is an AccountsService, like fakeSites.
	fakeAccounts struct {
		Create   *call[*accountsv1.CreateRequest, *accountsv1.CreateResponse]
		Get      *call[*accountsv1.GetRequest, *accountsv1.GetResponse]
		List     *call[*accountsv1.ListRequest, *accountsv1.ListResponse]
		Update   *call[*accountsv1.UpdateRequest, *accountsv1.UpdateResponse]
		Delete   *call[*accountsv1.DeleteRequest, *accountsv1.DeleteResponse]
		Undelete *call[*accountsv1.UndeleteRequest, *accountsv1.UndeleteResponse]
	}

	// accountsServer serves a fakeAccounts. It's separate because the RPCs
	// are named like the fields (Create, Get, ...).
	accountsServer struct {
		accountsv1.UnimplementedAccountsServiceServer

		f *fakeAccounts
	}

	// fakeCaller is a CallerService, like fakeSites.
	fakeCaller struct {
		callerv1.UnimplementedCallerServiceServer

		Who *call[*callerv1.WhoAmIRequest, *callerv1.WhoAmIResponse]
	}

	// fakeLoginer is an auth.Loginer returning a fixed token (or error).
	fakeLoginer struct {
		Token config.Token
		Err   error

		mu     sync.Mutex
		params []auth.LoginParams
	}
)

// newHarness starts the fake services and writes the config file.
func newHarness(t *testing.T) *harness {
	t.Helper()

	root := identitytest.NewRoot(t, "ctl test root")
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.pem")
	identitytest.WriteCAs(t, caFile, root)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	h := &harness{
		CAFile:      caFile,
		GRPCAddress: lis.Addr().String(),
		Stdin:       &bytes.Buffer{},
		Login:       &fakeLoginer{},
		Sites: &fakeSites{
			Create: &call[*sitesv1.CreateSiteRequest, *sitesv1.CreateSiteResponse]{},
			Get:    &call[*sitesv1.GetSiteRequest, *sitesv1.GetSiteResponse]{},
			List:   &call[*sitesv1.ListSitesRequest, *sitesv1.ListSitesResponse]{},
			Update: &call[*sitesv1.UpdateSiteRequest, *sitesv1.UpdateSiteResponse]{},
			Delete: &call[*sitesv1.DeleteSiteRequest, *sitesv1.DeleteSiteResponse]{},
			Issue:  &call[*sitesv1.IssueCertificateRequest, *sitesv1.IssueCertificateResponse]{},
			Events: &call[*sitesv1.ListSiteHealthEventsRequest, *sitesv1.ListSiteHealthEventsResponse]{},
		},
		Identity: &fakeIdentity{
			Create: &call[*identityv1.CreateProviderRequest, *identityv1.CreateProviderResponse]{},
			Get:    &call[*identityv1.GetProviderRequest, *identityv1.GetProviderResponse]{},
			List:   &call[*identityv1.ListProvidersRequest, *identityv1.ListProvidersResponse]{},
			Update: &call[*identityv1.UpdateProviderRequest, *identityv1.UpdateProviderResponse]{},
			Delete: &call[*identityv1.DeleteProviderRequest, *identityv1.DeleteProviderResponse]{},
		},
		AdminIdentity: &fakeAdminIdentity{
			Create: &call[*identityadminv1.CreateProviderRequest, *identityadminv1.CreateProviderResponse]{},
			Get:    &call[*identityadminv1.GetProviderRequest, *identityadminv1.GetProviderResponse]{},
			List:   &call[*identityadminv1.ListProvidersRequest, *identityadminv1.ListProvidersResponse]{},
			Update: &call[*identityadminv1.UpdateProviderRequest, *identityadminv1.UpdateProviderResponse]{},
			Delete: &call[*identityadminv1.DeleteProviderRequest, *identityadminv1.DeleteProviderResponse]{},
		},
		TaskAdmin: &fakeTaskAdmin{
			Create: &call[*taskadminv1.CreateTaskRequest, *taskadminv1.CreateTaskResponse]{},
			Get:    &call[*taskadminv1.GetTaskRequest, *taskadminv1.GetTaskResponse]{},
			List:   &call[*taskadminv1.ListTasksRequest, *taskadminv1.ListTasksResponse]{},
			Cancel: &call[*taskadminv1.CancelTaskRequest, *taskadminv1.CancelTaskResponse]{},
			Kinds:  &call[*taskadminv1.ListTaskKindsRequest, *taskadminv1.ListTaskKindsResponse]{},
		},
		SiteAdmin: &fakeSiteAdmin{
			List:   &call[*siteadminv1.ListSitesRequest, *siteadminv1.ListSitesResponse]{},
			Get:    &call[*siteadminv1.GetSiteRequest, *siteadminv1.GetSiteResponse]{},
			Events: &call[*siteadminv1.ListSiteHealthEventsRequest, *siteadminv1.ListSiteHealthEventsResponse]{},
			Health: &call[*siteadminv1.ListSiteHealthRequest, *siteadminv1.ListSiteHealthResponse]{},
		},
		Tasks: &fakeTasks{
			Get:  &call[*tasksv1.GetTaskRequest, *tasksv1.GetTaskResponse]{},
			List: &call[*tasksv1.ListTasksRequest, *tasksv1.ListTasksResponse]{},
		},
		Accounts: &fakeAccounts{
			Create:   &call[*accountsv1.CreateRequest, *accountsv1.CreateResponse]{},
			Get:      &call[*accountsv1.GetRequest, *accountsv1.GetResponse]{},
			List:     &call[*accountsv1.ListRequest, *accountsv1.ListResponse]{},
			Update:   &call[*accountsv1.UpdateRequest, *accountsv1.UpdateResponse]{},
			Delete:   &call[*accountsv1.DeleteRequest, *accountsv1.DeleteResponse]{},
			Undelete: &call[*accountsv1.UndeleteRequest, *accountsv1.UndeleteResponse]{},
		},
		Caller: &fakeCaller{
			Who: &call[*callerv1.WhoAmIRequest, *callerv1.WhoAmIResponse]{},
		},
		t:          t,
		ConfigPath: filepath.Join(dir, "config", "ctl.yaml"),
	}

	srv := grpc.NewServer(
		grpc.Creds(credentials.NewServerTLSFromCert(new(root.IssueServer(t)))),
		grpc.UnaryInterceptor(func(
			ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler,
		) (any, error) {
			md, _ := metadata.FromIncomingContext(ctx)
			h.mu.Lock()
			h.auth = append(h.auth, md.Get("authorization")...)
			h.mu.Unlock()
			return next(ctx, req)
		}),
	)
	sitesv1.RegisterSitesServiceServer(srv, h.Sites)
	identityv1.RegisterIdentityServiceServer(srv, h.Identity)
	identityadminv1.RegisterIdentityAdminServiceServer(srv, adminIdentityServer{f: h.AdminIdentity})
	taskadminv1.RegisterTaskAdminServiceServer(srv, taskAdminServer{f: h.TaskAdmin})
	siteadminv1.RegisterSiteAdminServiceServer(srv, siteAdminServer{f: h.SiteAdmin})
	tasksv1.RegisterTasksServiceServer(srv, h.Tasks)
	accountsv1.RegisterAccountsServiceServer(srv, accountsServer{f: h.Accounts})
	callerv1.RegisterCallerServiceServer(srv, h.Caller)
	h.Caller.Who.Respond(callerv1.WhoAmIResponse_builder{
		AccountId: new(harnessAccount),
		Roles:     []callerv1.Role{callerv1.Role_ROLE_MEMBER},
	}.Build())
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	disco := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != authhttp.DiscoveryPath {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(authhttp.Discovery{Issuer: harnessIssuer, GRPCAddress: h.GRPCAddress})
	}))
	t.Cleanup(disco.Close)
	h.DiscoveryURL = disco.URL
	h.CAFile = appendCA(t, caFile, disco)

	require.NoError(t, config.Update(h.ConfigPath, func(f *config.File) error {
		f.Put(h.context(harnessAccount, time.Now().Add(time.Hour)))
		f.CurrentContext = harnessAccount
		return nil
	}))

	return h
}

// run runs ctl with args (after the global --config) and returns what it
// wrote to standard output and standard error.
func (h *harness) run(args ...string) (stdout, stderr string, err error) {
	h.t.Helper()

	var out, errOut bytes.Buffer
	cmd := ctl.NewCommand(h.envWith(&out, &errOut))

	err = cmd.Run(h.t.Context(), append([]string{"ctl"}, args...))
	return out.String(), errOut.String(), err
}

// env returns the Env run uses, with discarded output.
func (h *harness) env() ctl.Env {
	return h.envWith(io.Discard, io.Discard)
}

func (h *harness) envWith(stdout, stderr io.Writer) ctl.Env {
	return ctl.Env{
		Stdin:       h.Stdin,
		Stdout:      stdout,
		Stderr:      stderr,
		ConfigPath:  h.ConfigPath,
		Interactive: h.Interactive,
		Login:       h.Login,
	}
}

// Authorizations returns the authorization metadata the fake services
// received, in order.
func (h *harness) Authorizations() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]string(nil), h.auth...)
}

// config loads the config file.
func (h *harness) config() *config.File {
	h.t.Helper()

	f, err := config.Load(h.ConfigPath)
	require.NoError(h.t, err)
	return f
}

// context returns a context for account against the fake services, with an
// ID token expiring at expiry.
func (h *harness) context(account string, expiry time.Time) config.Context {
	return config.Context{
		Name:        account,
		URL:         h.DiscoveryURL,
		Account:     account,
		GRPCAddress: h.GRPCAddress,
		Issuer:      harnessIssuer,
		CAFile:      h.CAFile,
		Token:       config.Token{IDToken: harnessIDToken, Expiry: expiry},
	}
}

// Respond makes the RPC return resp.
func (c *call[Req, Resp]) Respond(resp Resp) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.resp, c.err, c.fn, c.set = resp, nil, nil, true
}

// RespondWith makes the RPC return what fn computes from the request, for
// responses that depend on it (such as a certificate for a CSR's key).
func (c *call[Req, Resp]) RespondWith(fn func(Req) (Resp, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.fn, c.err, c.set = fn, nil, true
}

// Fail makes the RPC return a gRPC error.
func (c *call[Req, Resp]) Fail(code codes.Code, msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.err, c.fn, c.set = status.Error(code, msg), nil, true
}

// Requests returns the requests the RPC received, in order.
func (c *call[Req, Resp]) Requests() []Req {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]Req(nil), c.requests...)
}

func (c *call[Req, Resp]) serve(req Req) (Resp, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.requests = append(c.requests, req)
	if !c.set {
		var zero Resp
		return zero, status.Error(codes.Unimplemented, "the fake has no response for this RPC")
	}
	if c.fn != nil {
		return c.fn(req)
	}
	return c.resp, c.err
}

func (f *fakeSites) CreateSite(_ context.Context, r *sitesv1.CreateSiteRequest) (*sitesv1.CreateSiteResponse, error) {
	return f.Create.serve(r)
}

func (f *fakeSites) GetSite(_ context.Context, r *sitesv1.GetSiteRequest) (*sitesv1.GetSiteResponse, error) {
	return f.Get.serve(r)
}

func (f *fakeSites) ListSiteHealthEvents(
	_ context.Context,
	r *sitesv1.ListSiteHealthEventsRequest,
) (*sitesv1.ListSiteHealthEventsResponse, error) {
	return f.Events.serve(r)
}

func (f *fakeSites) ListSites(_ context.Context, r *sitesv1.ListSitesRequest) (*sitesv1.ListSitesResponse, error) {
	return f.List.serve(r)
}

func (f *fakeSites) UpdateSite(_ context.Context, r *sitesv1.UpdateSiteRequest) (*sitesv1.UpdateSiteResponse, error) {
	return f.Update.serve(r)
}

func (f *fakeSites) DeleteSite(_ context.Context, r *sitesv1.DeleteSiteRequest) (*sitesv1.DeleteSiteResponse, error) {
	return f.Delete.serve(r)
}

func (f *fakeSites) IssueCertificate(
	_ context.Context, r *sitesv1.IssueCertificateRequest,
) (*sitesv1.IssueCertificateResponse, error) {
	return f.Issue.serve(r)
}

func (f *fakeIdentity) CreateProvider(
	_ context.Context, r *identityv1.CreateProviderRequest,
) (*identityv1.CreateProviderResponse, error) {
	return f.Create.serve(r)
}

func (f *fakeIdentity) GetProvider(
	_ context.Context, r *identityv1.GetProviderRequest,
) (*identityv1.GetProviderResponse, error) {
	return f.Get.serve(r)
}

func (f *fakeIdentity) ListProviders(
	_ context.Context, r *identityv1.ListProvidersRequest,
) (*identityv1.ListProvidersResponse, error) {
	return f.List.serve(r)
}

func (f *fakeIdentity) UpdateProvider(
	_ context.Context, r *identityv1.UpdateProviderRequest,
) (*identityv1.UpdateProviderResponse, error) {
	return f.Update.serve(r)
}

func (f *fakeIdentity) DeleteProvider(
	_ context.Context, r *identityv1.DeleteProviderRequest,
) (*identityv1.DeleteProviderResponse, error) {
	return f.Delete.serve(r)
}

func (a adminIdentityServer) CreateProvider(
	_ context.Context, r *identityadminv1.CreateProviderRequest,
) (*identityadminv1.CreateProviderResponse, error) {
	return a.f.Create.serve(r)
}

func (a adminIdentityServer) GetProvider(
	_ context.Context, r *identityadminv1.GetProviderRequest,
) (*identityadminv1.GetProviderResponse, error) {
	return a.f.Get.serve(r)
}

func (a adminIdentityServer) ListProviders(
	_ context.Context, r *identityadminv1.ListProvidersRequest,
) (*identityadminv1.ListProvidersResponse, error) {
	return a.f.List.serve(r)
}

func (a adminIdentityServer) UpdateProvider(
	_ context.Context, r *identityadminv1.UpdateProviderRequest,
) (*identityadminv1.UpdateProviderResponse, error) {
	return a.f.Update.serve(r)
}

func (a adminIdentityServer) DeleteProvider(
	_ context.Context, r *identityadminv1.DeleteProviderRequest,
) (*identityadminv1.DeleteProviderResponse, error) {
	return a.f.Delete.serve(r)
}

func (f *fakeTasks) GetTask(_ context.Context, r *tasksv1.GetTaskRequest) (*tasksv1.GetTaskResponse, error) {
	return f.Get.serve(r)
}

func (f *fakeTasks) ListTasks(_ context.Context, r *tasksv1.ListTasksRequest) (*tasksv1.ListTasksResponse, error) {
	return f.List.serve(r)
}

func (a taskAdminServer) CreateTask(
	_ context.Context, r *taskadminv1.CreateTaskRequest,
) (*taskadminv1.CreateTaskResponse, error) {
	return a.f.Create.serve(r)
}

func (a taskAdminServer) GetTask(
	_ context.Context, r *taskadminv1.GetTaskRequest,
) (*taskadminv1.GetTaskResponse, error) {
	return a.f.Get.serve(r)
}

func (a taskAdminServer) ListTasks(
	_ context.Context, r *taskadminv1.ListTasksRequest,
) (*taskadminv1.ListTasksResponse, error) {
	return a.f.List.serve(r)
}

func (a taskAdminServer) CancelTask(
	_ context.Context, r *taskadminv1.CancelTaskRequest,
) (*taskadminv1.CancelTaskResponse, error) {
	return a.f.Cancel.serve(r)
}

func (a taskAdminServer) ListTaskKinds(
	_ context.Context, r *taskadminv1.ListTaskKindsRequest,
) (*taskadminv1.ListTaskKindsResponse, error) {
	return a.f.Kinds.serve(r)
}

func (a siteAdminServer) ListSites(
	_ context.Context,
	r *siteadminv1.ListSitesRequest,
) (*siteadminv1.ListSitesResponse, error) {
	return a.f.List.serve(r)
}

func (a siteAdminServer) GetSite(_ context.Context, r *siteadminv1.GetSiteRequest) (*siteadminv1.GetSiteResponse, error) {
	return a.f.Get.serve(r)
}

func (a siteAdminServer) ListSiteHealthEvents(
	_ context.Context,
	r *siteadminv1.ListSiteHealthEventsRequest,
) (*siteadminv1.ListSiteHealthEventsResponse, error) {
	return a.f.Events.serve(r)
}

func (a siteAdminServer) ListSiteHealth(
	_ context.Context,
	r *siteadminv1.ListSiteHealthRequest,
) (*siteadminv1.ListSiteHealthResponse, error) {
	return a.f.Health.serve(r)
}

func (a accountsServer) Create(_ context.Context, r *accountsv1.CreateRequest) (*accountsv1.CreateResponse, error) {
	return a.f.Create.serve(r)
}

func (a accountsServer) Get(_ context.Context, r *accountsv1.GetRequest) (*accountsv1.GetResponse, error) {
	return a.f.Get.serve(r)
}

func (a accountsServer) List(_ context.Context, r *accountsv1.ListRequest) (*accountsv1.ListResponse, error) {
	return a.f.List.serve(r)
}

func (a accountsServer) Update(_ context.Context, r *accountsv1.UpdateRequest) (*accountsv1.UpdateResponse, error) {
	return a.f.Update.serve(r)
}

func (a accountsServer) Delete(_ context.Context, r *accountsv1.DeleteRequest) (*accountsv1.DeleteResponse, error) {
	return a.f.Delete.serve(r)
}

func (a accountsServer) Undelete(
	_ context.Context, r *accountsv1.UndeleteRequest,
) (*accountsv1.UndeleteResponse, error) {
	return a.f.Undelete.serve(r)
}

func (f *fakeCaller) WhoAmI(_ context.Context, r *callerv1.WhoAmIRequest) (*callerv1.WhoAmIResponse, error) {
	return f.Who.serve(r)
}

// Login records p and returns the fixed token.
func (l *fakeLoginer) Login(_ context.Context, p auth.LoginParams) (config.Token, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.params = append(l.params, p)
	return l.Token, l.Err
}

// Calls returns the parameters of every Login call.
func (l *fakeLoginer) Calls() []auth.LoginParams {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]auth.LoginParams(nil), l.params...)
}

// appendCA adds srv's certificate to the PEM bundle at path and returns path.
func appendCA(t *testing.T, path string, srv *httptest.Server) string {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	data = append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})...)
	require.NoError(t, os.WriteFile(path, data, 0o600))

	return path
}

func TestConn(t *testing.T) {
	t.Parallel()

	expire := func(t *testing.T, h *harness) {
		t.Helper()
		require.NoError(t, config.Update(h.ConfigPath, func(f *config.File) error {
			c, err := f.Get(harnessAccount)
			c.Token = config.Token{}
			return err
		}))
	}

	t.Run("an expired login surfaces as a LoginRequiredError, not a gRPC error", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		expire(t, h)
		h.Sites.List.Respond(sitesv1.ListSitesResponse_builder{}.Build())

		conn, _, err := ctl.ConnForTest(t.Context(), h.env())
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })

		_, err = sitesv1.NewSitesServiceClient(conn).ListSites(t.Context(), sitesv1.ListSitesRequest_builder{}.Build())
		var loginErr *auth.LoginRequiredError
		require.ErrorAs(t, err, &loginErr)
		require.Equal(t, harnessAccount, loginErr.Account)
		require.Empty(t, h.Sites.List.Requests())
	})

	t.Run("an invalid request fails validation before any login", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		expire(t, h)
		h.Interactive = true

		conn, _, err := ctl.ConnForTest(t.Context(), h.env())
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })

		_, err = sitesv1.NewSitesServiceClient(conn).GetSite(t.Context(), sitesv1.GetSiteRequest_builder{}.Build())
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.Empty(t, h.Login.Calls())
		require.Empty(t, h.Sites.Get.Requests())
	})
}

func TestHarness(t *testing.T) {
	t.Parallel()

	t.Run("the fake services answer over TLS with the stored token", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.List.Respond(sitesv1.ListSitesResponse_builder{}.Build())

		session := &auth.Session{ConfigPath: h.ConfigPath, Context: harnessAccount}
		conn, err := client.Dial(h.GRPCAddress, h.CAFile, session.Credentials())
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })

		_, err = sitesv1.NewSitesServiceClient(conn).ListSites(t.Context(), sitesv1.ListSitesRequest_builder{}.Build())
		require.NoError(t, err)
		require.Len(t, h.Sites.List.Requests(), 1)
		require.Equal(t, []string{"Bearer " + harnessIDToken}, h.Authorizations())

		_, err = identityv1.NewIdentityServiceClient(conn).
			ListProviders(t.Context(), identityv1.ListProvidersRequest_builder{}.Build())
		require.Equal(t, codes.Unimplemented, status.Code(err))
	})
}
