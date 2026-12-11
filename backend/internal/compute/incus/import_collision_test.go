package incus

import (
	"errors"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/compute"
)

func TestImportInstanceExists(t *testing.T) {
	sock, _ := newFakeLXD3(t, map[string]*api.Instance{"ct1": initialContainer()}, nil)
	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = b.ImportDomain("/nonexistent/backup.tar", "ct1", "", compute.ImportOpts{})
	if !errors.Is(err, compute.ErrInstanceExists) {
		t.Fatalf("got %v, want ErrInstanceExists", err)
	}
}
