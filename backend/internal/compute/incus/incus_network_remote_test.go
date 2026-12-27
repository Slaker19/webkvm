package incus

import (
	"errors"
	"testing"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

type remoteNetworkClientStub struct {
	incus.InstanceServer
	apiNetwork api.Network
	err        error
}

func (remoteNetworkClientStub) GetNetwork(name string) (*api.Network, string, error) {
	return nil, "", errors.New("unexpected network lookup")
}

type selectedRemoteNetworkClient struct {
	remoteNetworkClientStub
	name string
}

func (c selectedRemoteNetworkClient) GetNetwork(name string) (*api.Network, string, error) {
	if c.err != nil {
		return nil, "", c.err
	}
	if name != c.name {
		return nil, "", errors.New("unexpected network name")
	}
	return &c.apiNetwork, "etag", nil
}

func TestRemoteIncusBridgeForNetworkUsesTargetIncusNetwork(t *testing.T) {
	b := &IncusBackend{
		client: selectedRemoteNetworkClient{
			remoteNetworkClientStub: remoteNetworkClientStub{apiNetwork: api.Network{Name: "remote-bridge", Type: "bridge"}},
			name:                    "remote-bridge",
		},
		socketPath: "",
	}
	got, err := b.bridgeForNetwork("remote-bridge")
	if err != nil || got != "remote-bridge" {
		t.Fatalf("bridgeForNetwork() = %q, %v", got, err)
	}
}

func TestRemoteIncusBridgeRequiresExplicitNetwork(t *testing.T) {
	b := &IncusBackend{client: selectedRemoteNetworkClient{}, socketPath: ""}
	if _, err := b.bridgeForNetwork(""); err == nil {
		t.Fatal("remote Incus creation without a selected network should fail closed")
	}
}

func TestRemoteIncusBridgeRejectsNonBridgeNetwork(t *testing.T) {
	b := &IncusBackend{
		client: selectedRemoteNetworkClient{
			remoteNetworkClientStub: remoteNetworkClientStub{apiNetwork: api.Network{Name: "ovn0", Type: "ovn"}},
			name:                    "ovn0",
		},
		socketPath: "",
	}
	if _, err := b.bridgeForNetwork("ovn0"); err == nil {
		t.Fatal("non-bridge Incus network should not be attached as a Linux bridge")
	}
}

func TestManagedMacvlanKeepsNetworkIdentity(t *testing.T) {
	n := api.Network{Name: "qa-lan", Type: "macvlan", Managed: true}
	n.Config = map[string]string{"parent": "eth0"}
	b := &IncusBackend{client: selectedRemoteNetworkClient{remoteNetworkClientStub: remoteNetworkClientStub{apiNetwork: n}, name: n.Name}}
	d, err := b.incusNICForNetwork(n.Name, "eth0", nil)
	if err != nil || d["network"] != n.Name || d["parent"] != "" || d["nictype"] != "" {
		t.Fatalf("device %v, error %v", d, err)
	}
	var inst api.Instance
	inst.ExpandedDevices = map[string]map[string]string{"eth0": d}
	if got := instanceToVM(&inst).Networks[0].Network; got != n.Name {
		t.Fatalf("inventory network = %q", got)
	}
}
