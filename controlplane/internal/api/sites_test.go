package api_test

import (
	"context"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

// The store's rules are tested in store, and the signing rules in server and
// identity. These tests check that the control plane serves sites to account
// admins, scoped to their account, and only issues certificates for sites
// that exist.

func TestServerManagesSites(t *testing.T) {
	t.Parallel()

	client, ctx := sitesClient(t, servertest.NewEnv(t))

	created, err := client.CreateSite(ctx, sites.CreateSiteRequest_builder{Id: new("edge-1"), Description: new("Edge")}.Build())
	require.NoError(t, err)
	require.Equal(t, "edge-1", created.GetSite().GetId())
	require.Equal(t, "Edge", created.GetSite().GetDescription())
	require.True(t, created.GetSite().HasCreatedAt())
	require.True(t, created.GetSite().HasUpdatedAt())

	got, err := client.GetSite(ctx, sites.GetSiteRequest_builder{Id: new("edge-1")}.Build())
	require.NoError(t, err)
	require.Equal(t, "Edge", got.GetSite().GetDescription())

	list, err := client.ListSites(ctx, sites.ListSitesRequest_builder{}.Build())
	require.NoError(t, err)
	require.Len(t, list.GetSites(), 1)
	require.Equal(t, "edge-1", list.GetSites()[0].GetId())

	updated, err := client.UpdateSite(ctx, sites.UpdateSiteRequest_builder{Id: new("edge-1"), Description: new("Edge, us-east-1")}.Build())
	require.NoError(t, err)
	require.Equal(t, "Edge, us-east-1", updated.GetSite().GetDescription())

	deleted, err := client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
	require.NoError(t, err)
	require.Equal(t, "edge-1", deleted.GetSite().GetId())

	_, err = client.GetSite(ctx, sites.GetSiteRequest_builder{Id: new("edge-1")}.Build())
	require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
}

func TestServerShowsSiteStatus(t *testing.T) {
	t.Parallel()

	client, ctx, cfg := sitesServer(t, servertest.NewEnv(t))
	createSite(t, client, ctx, "edge-1")
	createSite(t, client, ctx, "edge-2")

	contact := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	require.NoError(t, cfg.Store.RecordSiteStatus(t.Context(), acmeAccountID, "edge-1", store.SiteStatus{
		LastContactAt:   contact,
		OperatorVersion: "v1.2.3",
		TasksEnabled:    true,
		AllowedImages:   []string{"registry.example.com/a", "registry.example.com/b"},
	}))

	t.Run("GetSite shows the recorded status", func(t *testing.T) {
		got, err := client.GetSite(ctx, sites.GetSiteRequest_builder{Id: new("edge-1")}.Build())
		require.NoError(t, err)

		site := got.GetSite()
		require.True(t, site.HasLastContactTime())
		require.True(t, contact.Equal(site.GetLastContactTime().AsTime()))
		require.Equal(t, "v1.2.3", site.GetOperatorVersion())
		require.True(t, site.GetTasksEnabled())
		require.Equal(t, []string{"registry.example.com/a", "registry.example.com/b"}, site.GetAllowedImages())
	})

	t.Run("GetSite leaves last contact unset for a site never heard from", func(t *testing.T) {
		got, err := client.GetSite(ctx, sites.GetSiteRequest_builder{Id: new("edge-2")}.Build())
		require.NoError(t, err)
		require.False(t, got.GetSite().HasLastContactTime())
		require.False(t, got.GetSite().GetTasksEnabled())
		require.Empty(t, got.GetSite().GetAllowedImages())
	})

	t.Run("ListSites shows each site's status", func(t *testing.T) {
		list, err := client.ListSites(ctx, sites.ListSitesRequest_builder{}.Build())
		require.NoError(t, err)
		require.Len(t, list.GetSites(), 2)

		require.True(t, list.GetSites()[0].HasLastContactTime())
		require.Equal(t, "v1.2.3", list.GetSites()[0].GetOperatorVersion())
		require.False(t, list.GetSites()[1].HasLastContactTime())
	})
}

func TestServerEndsTheWorkflowWhenDeletingASite(t *testing.T) {
	t.Parallel()

	t.Run("it ends the site's workflow after deleting the row", func(t *testing.T) {
		t.Parallel()

		client, ctx, cfg := sitesServer(t, servertest.NewEnv(t))
		createSite(t, client, ctx, "edge-1")

		_, err := client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
		require.NoError(t, err)

		require.Equal(t, []endCall{{accountID: acmeAccountID, siteID: "edge-1"}},
			cfg.SiteWorkflows.(*fakeSiteWorkflows).calls())
	})

	t.Run("it succeeds and removes the site when ending the workflow fails", func(t *testing.T) {
		t.Parallel()

		client, ctx, cfg := sitesServerWith(t, servertest.NewEnv(t), &fakeSiteWorkflows{err: errors.New("temporal is down")})
		createSite(t, client, ctx, "edge-1")

		_, err := client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
		require.NoError(t, err)
		require.Len(t, cfg.SiteWorkflows.(*fakeSiteWorkflows).calls(), 1)

		_, err = client.GetSite(ctx, sites.GetSiteRequest_builder{Id: new("edge-1")}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
	})

	t.Run("it doesn't end a workflow for a site that doesn't exist", func(t *testing.T) {
		t.Parallel()

		client, ctx, cfg := sitesServer(t, servertest.NewEnv(t))

		_, err := client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("nope")}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
		require.Empty(t, cfg.SiteWorkflows.(*fakeSiteWorkflows).calls())
	})
}

func TestServerNudgesTasksWhenDeletingASite(t *testing.T) {
	t.Parallel()

	newServer := func(
		t *testing.T,
		workflows *fakeTaskWorkflows,
		siteWorkflows *fakeSiteWorkflows,
	) (*tasksServer, sites.SitesServiceClient, context.Context) {
		t.Helper()

		env := servertest.NewEnv(t)
		broker := servertest.NewBroker(t)
		cfg := withIssuance(t, env, config(t, env, broker))
		cfg.TaskWorkflows = workflows
		cfg.SiteWorkflows = siteWorkflows
		addr := startServer(t, cfg)
		conn := servertest.Dial(t, addr, env.ClientTLS(nil))

		ts := &tasksServer{
			cfg:         cfg,
			broker:      broker,
			workflows:   workflows,
			admin:       taskadmin.NewTaskAdminServiceClient(conn),
			globalAdmin: servertest.TokenContext(t, broker.GlobalAdmin(t)),
		}
		return ts, sites.NewSitesServiceClient(conn), servertest.TokenContext(t, broker.AccountAdmin(t))
	}

	t.Run("it nudges each unfinished task of the site", func(t *testing.T) {
		t.Parallel()

		ts, client, ctx := newServer(t, &fakeTaskWorkflows{}, &fakeSiteWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		ts.createSite(t, acmeAccountID, "edge-2")
		first := ts.createTask(t, acmeAccountID, "edge-1")
		second := ts.createTask(t, acmeAccountID, "edge-1")
		finished := ts.createTask(t, acmeAccountID, "edge-1")
		ts.createTask(t, acmeAccountID, "edge-2")
		_, err := ts.admin.CancelTask(ts.globalAdmin, taskadmin.CancelTaskRequest_builder{
			AccountId: new(acmeAccountID), Id: new(finished.GetId()),
		}.Build())
		require.NoError(t, err)
		before := len(ts.workflows.nudgeCalls())

		_, err = client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
		require.NoError(t, err)

		require.ElementsMatch(t, []taskCall{
			{accountID: acmeAccountID, taskID: first.GetId()},
			{accountID: acmeAccountID, taskID: second.GetId()},
		}, ts.workflows.nudgeCalls()[before:])
	})

	t.Run("it succeeds when nudging fails", func(t *testing.T) {
		t.Parallel()

		ts, client, ctx := newServer(t, &fakeTaskWorkflows{nudgeErr: errors.New("temporal is down")}, &fakeSiteWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		ts.createTask(t, acmeAccountID, "edge-1")

		_, err := client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
		require.NoError(t, err)
		require.Len(t, ts.workflows.nudgeCalls(), 1)

		_, err = client.GetSite(ctx, sites.GetSiteRequest_builder{Id: new("edge-1")}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
	})

	t.Run("a slow end doesn't use up the nudges' time", func(t *testing.T) {
		t.Parallel()

		ts, client, ctx := newServer(t, &fakeTaskWorkflows{}, &fakeSiteWorkflows{block: true})
		ts.createSite(t, acmeAccountID, "edge-1")
		ts.createTask(t, acmeAccountID, "edge-1")

		_, err := client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
		require.NoError(t, err)
		require.Equal(t, []bool{true}, ts.workflows.nudgeContextsLive())
	})
}

func TestServerRejectsDuplicateSites(t *testing.T) {
	t.Parallel()

	client, ctx := sitesClient(t, servertest.NewEnv(t))
	createSite(t, client, ctx, "edge-1")

	_, err := client.CreateSite(ctx, sites.CreateSiteRequest_builder{Id: new("edge-1")}.Build())
	require.Equal(t, codes.AlreadyExists, status.Code(err), "error: %v", err)
}

func TestServerScopesSitesToTheCallersAccount(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, broker)))
	client := sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	acme := servertest.TokenContext(t, broker.AccountAdmin(t))
	createSite(t, client, acme, "edge-1")

	// A global admin is an admin of the platform account, so acmeco's site
	// isn't there for it.
	platform := servertest.TokenContext(t, broker.GlobalAdmin(t))
	csr, _ := identitytest.NewCSR(t)
	calls := map[string]func() error{
		"GetSite": func() error {
			_, err := client.GetSite(platform, sites.GetSiteRequest_builder{Id: new("edge-1")}.Build())
			return err
		},
		"UpdateSite": func() error {
			_, err := client.UpdateSite(platform, sites.UpdateSiteRequest_builder{Id: new("edge-1"), Description: new("x")}.Build())
			return err
		},
		"DeleteSite": func() error {
			_, err := client.DeleteSite(platform, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
			return err
		},
		"IssueCertificate": func() error {
			_, err := client.IssueCertificate(platform, sites.IssueCertificateRequest_builder{SiteId: new("edge-1"), Csr: csr}.Build())
			return err
		},
		"ListSiteHealthEvents": func() error {
			_, err := client.ListSiteHealthEvents(platform,
				sites.ListSiteHealthEventsRequest_builder{SiteId: new("edge-1")}.Build())
			return err
		},
	}
	for name, call := range calls {
		require.Equal(t, codes.NotFound, status.Code(call()), "%s on another account's site", name)
	}

	list, err := client.ListSites(platform, sites.ListSitesRequest_builder{}.Build())
	require.NoError(t, err)
	require.Empty(t, list.GetSites())

	got, err := client.GetSite(acme, sites.GetSiteRequest_builder{Id: new("edge-1")}.Build())
	require.NoError(t, err, "acmeco's site is untouched")
	require.Empty(t, got.GetSite().GetDescription())
}

func TestServerIssuesCertificatesOnlyForExistingSites(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	client, ctx := sitesClient(t, env)
	csr, key := identitytest.NewCSR(t)
	issue := func() (*sites.IssueCertificateResponse, error) {
		return client.IssueCertificate(ctx, sites.IssueCertificateRequest_builder{SiteId: new("edge-1"), Csr: csr}.Build())
	}

	_, err := issue()
	require.Equal(t, codes.NotFound, status.Code(err), "before the site exists: %v", err)

	createSite(t, client, ctx, "edge-1")
	resp, err := issue()
	require.NoError(t, err)

	cert := servertest.IssuedTLSCertificate(t, resp.GetCertificate().GetChain(), key)
	require.Equal(t, []string{"tmprl://accounts/acmeco", "tmprl://sites/edge-1"}, servertest.URIStrings(cert.Leaf))
	require.Equal(t, cert.Leaf.NotAfter, resp.GetCertificate().GetNotAfter().AsTime())

	// The control plane doesn't accept client certificates, so check the
	// chain is one the data plane would: client auth, through the issuing
	// CA, to the root.
	issuing, err := x509.ParseCertificate(cert.Certificate[1])
	require.NoError(t, err)
	intermediates := x509.NewCertPool()
	intermediates.AddCert(issuing)
	_, err = cert.Leaf.Verify(x509.VerifyOptions{
		Roots:         identitytest.Pool(env.Root),
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	require.NoError(t, err)

	_, err = client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
	require.NoError(t, err)
	_, err = issue()
	require.Equal(t, codes.NotFound, status.Code(err), "after the site is deleted: %v", err)
}

func TestServerRequiresAnAccountAdminForSites(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	addr := startServer(t, withIssuance(t, env, config(t, env, broker)))
	client := sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	user := servertest.TokenContext(t, broker.AccountUser(t))
	csr, _ := identitytest.NewCSR(t)

	calls := map[string]func() error{
		"CreateSite": func() error {
			_, err := client.CreateSite(user, sites.CreateSiteRequest_builder{Id: new("edge-1")}.Build())
			return err
		},
		"GetSite": func() error {
			_, err := client.GetSite(user, sites.GetSiteRequest_builder{Id: new("edge-1")}.Build())
			return err
		},
		"ListSites": func() error {
			_, err := client.ListSites(user, sites.ListSitesRequest_builder{}.Build())
			return err
		},
		"ListSiteHealthEvents": func() error {
			_, err := client.ListSiteHealthEvents(user, sites.ListSiteHealthEventsRequest_builder{SiteId: new("edge-1")}.Build())
			return err
		},
		"UpdateSite": func() error {
			_, err := client.UpdateSite(user, sites.UpdateSiteRequest_builder{Id: new("edge-1"), Description: new("x")}.Build())
			return err
		},
		"DeleteSite": func() error {
			_, err := client.DeleteSite(user, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
			return err
		},
		"IssueCertificate": func() error {
			_, err := client.IssueCertificate(user, sites.IssueCertificateRequest_builder{SiteId: new("edge-1"), Csr: csr}.Build())
			return err
		},
	}
	for name, call := range calls {
		err := call()
		require.Equal(t, codes.PermissionDenied, status.Code(err), "%s: %v", name, err)
	}
}

func TestServerRefusesIssuanceForDeniedSites(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := withIssuance(t, env, config(t, env, broker))
	cfg.DenylistFile = writeFile(t, "denied.txt", "site acmeco/ci\n")
	addr := startServer(t, cfg)

	client := sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, broker.AccountAdmin(t))
	createSite(t, client, ctx, "ci")
	createSite(t, client, ctx, "other")
	csr, _ := identitytest.NewCSR(t)

	_, err := client.IssueCertificate(ctx, sites.IssueCertificateRequest_builder{SiteId: new("ci"), Csr: csr}.Build())
	require.Equal(t, codes.PermissionDenied, status.Code(err), "denied site: %v", err)

	_, err = client.IssueCertificate(ctx, sites.IssueCertificateRequest_builder{SiteId: new("other"), Csr: csr}.Build())
	require.NoError(t, err, "another site in the same account")
}

func TestServerReloadsTheDenylistForIssuance(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := withIssuance(t, env, config(t, env, broker))
	cfg.DenylistFile = writeFile(t, "denied.txt", "")
	cfg.TrustReloadInterval = 20 * time.Millisecond
	addr := startServer(t, cfg)

	client := sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, broker.AccountAdmin(t))
	createSite(t, client, ctx, "ci")
	issue := func() error {
		csr, _ := identitytest.NewCSR(t)
		_, err := client.IssueCertificate(ctx, sites.IssueCertificateRequest_builder{SiteId: new("ci"), Csr: csr}.Build())
		return err
	}
	require.NoError(t, issue())

	require.NoError(t, os.WriteFile(cfg.DenylistFile, []byte("account acmeco\n"), 0o600))
	require.Eventually(t, func() bool {
		return status.Code(issue()) == codes.PermissionDenied
	}, 2*time.Second, 20*time.Millisecond)
}

func TestServerRejectsInvalidCSRs(t *testing.T) {
	t.Parallel()

	client, ctx := sitesClient(t, servertest.NewEnv(t))
	createSite(t, client, ctx, "ci")

	_, err := client.IssueCertificate(ctx, sites.IssueCertificateRequest_builder{SiteId: new("ci"), Csr: []byte("not a csr")}.Build())
	require.Equal(t, codes.InvalidArgument, status.Code(err), "error: %v", err)
}

func TestServerWithoutIssuingCADoesNotServeSites(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	addr := startServer(t, config(t, env, broker)) // no issuing CA

	_, err := sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))).
		ListSites(servertest.TokenContext(t, broker.AccountAdmin(t)), sites.ListSitesRequest_builder{}.Build())

	require.Equal(t, codes.Unimplemented, status.Code(err), "error: %v", err)
}

// sitesClient starts a control plane with an issuing CA and returns a sites
// client and a context authenticated as an acmeco account admin.
func sitesClient(t *testing.T, env *servertest.Env) (sites.SitesServiceClient, context.Context) {
	t.Helper()

	client, ctx, _ := sitesServer(t, env)
	return client, ctx
}

// sitesServer is sitesClient that also returns the server's config, for its
// store and its recording fake SiteWorkflows.
func sitesServer(t *testing.T, env *servertest.Env) (sites.SitesServiceClient, context.Context, api.Config) {
	t.Helper()

	return sitesServerWith(t, env, &fakeSiteWorkflows{})
}

// sitesServerWith is sitesServer using workflows as the SiteWorkflows.
func sitesServerWith(
	t *testing.T,
	env *servertest.Env,
	workflows *fakeSiteWorkflows,
) (sites.SitesServiceClient, context.Context, api.Config) {
	t.Helper()

	broker := servertest.NewBroker(t)
	cfg := withIssuance(t, env, config(t, env, broker))
	cfg.SiteWorkflows = workflows
	addr := startServer(t, cfg)

	return sites.NewSitesServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))),
		servertest.TokenContext(t, broker.AccountAdmin(t)), cfg
}

type (
	// endCall is one call to fakeSiteWorkflows.End.
	endCall struct{ accountID, siteID string }

	// fakeSiteWorkflows records End calls and returns err from each.
	fakeSiteWorkflows struct {
		err error

		// block makes End wait for its context to end and return its
		// error, like a Temporal that doesn't answer.
		block bool

		mu    sync.Mutex
		ended []endCall
	}
)

// End records the call and returns f's error, or, with block, waits for
// ctx to end and returns its error.
func (f *fakeSiteWorkflows) End(ctx context.Context, accountID, siteID, _ string) error {
	f.mu.Lock()
	f.ended = append(f.ended, endCall{accountID, siteID})
	f.mu.Unlock()

	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}

	return f.err
}

// calls returns the End calls so far.
func (f *fakeSiteWorkflows) calls() []endCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]endCall(nil), f.ended...)
}

// createSite creates a site with the given ID, failing the test if it can't.
func createSite(t *testing.T, client sites.SitesServiceClient, ctx context.Context, id string) {
	t.Helper()

	_, err := client.CreateSite(ctx, sites.CreateSiteRequest_builder{Id: new(id)}.Build())
	require.NoError(t, err)
}

// writeFile writes contents to name in a fresh temp dir and returns its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

func TestServerShowsSiteHealth(t *testing.T) {
	t.Parallel()

	client, ctx, cfg := sitesServer(t, servertest.NewEnv(t))
	for _, id := range []string{"fresh", "quiet", "unmonitored"} {
		createSite(t, client, ctx, id)
	}

	now := time.Now().UTC().Truncate(time.Second)
	checks := []sitehealth.Check{
		{Name: "frontend", State: sitehealth.Healthy, Reason: "frontend is answering"},
		{Name: "persistence", State: sitehealth.Degraded, Reason: "persistence is slow"},
	}
	require.NoError(t, cfg.Store.RecordSiteStatus(t.Context(), acmeAccountID, "fresh",
		store.SiteStatus{LastContactAt: now, HealthAt: now, Health: checks}))
	require.NoError(t, cfg.Store.RecordSiteStatus(t.Context(), acmeAccountID, "quiet",
		store.SiteStatus{LastContactAt: now.Add(-10 * time.Minute), HealthAt: now.Add(-10 * time.Minute), Health: checks}))
	require.NoError(t, cfg.Store.RecordSiteStatus(t.Context(), acmeAccountID, "unmonitored",
		store.SiteStatus{LastContactAt: now, HealthAt: now}))

	get := func(t *testing.T, id string) *sites.Site {
		t.Helper()
		got, err := client.GetSite(ctx, sites.GetSiteRequest_builder{Id: new(id)}.Build())
		require.NoError(t, err)
		return got.GetSite()
	}

	t.Run("a site with health shows it", func(t *testing.T) {
		h := get(t, "fresh").GetHealth()
		require.Equal(t, sites.HealthState_HEALTH_STATE_DEGRADED, h.GetState())
		require.Len(t, h.GetChecks(), 2)
		require.Equal(t, "frontend", h.GetChecks()[0].GetName())
		require.Equal(t, sites.HealthState_HEALTH_STATE_HEALTHY, h.GetChecks()[0].GetState())
		require.Equal(t, "frontend is answering", h.GetChecks()[0].GetReason())
		require.True(t, now.Equal(h.GetChangedTime().AsTime()))
	})

	t.Run("a site last heard from over three minutes ago reads as no contact", func(t *testing.T) {
		h := get(t, "quiet").GetHealth()
		require.Equal(t, sites.HealthState_HEALTH_STATE_UNKNOWN, h.GetState())
		require.Len(t, h.GetChecks(), 1)
		require.Equal(t, sitehealth.MonitorCheck, h.GetChecks()[0].GetName())
		require.Equal(t, "no contact", h.GetChecks()[0].GetReason())
		require.True(t, now.Add(-7*time.Minute).Equal(h.GetChangedTime().AsTime()),
			"the health changed when contact was lost, three minutes after the last heartbeat; got %v",
			h.GetChangedTime().AsTime())
	})

	t.Run("a site without health has none", func(t *testing.T) {
		require.False(t, get(t, "unmonitored").HasHealth())
	})

	t.Run("ListSites shows health too", func(t *testing.T) {
		list, err := client.ListSites(ctx, sites.ListSitesRequest_builder{}.Build())
		require.NoError(t, err)
		byID := map[string]*sites.Site{}
		for _, s := range list.GetSites() {
			byID[s.GetId()] = s
		}
		require.Equal(t, sites.HealthState_HEALTH_STATE_DEGRADED, byID["fresh"].GetHealth().GetState())
		require.False(t, byID["unmonitored"].HasHealth())
	})
}

func TestServerListsSiteHealthEvents(t *testing.T) {
	t.Parallel()

	client, ctx, cfg := sitesServer(t, servertest.NewEnv(t))
	createSite(t, client, ctx, "edge-1")

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	states := []sitehealth.State{sitehealth.Healthy, sitehealth.Degraded, sitehealth.Unhealthy}
	for i, st := range states {
		at := t0.Add(time.Duration(i) * time.Minute)
		require.NoError(t, cfg.Store.RecordSiteStatus(t.Context(), acmeAccountID, "edge-1", store.SiteStatus{
			LastContactAt: at, HealthAt: at, Health: []sitehealth.Check{{Name: "frontend", State: st}},
		}))
	}

	t.Run("events page newest first", func(t *testing.T) {
		var got []sites.HealthState
		token := ""
		for range 3 {
			resp, err := client.ListSiteHealthEvents(ctx, sites.ListSiteHealthEventsRequest_builder{
				SiteId: new("edge-1"), PageSize: new(int32(2)), PageToken: new(token),
			}.Build())
			require.NoError(t, err)
			for _, e := range resp.GetEvents() {
				got = append(got, e.GetState())
			}
			token = resp.GetNextPageToken()
			if token == "" {
				break
			}
		}
		require.Equal(t, []sites.HealthState{sites.HealthState_HEALTH_STATE_UNHEALTHY,
			sites.HealthState_HEALTH_STATE_DEGRADED, sites.HealthState_HEALTH_STATE_HEALTHY}, got)
	})

	t.Run("an unknown site is NotFound", func(t *testing.T) {
		_, err := client.ListSiteHealthEvents(ctx, sites.ListSiteHealthEventsRequest_builder{SiteId: new("nope")}.Build())
		require.Equal(t, codes.NotFound, status.Code(err))
	})

	t.Run("a bad page token is InvalidArgument", func(t *testing.T) {
		_, err := client.ListSiteHealthEvents(ctx, sites.ListSiteHealthEventsRequest_builder{
			SiteId: new("edge-1"), PageToken: new("not-a-token"),
		}.Build())
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.Contains(t, status.Convert(err).Message(), "invalid page token")
	})

	// Last: it deletes the site the other subtests read.
	t.Run("a deleted site is NotFound", func(t *testing.T) {
		_, err := client.DeleteSite(ctx, sites.DeleteSiteRequest_builder{Id: new("edge-1")}.Build())
		require.NoError(t, err)

		_, err = client.ListSiteHealthEvents(ctx, sites.ListSiteHealthEventsRequest_builder{SiteId: new("edge-1")}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
	})
}

func TestSiteHealthStatesCoverEveryState(t *testing.T) {
	t.Parallel()

	seen := map[sites.HealthState]bool{}
	for _, s := range sitehealth.States() {
		v, ok := api.SiteHealthStates[s]
		require.True(t, ok, "no wire state for %s", s)
		require.NotEqual(t, sites.HealthState_HEALTH_STATE_UNSPECIFIED, v)
		require.Equal(t, "HEALTH_STATE_"+string(s), v.String())
		require.False(t, seen[v], "%s maps to a state already used", s)
		seen[v] = true
	}
}
