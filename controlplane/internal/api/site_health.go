package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

const (
	// noContactAfter is how long since a site's last contact its health is
	// served as "no contact", even if the site workflow hasn't recorded it.
	noContactAfter = 3 * time.Minute

	reasonNoContact = "no contact"
)

// siteHealthStates maps each site health state to its wire form; a test
// pins it to sitehealth.States().
var siteHealthStates = map[sitehealth.State]sites.HealthState{
	sitehealth.Unknown:   sites.HealthState_HEALTH_STATE_UNKNOWN,
	sitehealth.Healthy:   sites.HealthState_HEALTH_STATE_HEALTHY,
	sitehealth.Degraded:  sites.HealthState_HEALTH_STATE_DEGRADED,
	sitehealth.Unhealthy: sites.HealthState_HEALTH_STATE_UNHEALTHY,
}

// sitehealthState returns the site health state whose wire form is v, and
// whether there is one.
func sitehealthState(v sites.HealthState) (sitehealth.State, bool) {
	for state, wire := range siteHealthStates {
		if wire == v {
			return state, true
		}
	}
	return "", false
}

// ListSiteHealthEvents lists the changes to the caller's account's site's
// health, newest first.
func (s *SitesService) ListSiteHealthEvents(ctx context.Context,
	req *sites.ListSiteHealthEventsRequest) (*sites.ListSiteHealthEventsResponse, error) {
	events, next, err := s.events(ctx, accountID(ctx), req.GetSiteId(), req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}

	return sites.ListSiteHealthEventsResponse_builder{Events: events, NextPageToken: new(next)}.Build(), nil
}

// events returns a page of the changes to accountID's site's health, newest
// first, and the token for the next page, which is empty on the last one. A
// page size of 0 means defaultPageSize.
func (s *siteService) events(ctx context.Context, accountID, siteID string, pageSize int32,
	pageToken string) ([]*sites.SiteHealthEvent, string, error) {
	after, err := decodeSiteHealthPageToken(pageToken)
	if err != nil {
		return nil, "", errInvalidPageToken
	}
	size := int(pageSize)
	if size == 0 {
		size = defaultPageSize
	}

	events, err := s.store.ListSiteHealthEvents(ctx, accountID, siteID, size+1, after)
	if err != nil {
		return nil, "", s.error(err, "listing health events of site", siteID)
	}

	var next string
	if len(events) > size {
		events = events[:size]
		next = encodeSiteHealthPageToken(events[size-1])
	}
	out := make([]*sites.SiteHealthEvent, 0, len(events))
	for _, e := range events {
		ev := sites.SiteHealthEvent_builder{
			Id:     new(e.ID),
			Time:   timestamppb.New(e.At),
			Checks: checkProtos(e.Checks),
		}.Build()
		if e.State != nil {
			ev.SetState(siteHealthStates[*e.State])
		}
		out = append(out, ev)
	}
	return out, next, nil
}

// healthProto is s's health on the wire at now, or nil while its monitoring
// is off. A site not heard from in noContactAfter reads as "no contact",
// whatever was last recorded, so a stopped site workflow can't leave a
// stale health showing.
func healthProto(s *store.Site, now time.Time) *sites.SiteHealth {
	if s.Health == nil {
		return nil
	}
	state, checks, changed := s.Health.State, s.Health.Checks, s.Health.ChangedAt
	if s.LastContactAt == nil || now.Sub(*s.LastContactAt) > noContactAfter {
		state = sitehealth.Unknown
		checks = []sitehealth.Check{{Name: sitehealth.MonitorCheck, State: sitehealth.Unknown, Reason: reasonNoContact}}
		// The health became unknown when contact was lost, unless what's
		// stored changed later than that (the workflow's own no contact).
		if s.LastContactAt != nil {
			changed = later(changed, s.LastContactAt.Add(noContactAfter))
		}
	}
	return sites.SiteHealth_builder{
		State:       siteHealthStates[state].Enum(),
		Checks:      checkProtos(checks),
		ChangedTime: timestamppb.New(changed),
	}.Build()
}

// checkProtos converts checks to their wire form.
func checkProtos(checks []sitehealth.Check) []*sites.SiteHealthCheck {
	out := make([]*sites.SiteHealthCheck, 0, len(checks))
	for _, c := range checks {
		out = append(out, sites.SiteHealthCheck_builder{
			Name:   new(c.Name),
			State:  siteHealthStates[c.State].Enum(),
			Reason: new(c.Reason),
		}.Build())
	}
	return out
}

// decodeSiteHealthPageToken reads a page token: base64url of the last
// event's time (RFC 3339) and ID. The empty token is the first page.
func decodeSiteHealthPageToken(token string) (*store.SiteHealthEventCursor, error) {
	if token == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, fmt.Errorf("decoding page token: %w", err)
	}
	at, id, ok := strings.Cut(string(raw), " ")
	if !ok {
		return nil, errors.New("page token has no ID")
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, fmt.Errorf("parsing page token time: %w", err)
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("parsing page token ID: %w", err)
	}
	return &store.SiteHealthEventCursor{At: t, ID: n}, nil
}

// encodeSiteHealthPageToken returns the page token for the page after e.
func encodeSiteHealthPageToken(e store.SiteHealthEvent) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(e.At.UTC().Format(time.RFC3339Nano) + " " + strconv.FormatInt(e.ID, 10)))
}

// later returns whichever of a and b is later.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
