package sitedetails

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
)

const (
	// maxNamespaces caps the namespaces in a report, so that a cluster with
	// thousands of them still gives a result under the size limit
	// (taskresult's 256 KiB).
	maxNamespaces = 500

	// maxReportBytes is taskresult's size limit less a margin, so a report
	// that fits still fits once it's encoded again.
	maxReportBytes = taskresult.MaxBytes - 1024
)

// finalizeNamespaces sorts namespaces by average APS, highest first, with
// unknown APS after every known one and ties (unknowns included) by name. It
// keeps the first maxNamespaces and returns how many it dropped.
func finalizeNamespaces(namespaces []Namespace) ([]Namespace, int) {
	slices.SortFunc(namespaces, func(a, b Namespace) int {
		switch {
		case a.AvgAps != nil && b.AvgAps != nil:
			if c := cmp.Compare(*b.AvgAps, *a.AvgAps); c != 0 {
				return c
			}
		case a.AvgAps != nil:
			return -1
		case b.AvgAps != nil:
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})

	if len(namespaces) <= maxNamespaces {
		return namespaces, 0
	}
	return namespaces[:maxNamespaces], len(namespaces) - maxNamespaces
}

// fitReport drops namespaces from the end of r's list, counting them in
// NamespacesTruncated, until r encodes to at most maxReportBytes: the cap
// counts namespaces, and long names can still go past the limit. It fails
// only when r can't be encoded or is too big with no namespaces at all.
func fitReport(r *Report) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encoding the report: %w", err)
	}

	// Estimate from each namespace's own size first, so a big report isn't
	// encoded once per namespace dropped.
	size := len(raw)
	for size > maxReportBytes && len(r.Namespaces) > 1 {
		last, err := json.Marshal(r.Namespaces[len(r.Namespaces)-1])
		if err != nil {
			return fmt.Errorf("encoding the report: %w", err)
		}
		size -= len(last) + 1 // and its comma
		r.Namespaces = r.Namespaces[:len(r.Namespaces)-1]
		r.NamespacesTruncated++
	}

	// The estimate leaves out the count's own digits, so check the real
	// size.
	for {
		raw, err := json.Marshal(r)
		switch {
		case err != nil:
			return fmt.Errorf("encoding the report: %w", err)
		case len(raw) <= maxReportBytes:
			return nil
		case len(r.Namespaces) == 0:
			return fmt.Errorf("the report is %d bytes without any namespaces, over the %d limit",
				len(raw), maxReportBytes)
		}
		r.Namespaces = r.Namespaces[:len(r.Namespaces)-1]
		r.NamespacesTruncated++
	}
}
