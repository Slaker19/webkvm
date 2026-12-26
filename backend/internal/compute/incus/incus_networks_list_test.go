package incus

import (
	"testing"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

type networkListStub struct {
	incus.InstanceServer
	nets []api.Network
}

func (s networkListStub) GetNetworks() ([]api.Network, error) { return s.nets, nil }

// On a clean Fedora the network of libvirt was offered as a layer 2 switch.
func TestListNetworksLeavesTheBridgesOfOthersOut(t *testing.T) {
	bridge := func(name string, managed bool) api.Network {
		return api.Network{Name: name, Type: "bridge", Managed: managed}
	}
	b := &IncusBackend{client: networkListStub{nets: []api.Network{
		{Name: "eth0", Type: "physical"},
		bridge("virbr0", false), bridge("docker0", false), bridge("br-1a2b3c", false),
		bridge("incusbr0", true), bridge("casa", false),
	}}}
	nets, err := b.ListNetworks()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, n := range nets {
		names = append(names, n.Name)
	}
	if len(names) != 2 || names[0] != "incusbr0" || names[1] != "casa" {
		t.Errorf("networks = %v", names)
	}
}
