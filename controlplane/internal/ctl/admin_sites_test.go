package ctl_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	siteadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/siteadmin/v1"
	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
)

func TestAdminSites(t *testing.T) {
	t.Parallel()

	t.Run("list sends the account and prints the sites table", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.SiteAdmin.List.Respond(siteadminv1.ListSitesResponse_builder{Sites: []*sitesv1.Site{testSite()}}.Build())

		out, _, err := h.run("admin", "sites", "list", "--account", "k3x9q")
		require.NoError(t, err)
		require.Equal(t, siteHeader+siteRow, out)
		require.Equal(t, "k3x9q", h.SiteAdmin.List.Requests()[0].GetAccountId())
	})

	t.Run("get sends the account and ID", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.SiteAdmin.Get.Respond(siteadminv1.GetSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("admin", "sites", "get", "berlin", "--account", "k3x9q")
		require.NoError(t, err)
		require.Equal(t, siteHeader+siteRow, out)
		req := h.SiteAdmin.Get.Requests()[0]
		require.Equal(t, "k3x9q", req.GetAccountId())
		require.Equal(t, "berlin", req.GetId())
	})

	t.Run("events follows every page with the account", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.SiteAdmin.Events.RespondWith(func(
			r *siteadminv1.ListSiteHealthEventsRequest,
		) (*siteadminv1.ListSiteHealthEventsResponse, error) {
			ev := sitesv1.SiteHealthEvent_builder{Time: timestamppb.New(time.Date(2026, 6, 7, 8, 0, 0, 0, time.UTC))}.Build()
			if r.GetPageToken() == "" {
				return siteadminv1.ListSiteHealthEventsResponse_builder{
					Events: []*sitesv1.SiteHealthEvent{ev}, NextPageToken: new("next"),
				}.Build(), nil
			}
			return siteadminv1.ListSiteHealthEventsResponse_builder{Events: []*sitesv1.SiteHealthEvent{ev}}.Build(), nil
		})

		out, _, err := h.run("admin", "sites", "events", "berlin", "--account", "k3x9q")
		require.NoError(t, err)
		require.Equal(t, ""+
			"TIME                  STATE           CHECKS\n"+
			"2026-06-07T08:00:00Z  monitoring off  -\n"+
			"2026-06-07T08:00:00Z  monitoring off  -\n", out)
		reqs := h.SiteAdmin.Events.Requests()
		require.Len(t, reqs, 2)
		require.Equal(t, "k3x9q", reqs[1].GetAccountId())
		require.Equal(t, "berlin", reqs[1].GetSiteId())
		require.Equal(t, "next", reqs[1].GetPageToken())
	})

	t.Run("health follows every page and prints ACCOUNT, SITE, HEALTH, CHANGED, and LAST CONTACT", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		quiet := sitesv1.Site_builder{
			Id: new("paris"),
			Health: sitesv1.SiteHealth_builder{
				State:       sitesv1.HealthState_HEALTH_STATE_UNKNOWN.Enum(),
				ChangedTime: timestamppb.New(time.Date(2026, 6, 7, 8, 3, 0, 0, time.UTC)),
			}.Build(),
			LastContactTime: timestamppb.New(time.Date(2026, 6, 7, 8, 0, 0, 0, time.UTC)),
		}.Build()
		degraded := testSite()
		degraded.SetHealth(testHealth())
		h.SiteAdmin.Health.RespondWith(func(r *siteadminv1.ListSiteHealthRequest) (*siteadminv1.ListSiteHealthResponse, error) {
			if r.GetPageToken() == "" {
				return siteadminv1.ListSiteHealthResponse_builder{
					Entries: []*siteadminv1.ListSiteHealthResponse_Entry{
						siteadminv1.ListSiteHealthResponse_Entry_builder{AccountId: new("k3x9q"), Site: degraded}.Build(),
					},
					NextPageToken: new("next"),
				}.Build(), nil
			}
			return siteadminv1.ListSiteHealthResponse_builder{
				Entries: []*siteadminv1.ListSiteHealthResponse_Entry{
					siteadminv1.ListSiteHealthResponse_Entry_builder{AccountId: new("m4y8r"), Site: quiet}.Build(),
				},
			}.Build(), nil
		})

		out, _, err := h.run("admin", "sites", "health")
		require.NoError(t, err)
		require.Equal(t, ""+
			"ACCOUNT  SITE    HEALTH    CHANGED               LAST CONTACT\n"+
			"k3x9q    berlin  DEGRADED  2026-06-07T08:09:10Z  never\n"+
			"m4y8r    paris   UNKNOWN   2026-06-07T08:03:00Z  2026-06-07T08:00:00Z\n", out)
		reqs := h.SiteAdmin.Health.Requests()
		require.Len(t, reqs, 2)
		require.Equal(t, "next", reqs[1].GetPageToken())
	})

	t.Run("health --state unhealthy sends the state", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.SiteAdmin.Health.Respond(siteadminv1.ListSiteHealthResponse_builder{}.Build())

		_, _, err := h.run("admin", "sites", "health", "--state", "unhealthy")
		require.NoError(t, err)
		req := h.SiteAdmin.Health.Requests()[0]
		require.True(t, req.HasState())
		require.Equal(t, sitesv1.HealthState_HEALTH_STATE_UNHEALTHY, req.GetState())
	})

	t.Run("health without --state leaves it unset", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.SiteAdmin.Health.Respond(siteadminv1.ListSiteHealthResponse_builder{}.Build())

		_, _, err := h.run("admin", "sites", "health")
		require.NoError(t, err)
		require.False(t, h.SiteAdmin.Health.Requests()[0].HasState())
	})

	t.Run("health rejects an unknown state with the valid names and no request", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		for _, bad := range []string{"x", "unspecified", "HEALTH_STATE_HEALTHY"} {
			_, _, err := h.run("admin", "sites", "health", "--state", bad)
			require.EqualError(t, err,
				`unknown state "`+bad+`" for --state: use one of unknown, healthy, degraded, unhealthy`)
		}
		require.Empty(t, h.SiteAdmin.Health.Requests())
	})

	t.Run("a missing --account fails before dialing", func(t *testing.T) {
		t.Parallel()

		for name, args := range map[string][]string{
			"list":   {"list"},
			"get":    {"get", "berlin"},
			"events": {"events", "berlin"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)

				_, _, err := h.run(append([]string{"admin", "sites"}, args...)...)
				require.ErrorContains(t, err, "account")
				require.Empty(t, h.Authorizations())
			})
		}
	})

	t.Run("a permission error says a global admin is needed", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.SiteAdmin.Health.Fail(codes.PermissionDenied, "global admin required")

		_, _, err := h.run("admin", "sites", "health")
		require.Equal(t,
			"listing site health: PermissionDenied: global admin required\n"+
				"this needs a global admin; check `ctl whoami`",
			client.Describe(err))
	})
}
