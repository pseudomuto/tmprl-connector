package sitedetails

import (
	"cmp"
	"slices"
)

// maxNamespaces caps the namespaces in a report, so that a cluster with
// thousands of them still gives a result under the size limit
// (taskresult's 256 KiB).
const maxNamespaces = 500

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
