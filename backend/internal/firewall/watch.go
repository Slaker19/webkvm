package firewall

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"webkvm/internal/safego"
)

// banElements renders the bans of one of the jail sets.
func banElements(bans []Ban, webOnly bool) string {
	var in []string
	for _, b := range bans {
		ip, left := net.ParseIP(b.IP), int(time.Until(b.Until).Seconds())
		if b.WebOnly != webOnly || ip == nil || ip.To4() == nil || left < 1 {
			continue
		}
		in = append(in, fmt.Sprintf("%s timeout %ds", ip.To4(), left))
	}
	if len(in) == 0 {
		return ""
	}
	slices.Sort(in)
	return "\t\telements = { " + strings.Join(slices.Compact(in), ", ") + " }\n"
}

// goneAfter is how many checks in a row a network has to be missing before SSH
// and the panel are closed to it: a card that renews its address loses it for a
// moment.
const goneAfter = 3

// rulesEvery is how many checks go by between two looks at whether the rules are
// still there: restarting nftables.service, for one, empties the firewall.
const rulesEvery = 12

// WatchAddresses applies the rules again when the networks of the host change.
// SSH and the panel are open only to them, so an address that comes after the
// rules, or that was missing just while they were made, would leave everybody
// out until something else applied them.
func (m *Manager) WatchAddresses(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	gone, checks := 0, 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		func() {
			defer safego.Recover("firewall_addresses")
			now := m.EffectiveManagementCIDRs()
			m.rulesMu.Lock()
			had, uplink := m.rendered, m.renderedUplink
			m.rulesMu.Unlock()
			var change bool
			change, gone = networksChanged(had, now, gone)
			// Moving the same subnet onto a bridge changes the NAT output interface.
			if !change && m.natBridges != nil && len(m.natBridges()) > 0 {
				if current := defaultUplinkIface(); current != "" && current != uplink {
					change = true
				}
			}
			checks++
			lost := !change && checks%rulesEvery == 0 && !m.rulesThere()
			if !change && !lost {
				return
			}
			if _, err := m.Apply(); err != nil {
				m.logger.Warn("firewall_apply_failed", "err", err)
				return
			}
			if lost {
				m.logger.Warn("firewall_rules_were_gone", "detail", "another program of the host removed them; they are applied again")
				return
			}
			m.logger.Info("firewall_management_networks_changed", "before", had, "now", now)
		}()
	}
}

// networksChanged tells whether the rules have to be applied again, and for how
// many checks something has been missing.
func networksChanged(had, now []string, gone int) (bool, int) {
	if slices.ContainsFunc(now, func(c string) bool { return !slices.Contains(had, c) }) {
		return true, 0
	}
	if len(now) == len(had) {
		return false, 0
	}
	if gone++; gone < goneAfter {
		return false, gone
	}
	return true, 0
}
