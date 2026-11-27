package identity

import "slices"

// AllowedForTest returns the connectors the loaded registrations let
// clientID's tokens come from, sorted, or nil for an unknown client. It lets
// tests see what a load kept without minting tokens.
func (v *BrokerVerifier) AllowedForTest(clientID string) []string {
	c, ok := v.snapshot.Load().clients[clientID]
	if !ok {
		return nil
	}

	out := make([]string, 0, len(c.allowed))
	for id := range c.allowed {
		out = append(out, id)
	}
	slices.Sort(out)

	return out
}
