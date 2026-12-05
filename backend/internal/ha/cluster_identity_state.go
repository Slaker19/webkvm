package ha

import "sort"

// Identity states reported per node. "approved" means an administrator
// approved a pcsd identity for the node. "legacy" means only a pin learned
// on first use by an earlier release exists: it is never trusted and the node
// must be approved again. "missing" means nothing is known.
const (
	IdentityApproved = "approved"
	IdentityLegacy   = "legacy"
	IdentityMissing  = "missing"
)

// PCSDIdentityStates classifies each host's pcsd identity. It is read-only and
// never connects to pcsd.
func PCSDIdentityStates(env ClusterEnv, hosts []string) map[string]string {
	out := make(map[string]string, len(hosts))
	if len(hosts) == 0 {
		return out
	}
	approved := PCSDPinStatus(env, hosts)
	legacy := LegacyPCSDPins(env)
	for _, h := range hosts {
		switch {
		case approved[h]:
			out[h] = IdentityApproved
		case legacy[h] != "":
			out[h] = IdentityLegacy
		default:
			out[h] = IdentityMissing
		}
	}
	return out
}

// MembershipBlockedBy returns the hosts whose identity is not approved. While
// the result is non-empty, membership changes (join, remove, auth) must be
// refused. Runtime placement onto these hosts must also be refused.
func MembershipBlockedBy(states map[string]string) []string {
	var blocked []string
	for h, s := range states {
		if s != IdentityApproved {
			blocked = append(blocked, h)
		}
	}
	sort.Strings(blocked)
	return blocked
}
