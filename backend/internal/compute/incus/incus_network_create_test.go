package incus

import (
	"errors"
	"testing"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type existingNetworkClientStub struct {
	incus.InstanceServer
}

func (existingNetworkClientStub) GetNetwork(name string) (*api.Network, string, error) {
	return &api.Network{Name: name}, "", nil
}

func TestIncusCreateNetworkDuplicateWrapsErrNetworkExists(t *testing.T) {
	b := &IncusBackend{client: existingNetworkClientStub{}}
	for _, req := range []models.CreateNetworkRequest{
		{Name: "dup-br", Kind: "isolated"},
		{Name: "dup-nat", Kind: "nat", CIDR: "10.99.1.0/24"},
		{Name: "dup-mv", Kind: "direct", Interface: "eth0"},
	} {
		_, err := b.CreateNetwork(req)
		if !errors.Is(err, compute.ErrNetworkExists) {
			t.Fatalf("CreateNetwork(%s, kind=%s) error = %v, want ErrNetworkExists (mapped to HTTP 409)", req.Name, req.Kind, err)
		}
	}
}
