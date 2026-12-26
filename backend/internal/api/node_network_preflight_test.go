package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/netprofiles"
	"webkvm/internal/nodes"
)

func TestEvacuationNetworkPreflight(t *testing.T) {
	for _, tc := range []struct {
		name, links, output, warning, skipped string
		profile, sshError                     bool
	}{
		{name: "present", profile: true, output: `[{"ifname":"br0","vlans":[{"vlan":20}]}]`},
		{name: "vlan missing continues", profile: true, output: `port vlan ids
br0 1 PVID Egress Untagged`, skipped: "network vlan 20 missing on dst-node"},
		{name: "bridge missing continues", profile: true, links: "1: other: <UP> mtu 1500\n    bridge vlan_filtering 1\n", output: `[]`, skipped: "network bridge br0 missing on dst-node"},
		{name: "mtu mismatch continues", profile: true, links: "1: br0: <UP> mtu 9000\n    bridge vlan_filtering 1\n", output: `[{"ifname":"br0","vlans":[{"vlan":20}]}]`, skipped: "network bridge br0 mtu mismatch on dst-node (expected 1500, got 9000)"},
		{name: "no profile"},
		{name: "ssh failure", profile: true, sshError: true, warning: "network preflight: cannot inspect dst-node"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mig := &fakeMigrator{}
			h, src, dst := evacuateFixture(t, nil, mig)
			if tc.profile {
				store, err := h.networkProfileStore()
				if err != nil {
					t.Fatal(err)
				}
				if err := store.Save(netprofiles.Profile{Name: "br0", Bridge: "br0", VLAN: 20, MTU: 1500, Mode: "bridge"}); err != nil {
					t.Fatal(err)
				}
			}
			h.evacNetworkSource = func(_ context.Context, _ nodes.Node, id string) (models.VM, []models.Network, error) {
				if id == "second" {
					return models.VM{Networks: []models.NetIface{{Type: "bridge", Source: "other"}}}, nil, nil
				}
				return models.VM{Networks: []models.NetIface{{Type: "bridge", Source: "br0"}}}, nil, nil
			}
			h.evacRemoteRun = func(_ context.Context, host, command string) (string, error) {
				if host != dst.Name || command != evacuationNetworkCommand {
					t.Fatalf("unexpected probe %q %q", host, command)
				}
				if tc.sshError {
					return "", errors.New("ssh unavailable")
				}
				links := tc.links
				if links == "" {
					links = "1: br0: <BROADCAST> mtu 1500 state UP\n    bridge vlan_filtering 1\n"
				}
				return links + tc.output, nil
			}
			em := h.evacuationManager()
			em.start(&evacuationRecord{NodeID: src.ID, Status: "running"})
			plan := nodeDrainPlan{VMs: []nodeDrainVM{
				{ID: "first", Name: "first", Migratable: true, Action: "live_migrate"},
				{ID: "second", Name: "second", Migratable: true, Action: "live_migrate"},
			}}
			result, err := h.runEvacuation(em, context.Background(), mig, src, dst, plan, false, 2)
			if err != nil {
				t.Fatal(err)
			}
			rec := result.(evacuationRecord)
			if tc.skipped != "" {
				if len(rec.Skipped) != 1 || rec.Skipped[0].Error != tc.skipped || len(rec.Migrated) != 1 || rec.Migrated[0].ID != "second" {
					t.Fatalf("unexpected result: %+v", rec)
				}
			} else if len(rec.Migrated) != 2 {
				t.Fatalf("unexpected result: %+v", rec)
			}
			if tc.name == "no profile" && len(rec.Migrated[0].Warnings) != 0 {
				t.Fatalf("a warning about nothing: %+v", rec.Migrated)
			}
			if tc.warning != "" && (len(rec.Migrated[0].Warnings) == 0 || !strings.Contains(rec.Migrated[0].Warnings[0], tc.warning)) {
				t.Fatalf("warning missing: %+v", rec.Migrated)
			}
		})
	}
}

func TestNetworkPreflightDifferences(t *testing.T) {
	h, src, dst := evacuateFixture(t, nil, &fakeMigrator{})
	store, err := h.networkProfileStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(netprofiles.Profile{Name: "br0", Bridge: "br0", MTU: 1500, Mode: "bridge"}); err != nil {
		t.Fatal(err)
	}
	h.evacNetworkSource = func(context.Context, nodes.Node, string) (models.VM, []models.Network, error) {
		return models.VM{Networks: []models.NetIface{{Type: "network", Network: "lan"}}}, []models.Network{{Name: "lan", Bridge: "br0"}}, nil
	}
	for _, tc := range []struct{ links, want string }{
		{"1: other: <UP> mtu 1500\n    bridge vlan_filtering 1\n", "network bridge br0 missing on dst-node"},
		{"1: br0: <UP> mtu 9000\n    bridge vlan_filtering 1\n", "network bridge br0 mtu mismatch on dst-node (expected 1500, got 9000)"},
	} {
		h.evacRemoteRun = func(context.Context, string, string) (string, error) { return tc.links + "[]", nil }
		got, warnings := h.evacuationNetworkPreflight(context.Background(), src, dst, "vm")
		if got != tc.want || len(warnings) != 0 {
			t.Fatalf("got %q, warnings %v; want %q", got, warnings, tc.want)
		}
	}
}
