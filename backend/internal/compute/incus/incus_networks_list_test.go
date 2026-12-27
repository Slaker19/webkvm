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
		bridge("virbr0", false), bridge("docker0", false), bridge("br-1a2b3c4d5e6f", false),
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
	// Native Incus networks include unmanaged Linux bridges (they can be
	// used as parent); Docker's own bridges stay out.
	want := []string{"virbr0", "incusbr0", "casa"}
	if len(names) != len(want) {
		t.Fatalf("networks = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("networks = %v, want %v", names, want)
		}
	}
}
