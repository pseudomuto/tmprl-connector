package ctl_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
)

func testSite() *sitesv1.Site {
	return sitesv1.Site_builder{
		Id:          new("berlin"),
		Description: new("Berlin office"),
		CreatedAt:   timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)),
	}.Build()
}

const siteRow = "berlin  Berlin office  2026-03-04T05:06:07Z\n"

func TestSites(t *testing.T) {
	t.Parallel()

	t.Run("create sends the ID and description and prints the site", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Create.Respond(sitesv1.CreateSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("sites", "create", "berlin", "--description", "Berlin office")
		require.NoError(t, err)
		require.Equal(t, "ID      DESCRIPTION    CREATED\n"+siteRow, out)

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
		require.Equal(t, "ID      DESCRIPTION    CREATED\n"+siteRow, out)
		require.Equal(t, "berlin", h.Sites.Get.Requests()[0].GetId())
	})

	t.Run("list prints a row per site", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.List.Respond(sitesv1.ListSitesResponse_builder{Sites: []*sitesv1.Site{
			testSite(),
			sitesv1.Site_builder{
				Id:          new("paris"),
				Description: new("Paris"),
				CreatedAt:   timestamppb.New(time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)),
			}.Build(),
		}}.Build())

		out, _, err := h.run("sites", "list")
		require.NoError(t, err)
		require.Equal(t, "ID      DESCRIPTION    CREATED\n"+siteRow+"paris   Paris          2026-05-06T07:08:09Z\n", out)
	})

	t.Run("update sends the ID and description", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.Update.Respond(sitesv1.UpdateSiteResponse_builder{Site: testSite()}.Build())

		out, _, err := h.run("sites", "update", "berlin", "--description", "Berlin office")
		require.NoError(t, err)
		require.Equal(t, "ID      DESCRIPTION    CREATED\n"+siteRow, out)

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
