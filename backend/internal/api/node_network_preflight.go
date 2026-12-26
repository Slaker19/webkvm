package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"webkvm/internal/models"
	"webkvm/internal/netprofiles"
	"webkvm/internal/netstore"
	"webkvm/internal/nodes"
)

const evacuationNetworkCommand = "ip -d link show; bridge -j vlan show 2>/dev/null || bridge vlan show"

func (h *Handler) evacuationNetworkPreflight(ctx context.Context, src, dst nodes.Node, id string) (string, []string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var vm models.VM
	var networks []models.Network
	var err error
	if h.evacNetworkSource != nil {
		vm, networks, err = h.evacNetworkSource(ctx, src, id)
	} else {
		op, release, openErr := h.operatorFor(src.Name)
		if openErr != nil || op == nil {
			return "", []string{"network preflight: source unavailable"}
		}
		defer release()
		vm, err = op.GetDomain(id)
		if err == nil {
			if lister, ok := op.(interface {
				ListNetworks() ([]models.Network, error)
			}); ok {
				networks, err = lister.ListNetworks()
			}
		}
	}
	if err != nil {
		return "", []string{"network preflight: source network information unavailable"}
	}
	if h.cfg == nil {
		return "", []string{"network preflight: profiles unavailable"}
	}
	store, err := h.networkProfileStore()
	if err != nil {
		return "", []string{"network preflight: profiles unavailable"}
	}
	var profiles []netprofiles.Profile
	var warnings []string
	seen := map[string]bool{}
	for _, nic := range vm.Networks {
		bridge := nic.Source
		if bridge == "" && nic.Type == "network" {
			for _, network := range networks {
				if network.Name == nic.Network {
					bridge = network.Bridge
					break
				}
			}
		}
		if bridge == "" {
			warnings = append(warnings, fmt.Sprintf("network preflight: cannot resolve bridge for %s", nic.Network))
			continue
		}
		if seen[bridge] {
			continue
		}
		seen[bridge] = true
		// Without a profile there is nothing to compare. The migration itself
		// looks whether the destination has the network.
		if p, ok := store.Get(bridge); ok && p.Bridge == bridge {
			profiles = append(profiles, p)
		}
	}
	if len(profiles) == 0 {
		return "", warnings
	}
	run := h.remoteRun
	if h.evacRemoteRun != nil {
		run = h.evacRemoteRun
	}
	raw, err := run(ctx, dst.Name, evacuationNetworkCommand)
	if err != nil {
		return "", append(warnings, fmt.Sprintf("network preflight: cannot inspect %s", dst.Name))
	}
	runner, err := splitNetworkProbe(raw)
	if err != nil {
		return "", append(warnings, fmt.Sprintf("network preflight: cannot inspect %s", dst.Name))
	}
	observed, err := netprofiles.Probe(ctx, runner, dst.Name, &netstore.Store{})
	if err != nil {
		return "", append(warnings, fmt.Sprintf("network preflight: cannot inspect %s", dst.Name))
	}
	for _, p := range profiles {
		for _, difference := range netprofiles.Diff(p, observed) {
			switch difference.Type {
			case netprofiles.BridgeMissing:
				return fmt.Sprintf("network bridge %s missing on %s", p.Bridge, dst.Name), warnings
			case netprofiles.VLANMissing:
				return fmt.Sprintf("network vlan %d missing on %s", p.VLAN, dst.Name), warnings
			case netprofiles.MTUMismatch:
				return fmt.Sprintf("network bridge %s mtu mismatch on %s (expected %d, got %d)", p.Bridge, dst.Name, p.MTU, observed.Links[p.Bridge].MTU), warnings
			}
		}
	}
	return "", warnings
}

type networkProbeOutput struct{ links, vlans []byte }

func (p networkProbeOutput) Run(_ context.Context, name string, _ ...string) ([]byte, error) {
	if name == "ip" {
		return p.links, nil
	}
	return p.vlans, nil
}

func (p networkProbeOutput) RunWithTimeout(name string, _ time.Duration, args ...string) ([]byte, error) {
	return p.Run(context.Background(), name, args...)
}

func splitNetworkProbe(raw string) (networkProbeOutput, error) {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			return networkProbeOutput{[]byte(strings.Join(lines[:i], "\n")), []byte(strings.Join(lines[i:], "\n"))}, nil
		}
		if strings.HasPrefix(trimmed, "port") && strings.Contains(trimmed, "vlan") {
			vlans, err := textVLANs(lines[i+1:])
			return networkProbeOutput{[]byte(strings.Join(lines[:i], "\n")), vlans}, err
		}
	}
	return networkProbeOutput{}, fmt.Errorf("missing VLAN output")
}

func textVLANs(lines []string) ([]byte, error) {
	type vlan struct {
		VLAN int `json:"vlan"`
		End  int `json:"vlanEnd,omitempty"`
	}
	type entry struct {
		IfName string `json:"ifname"`
		VLANs  []vlan `json:"vlans"`
	}
	var entries []entry
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		value := fields[0]
		if _, err := strconv.Atoi(strings.SplitN(value, "-", 2)[0]); err != nil {
			entries = append(entries, entry{IfName: value})
			if len(fields) < 2 {
				continue
			}
			value = fields[1]
		}
		if len(entries) == 0 {
			return nil, fmt.Errorf("VLAN without interface")
		}
		parts := strings.Split(value, "-")
		start, err := strconv.Atoi(parts[0])
		if err != nil || len(parts) > 2 {
			return nil, fmt.Errorf("invalid VLAN")
		}
		v := vlan{VLAN: start}
		if len(parts) == 2 {
			v.End, err = strconv.Atoi(parts[1])
			if err != nil {
				return nil, err
			}
		}
		entries[len(entries)-1].VLANs = append(entries[len(entries)-1].VLANs, v)
	}
	if entries == nil {
		entries = []entry{}
	}
	return json.Marshal(entries)
}
