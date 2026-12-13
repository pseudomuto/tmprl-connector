package api_test

import (
	"context"
	"encoding/base64"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/siteadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

type siteAdminServer struct {
	client siteadmin.SiteAdminServiceClient
	broker *servertest.Broker
	cfg    api.Config
	// admin is a global admin's context.
	admin context.Context
}

func TestServerRequiresAGlobalAdminForSiteAdmin(t *testing.T) {
	t.Parallel()

	s := newSiteAdminServer(t)
	s.seed(t, acmeAccountID, "edge-1", time.Now(), sitehealth.Healthy)

	callers := map[string]context.Context{
		"an acmeco account admin": servertest.TokenContext(t, s.broker.AccountAdmin(t)),
		"a member of the platform account": servertest.TokenContext(t, s.broker.Mint(t, servertest.PlatformClientID,
			servertest.PlatformConnectorID, map[string]any{"sub": "member", "groups": []string{"tmprl-platform-staff"}})),
	}
	calls := map[string]func(context.Context) error{
		"ListSites": func(ctx context.Context) error {
			_, err := s.client.ListSites(ctx, siteadmin.ListSitesRequest_builder{AccountId: new(acmeAccountID)}.Build())
			return err
		},
		"GetSite": func(ctx context.Context) error {
			_, err := s.client.GetSite(ctx, siteadmin.GetSiteRequest_builder{
				AccountId: new(acmeAccountID), Id: new("edge-1"),
			}.Build())
			return err
		},
		"ListSiteHealthEvents": func(ctx context.Context) error {
			_, err := s.client.ListSiteHealthEvents(ctx, siteadmin.ListSiteHealthEventsRequest_builder{
				AccountId: new(acmeAccountID), SiteId: new("edge-1"),
			}.Build())
			return err
		},
		"ListSiteHealth": func(ctx context.Context) error {
			_, err := s.client.ListSiteHealth(ctx, siteadmin.ListSiteHealthRequest_builder{}.Build())
			return err
		},
	}

	for who, ctx := range callers {
		for name, call := range calls {
			err := call(ctx)
			require.Equal(t, codes.PermissionDenied, status.Code(err), "%s calling %s: %v", who, name, err)
		}
	}
}

func TestSiteAdminReadsAnyAccount(t *testing.T) {
	t.Parallel()

	s := newSiteAdminServer(t)
	s.seed(t, acmeAccountID, "edge-1", time.Now(), sitehealth.Degraded)
	other := s.account(t, "Globex")
	s.seed(t, other, "theirs", time.Now(), sitehealth.Healthy)

	t.Run("GetSite returns another account's site with its health", func(t *testing.T) {
		resp, err := s.client.GetSite(s.admin, siteadmin.GetSiteRequest_builder{
			AccountId: new(acmeAccountID), Id: new("edge-1"),
		}.Build())
		require.NoError(t, err)
		require.Equal(t, "edge-1", resp.GetSite().GetId())
		require.Equal(t, sites.HealthState_HEALTH_STATE_DEGRADED, resp.GetSite().GetHealth().GetState())
	})

	t.Run("ListSites returns only the named account's sites", func(t *testing.T) {
		resp, err := s.client.ListSites(s.admin, siteadmin.ListSitesRequest_builder{AccountId: new(other)}.Build())
		require.NoError(t, err)
		require.Len(t, resp.GetSites(), 1)
		require.Equal(t, "theirs", resp.GetSites()[0].GetId())
	})

	t.Run("ListSiteHealthEvents returns the site's events", func(t *testing.T) {
		resp, err := s.client.ListSiteHealthEvents(s.admin, siteadmin.ListSiteHealthEventsRequest_builder{
			AccountId: new(acmeAccountID), SiteId: new("edge-1"),
		}.Build())
		require.NoError(t, err)
		require.Len(t, resp.GetEvents(), 1)
		require.Equal(t, sites.HealthState_HEALTH_STATE_DEGRADED, resp.GetEvents()[0].GetState())
	})

	t.Run("a site of another account is NotFound under this one", func(t *testing.T) {
		_, err := s.client.GetSite(s.admin, siteadmin.GetSiteRequest_builder{
			AccountId: new(acmeAccountID), Id: new("theirs"),
		}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)

		_, err = s.client.ListSiteHealthEvents(s.admin, siteadmin.ListSiteHealthEventsRequest_builder{
			AccountId: new(acmeAccountID), SiteId: new("theirs"),
		}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
	})
}

func TestSiteAdminListsSiteHealth(t *testing.T) {
	t.Parallel()

	s := newSiteAdminServer(t)
	now := time.Now()
	s.seed(t, acmeAccountID, "fresh", now, sitehealth.Healthy)
	s.seed(t, acmeAccountID, "quiet", now.Add(-10*time.Minute), sitehealth.Healthy)
	other := s.account(t, "Globex")
	s.seed(t, other, "broken", now, sitehealth.Unhealthy)

	all := []string{acmeAccountID + "/fresh", acmeAccountID + "/quiet", other + "/broken"}
	slices.Sort(all)

	ids := func(resp *siteadmin.ListSiteHealthResponse) []string {
		var out []string
		for _, e := range resp.GetEntries() {
			out = append(out, e.GetAccountId()+"/"+e.GetSite().GetId())
		}
		return out
	}

	t.Run("every account's sites, by account then site", func(t *testing.T) {
		resp, err := s.client.ListSiteHealth(s.admin, siteadmin.ListSiteHealthRequest_builder{}.Build())
		require.NoError(t, err)
		require.Equal(t, all, ids(resp))
		require.Empty(t, resp.GetNextPageToken())
	})

	t.Run("a quiet site is served and filtered as unknown", func(t *testing.T) {
		resp, err := s.client.ListSiteHealth(s.admin, siteadmin.ListSiteHealthRequest_builder{
			State: sites.HealthState_HEALTH_STATE_UNKNOWN.Enum(),
		}.Build())
		require.NoError(t, err)
		require.Equal(t, []string{acmeAccountID + "/quiet"}, ids(resp))
		h := resp.GetEntries()[0].GetSite().GetHealth()
		require.Equal(t, sites.HealthState_HEALTH_STATE_UNKNOWN, h.GetState())
		require.Len(t, h.GetChecks(), 1)
		require.Equal(t, sitehealth.MonitorCheck, h.GetChecks()[0].GetName())
		require.Equal(t, "no contact", h.GetChecks()[0].GetReason())

		resp, err = s.client.ListSiteHealth(s.admin, siteadmin.ListSiteHealthRequest_builder{
			State: sites.HealthState_HEALTH_STATE_HEALTHY.Enum(),
		}.Build())
		require.NoError(t, err)
		require.Equal(t, []string{acmeAccountID + "/fresh"}, ids(resp))
	})

	t.Run("pages follow the token to the end", func(t *testing.T) {
		var got []string
		token := ""
		for range 4 {
			resp, err := s.client.ListSiteHealth(s.admin, siteadmin.ListSiteHealthRequest_builder{
				PageSize: new(int32(1)), PageToken: new(token),
			}.Build())
			require.NoError(t, err)
			got = append(got, ids(resp)...)
			token = resp.GetNextPageToken()
			if token == "" {
				break
			}
		}
		require.Equal(t, all, got)
		require.Empty(t, token)
	})

	t.Run("a foreign or corrupt page token is InvalidArgument", func(t *testing.T) {
		s.seed(t, acmeAccountID, "fresh", now.Add(time.Second), sitehealth.Degraded)
		events, err := s.client.ListSiteHealthEvents(s.admin, siteadmin.ListSiteHealthEventsRequest_builder{
			AccountId: new(acmeAccountID), SiteId: new("fresh"), PageSize: new(int32(1)),
		}.Build())
		require.NoError(t, err)
		require.NotEmpty(t, events.GetNextPageToken(), "an events token to send where it doesn't belong")

		for name, token := range map[string]string{
			"an events token":    events.GetNextPageToken(),
			"not base64":         "not-a-token",
			"an invalid account": base64.RawURLEncoding.EncodeToString([]byte("Acme/edge-1")),
		} {
			_, err := s.client.ListSiteHealth(s.admin, siteadmin.ListSiteHealthRequest_builder{
				PageToken: new(token),
			}.Build())
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%s: %v", name, err)
			require.Contains(t, status.Convert(err).Message(), "invalid page token", name)
		}
	})
}

// newSiteAdminServer starts a control plane and returns a SiteAdminService
// client with a global admin's context.
func newSiteAdminServer(t *testing.T) *siteAdminServer {
	t.Helper()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	// A platform member without an admin claim must still sign in, so the
	// policy test can show it's refused for lack of the role.
	regs, err := broker.Source().BrokerRegistrations(t.Context())
	require.NoError(t, err)
	for i := range regs.Connectors {
		if regs.Connectors[i].ID == servertest.PlatformConnectorID {
			regs.Connectors[i].RequireRoleClaim = false
		}
	}
	broker.Source().Set(regs)
	cfg := withIssuance(t, env, config(t, env, broker))
	addr := startServer(t, cfg)

	return &siteAdminServer{
		client: siteadmin.NewSiteAdminServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))),
		broker: broker,
		cfg:    cfg,
		admin:  servertest.TokenContext(t, broker.GlobalAdmin(t)),
	}
}

// account creates an account and returns its ID.
func (s *siteAdminServer) account(t *testing.T, name string) string {
	t.Helper()

	acct, err := s.cfg.Store.CreateAccount(t.Context(), name)
	require.NoError(t, err)
	return acct.ID
}

// seed records a heartbeat at at for accountID's site, creating the site
// first if needed, with one frontend check in state.
func (s *siteAdminServer) seed(t *testing.T, accountID, siteID string, at time.Time, state sitehealth.State) {
	t.Helper()

	if _, err := s.cfg.Store.GetSite(t.Context(), accountID, siteID); err != nil {
		_, err := s.cfg.Store.CreateSite(t.Context(), accountID, siteID, "")
		require.NoError(t, err)
	}
	require.NoError(t, s.cfg.Store.RecordSiteStatus(t.Context(), accountID, siteID, store.SiteStatus{
		LastContactAt: at, HealthAt: at, Health: []sitehealth.Check{{Name: "frontend", State: state}},
	}))
}
