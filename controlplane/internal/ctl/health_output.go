package ctl

import (
	"fmt"
	"strings"
	"text/tabwriter"

	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
)

const healthStatePrefix = "HEALTH_STATE_"

// healthLabel is state as tables show it, upper case like task states, or
// "-" for none (a site whose monitoring is off).
func healthLabel(state sitesv1.HealthState) string {
	if state == sitesv1.HealthState_HEALTH_STATE_UNSPECIFIED {
		return "-"
	}
	return strings.TrimPrefix(state.String(), healthStatePrefix)
}

// healthTable returns the view of site's health: its overall state and when
// it changed, then a table of its checks. A site whose monitoring is off says
// so instead.
func healthTable(site *sitesv1.Site) func(*tabwriter.Writer) {
	return func(tw *tabwriter.Writer) {
		if !site.HasHealth() {
			_, _ = fmt.Fprintf(tw, "Monitoring is off for site %q.\n", site.GetId())
			return
		}

		h := site.GetHealth()
		_, _ = fmt.Fprintf(tw, "Health: %s since %s\n\n", healthLabel(h.GetState()), formatTime(h.GetChangedTime(), "-"))
		_, _ = fmt.Fprintln(tw, "CHECK\tSTATE\tREASON")
		for _, c := range h.GetChecks() {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", c.GetName(), healthLabel(c.GetState()), c.GetReason())
		}
	}
}

// eventTable returns the table of site health events, each with its checks
// as "name=STATE". An event without a state is monitoring turning off.
func eventTable(events []*sitesv1.SiteHealthEvent) func(*tabwriter.Writer) {
	return func(tw *tabwriter.Writer) {
		_, _ = fmt.Fprintln(tw, "TIME\tSTATE\tCHECKS")
		for _, e := range events {
			state, checks := "monitoring off", "-"
			if e.HasState() {
				state = healthLabel(e.GetState())
				parts := make([]string, 0, len(e.GetChecks()))
				for _, c := range e.GetChecks() {
					parts = append(parts, c.GetName()+"="+healthLabel(c.GetState()))
				}
				checks = strings.Join(parts, ", ")
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", formatTime(e.GetTime(), "-"), state, checks)
		}
	}
}
