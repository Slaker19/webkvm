package api

import (
	"reflect"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type networkUsersCompute struct{ compute.Backend }

func (networkUsersCompute) ListNetworks() ([]models.Network, error) {
	return []models.Network{
		{Name: "nat1", Backend: "libvirt", Bridge: "virbr3"},
		{Name: "lan", Backend: "incus", Bridge: "eth0", Type: "macvlan"},
		{Name: "free", Backend: "libvirt", Bridge: "virbr4"},
	}, nil
}

func (networkUsersCompute) ListDomains() ([]models.VM, error) {
	return []models.VM{
		{Name: "vm", Networks: []models.NetIface{{Network: "eth0", Source: "eth0"}, {Network: "nat1", Source: "nat1"}}},
		{Name: "ct", Networks: []models.NetIface{{Network: "virbr3", Source: "virbr3"}}},
		{Name: "ct2", Networks: []models.NetIface{{Network: "lan", Source: "lan"}}},
	}, nil
}

func TestNetworkUsers(t *testing.T) {
	h := &Handler{compute: networkUsersCompute{}}
	for id, want := range map[string][]string{"nat1": {"vm", "ct"}, "lan": {"ct2"}, "free": nil} {
		if got, err := h.networkUsers(id); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: users = %v, %v; want %v", id, got, err, want)
		}
	}
}
