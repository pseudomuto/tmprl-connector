package ctl_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/yaml"

	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl"
)

func testSite() *sitesv1.Site {
	return sitesv1.Site_builder{
		Id:          new("berlin"),
		Description: new("Berlin office"),
		CreatedAt:   timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)),
	}.Build()
}

const (
	siteHeader = "ID      DESCRIPTION    CREATED               LAST CONTACT  HEALTH\n"
	siteRow    = "berlin  Berlin office  2026-03-04T05:06:07Z  never         -\n"
)

// testHealth is a DEGRADED health with a healthy and a degraded check.
func testHealth() *sitesv1.SiteHealth {
	return sitesv1.SiteHealth_builder{
		State:       sitesv1.HealthState_HEALTH_STATE_DEGRADED.Enum(),
		ChangedTime: timestamppb.New(time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)),
		Checks: []*sitesv1.SiteHealthCheck{
			sitesv1.SiteHealthCheck_builder{
				Name: new("frontend"), State: sitesv1.HealthState_HEALTH_STATE_HEALTHY.Enum(), Reason: new("up"),
			}.Build(),
			sitesv1.SiteHealthCheck_builder{
				Name: new("persistence"), State: sitesv1.HealthState_HEALTH_STATE_DEGRADED.Enum(), Reason: new("slow"),
			}.Build(),
		},
	}.Build()
}

func TestSiteHealth(t *testing.T) {
	t.Parallel()

	t.Run("health prints the overall state, when it changed, and each check", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		site := testSite()
		site.SetHealth(testHealth())
		h.Sites.Get.Respond(sitesv1.GetSiteResponse_builder{Site: site}.Build())

		out, _, err := h.run("sites", "health", "berlin")
		require.NoError(t, err)
		require.Equal(t, ""+
			"Health: DEGRADED since 2026-06-07T08:09:10Z\n"+
			"\n"+
			"CHECK        STATE     REASON\n"+
			"frontend     HEALTHY   up\n"+
			"persistence  DEGRADED  slow\n", out)
		require.Equal(t, "berlin", h.Sites.Get.Requests()[0].GetId())
	})

	t.Run("health says when monitoring is off", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Get.Respond(sitesv1.GetSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("sites", "health", "berlin")
		require.NoError(t, err)
		require.Equal(t, "Monitoring is off for site \"berlin\".\n", out)
	})

	t.Run("health -o json prints the GetSite response", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		site := testSite()
		site.SetHealth(testHealth())
		h.Sites.Get.Respond(sitesv1.GetSiteResponse_builder{Site: site}.Build())

		out, _, err := h.run("sites", "health", "berlin", "-o", "json")
		require.NoError(t, err)
		var got sitesv1.GetSiteResponse
		require.NoError(t, protojson.Unmarshal([]byte(out), &got))
		require.Equal(t, sitesv1.HealthState_HEALTH_STATE_DEGRADED, got.GetSite().GetHealth().GetState())
	})

	t.Run("events follows every page", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Events.RespondWith(func(r *sitesv1.ListSiteHealthEventsRequest) (*sitesv1.ListSiteHealthEventsResponse, error) {
			if r.GetPageToken() == "" {
				return sitesv1.ListSiteHealthEventsResponse_builder{
					Events: []*sitesv1.SiteHealthEvent{sitesv1.SiteHealthEvent_builder{
						Id:    new(int64(2)),
						Time:  timestamppb.New(time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)),
						State: sitesv1.HealthState_HEALTH_STATE_DEGRADED.Enum(),
						Checks: []*sitesv1.SiteHealthCheck{
							sitesv1.SiteHealthCheck_builder{Name: new("frontend"),
								State: sitesv1.HealthState_HEALTH_STATE_HEALTHY.Enum()}.Build(),
							sitesv1.SiteHealthCheck_builder{Name: new("persistence"),
								State: sitesv1.HealthState_HEALTH_STATE_DEGRADED.Enum()}.Build(),
						},
					}.Build()},
					NextPageToken: new("next"),
				}.Build(), nil
			}
			return sitesv1.ListSiteHealthEventsResponse_builder{
				Events: []*sitesv1.SiteHealthEvent{sitesv1.SiteHealthEvent_builder{
					Id:   new(int64(1)),
					Time: timestamppb.New(time.Date(2026, 6, 7, 8, 0, 0, 0, time.UTC)),
				}.Build()},
			}.Build(), nil
		})

		out, _, err := h.run("sites", "events", "berlin")
		require.NoError(t, err)
		require.Equal(t, ""+
			"TIME                  STATE           CHECKS\n"+
			"2026-06-07T08:09:10Z  DEGRADED        frontend=HEALTHY, persistence=DEGRADED\n"+
			"2026-06-07T08:00:00Z  monitoring off  -\n", out)

		reqs := h.Sites.Events.Requests()
		require.Len(t, reqs, 2)
		require.Equal(t, "berlin", reqs[0].GetSiteId())
		require.Equal(t, "next", reqs[1].GetPageToken())
	})

	for _, cmd := range []string{"health", "events"} {
		t.Run(cmd+" needs exactly one site ID", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)

			_, _, err := h.run("sites", cmd)
			require.ErrorContains(t, err, "expected exactly one site ID")
			require.Empty(t, h.Sites.Get.Requests())
			require.Empty(t, h.Sites.Events.Requests())
		})
	}
}

func TestSites(t *testing.T) {
	t.Parallel()

	t.Run("create sends the ID and description and prints the site", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Create.Respond(sitesv1.CreateSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("sites", "create", "berlin", "--description", "Berlin office")
		require.NoError(t, err)
		require.Equal(t, siteHeader+siteRow, out)

		reqs := h.Sites.Create.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "berlin", reqs[0].GetId())
		require.Equal(t, "Berlin office", reqs[0].GetDescription())
	})

	t.Run("create without a description sends an empty one", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Create.Respond(sitesv1.CreateSiteResponse_builder{Site: testSite()}.Build())

		_, _, err := h.run("sites", "create", "berlin")
		require.NoError(t, err)
		require.Empty(t, h.Sites.Create.Requests()[0].GetDescription())
	})

	t.Run("create without an ID fails before calling the server", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("sites", "create")
		require.ErrorContains(t, err, "site ID")
		require.Empty(t, h.Sites.Create.Requests())
	})

	t.Run("get sends the ID and prints the site", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Get.Respond(sitesv1.GetSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("sites", "get", "berlin")
		require.NoError(t, err)
		require.Equal(t, siteHeader+siteRow, out)
		require.Equal(t, "berlin", h.Sites.Get.Requests()[0].GetId())
	})

	t.Run("list prints a row per site", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.List.Respond(sitesv1.ListSitesResponse_builder{Sites: []*sitesv1.Site{
			testSite(),
			sitesv1.Site_builder{
				Id:              new("paris"),
				Description:     new("Paris"),
				CreatedAt:       timestamppb.New(time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)),
				LastContactTime: timestamppb.New(time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)),
				Health:          testHealth(),
			}.Build(),
		}}.Build())

		out, _, err := h.run("sites", "list")
		require.NoError(t, err)
		require.Equal(t, ""+
			"ID      DESCRIPTION    CREATED               LAST CONTACT          HEALTH\n"+
			"berlin  Berlin office  2026-03-04T05:06:07Z  never                 -\n"+
			"paris   Paris          2026-05-06T07:08:09Z  2026-06-07T08:09:10Z  DEGRADED\n", out)
	})

	t.Run("update sends the ID and description", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Update.Respond(sitesv1.UpdateSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("sites", "update", "berlin", "--description", "Berlin office")
		require.NoError(t, err)
		require.Equal(t, siteHeader+siteRow, out)

		reqs := h.Sites.Update.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "berlin", reqs[0].GetId())
		require.Equal(t, "Berlin office", reqs[0].GetDescription())
	})

	t.Run("update requires --description", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("sites", "update", "berlin")
		require.ErrorContains(t, err, "description")
		require.Empty(t, h.Sites.Update.Requests())
	})

	t.Run("-o json prints the site as protojson", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Get.Respond(sitesv1.GetSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("-o", "json", "sites", "get", "berlin")
		require.NoError(t, err)

		var got sitesv1.GetSiteResponse
		require.NoError(t, protojson.Unmarshal([]byte(out), &got))
		require.Equal(t, "berlin", got.GetSite().GetId())
		require.Equal(t, "Berlin office", got.GetSite().GetDescription())
	})

	t.Run("-o yaml prints the site as YAML that round-trips to the response", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Get.Respond(sitesv1.GetSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("-o", "yaml", "sites", "get", "berlin")
		require.NoError(t, err)
		require.Contains(t, out, "description: Berlin office")

		asJSON, err := yaml.YAMLToJSON([]byte(out))
		require.NoError(t, err)
		var got sitesv1.GetSiteResponse
		require.NoError(t, protojson.Unmarshal(asJSON, &got))
		require.Equal(t, "berlin", got.GetSite().GetId())
		require.Equal(t, "Berlin office", got.GetSite().GetDescription())
		require.True(t, got.GetSite().GetCreatedAt().AsTime().Equal(testSite().GetCreatedAt().AsTime()))
	})

	t.Run("a server NotFound surfaces as the error", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Get.Fail(codes.NotFound, "no such site")

		_, _, err := h.run("sites", "get", "berlin")
		require.Equal(t, codes.NotFound, status.Code(err))
		require.ErrorContains(t, err, "no such site")
	})
}

func TestSitesDelete(t *testing.T) {
	t.Parallel()

	deleted := sitesv1.DeleteSiteResponse_builder{Site: testSite()}.Build()

	t.Run("answering n at the prompt deletes nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("n\n")
		h.Sites.Delete.Respond(deleted)

		out, _, err := h.run("sites", "delete", "berlin")
		require.NoError(t, err)
		require.Contains(t, out, `Delete site "berlin"? [y/N] `)
		require.Contains(t, out, "Aborted.\n")
		require.Empty(t, h.Sites.Delete.Requests())
	})

	t.Run("end of input at the prompt is a no", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Sites.Delete.Respond(deleted)

		out, _, err := h.run("sites", "delete", "berlin")
		require.NoError(t, err)
		require.Contains(t, out, "Aborted.\n")
		require.Empty(t, h.Sites.Delete.Requests())
	})

	t.Run("a stdin read error is an error, not a no", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Delete.Respond(deleted)
		env := h.env()
		env.Interactive = true
		env.Stdin = errReader{errors.New("terminal went away")}
		var out bytes.Buffer
		env.Stdout = &out

		err := ctl.NewCommand(env).Run(t.Context(), []string{"ctl", "--config", h.ConfigPath, "sites", "delete", "berlin"})
		require.ErrorContains(t, err, "terminal went away")
		require.NotContains(t, out.String(), "Aborted.")
		require.Empty(t, h.Sites.Delete.Requests())
	})

	t.Run("answering y at the prompt deletes the site", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("y\n")
		h.Sites.Delete.Respond(deleted)

		out, _, err := h.run("sites", "delete", "berlin")
		require.NoError(t, err)
		require.Contains(t, out, `Delete site "berlin"? [y/N] `)
		require.Contains(t, out, siteRow)
		require.Equal(t, "berlin", h.Sites.Delete.Requests()[0].GetId())
	})

	t.Run("--yes skips the prompt", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Sites.Delete.Respond(deleted)

		out, _, err := h.run("sites", "delete", "berlin", "--yes")
		require.NoError(t, err)
		require.NotContains(t, out, "[y/N]")
		require.Len(t, h.Sites.Delete.Requests(), 1)
	})

	t.Run("without a terminal it refuses to delete without --yes", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Delete.Respond(deleted)

		_, _, err := h.run("sites", "delete", "berlin")
		require.EqualError(t, err, "refusing to delete without --yes when not on a terminal")
		require.Empty(t, h.Sites.Delete.Requests())
	})

	t.Run("without a terminal --yes deletes", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Delete.Respond(deleted)

		_, _, err := h.run("sites", "delete", "berlin", "--yes")
		require.NoError(t, err)
		require.Len(t, h.Sites.Delete.Requests(), 1)
	})
}

// errReader fails every read with err.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
