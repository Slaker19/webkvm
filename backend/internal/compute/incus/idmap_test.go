package incus

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

func boolPtr(v bool) *bool    { return &v }
func strPtr(v string) *string { return &v }

func TestIncusBackendAttachDisk_ShiftBindMount(t *testing.T) {
	sock, _ := newFakeLXD3(t, map[string]*api.Instance{"ct1": initialContainer()}, nil)
	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatal(err)
	}

	err = b.AttachDisk("ct1", models.AttachDiskRequest{
		Source: "/srv/shared/media",
		Path:   "/mnt/media",
		Alias:  "media",
		Shift:  true,
	})
	if err != nil {
		t.Fatalf("AttachDisk shift=true failed: %v", err)
	}

	inst, _, err := b.client.GetInstance("ct1")
	if err != nil {
		t.Fatal(err)
	}
	dev := inst.Devices["media"]
	if dev["type"] != "disk" || dev["source"] != "/srv/shared/media" || dev["path"] != "/mnt/media" || dev["shift"] != "true" {
		t.Fatalf("unexpected Incus disk device config: %+v", dev)
	}

	vm, err := b.GetDomain("ct1")
	if err != nil {
		t.Fatal(err)
	}
	var found *models.DiskInfo
	for i := range vm.Disks {
		if vm.Disks[i].Name == "media" {
			found = &vm.Disks[i]
			break
		}
	}
	if found == nil || !found.Shift || found.Path != "/mnt/media" {
		t.Fatalf("DiskInfo readback = %+v, want Shift=true Path=/mnt/media", found)
	}
}

func TestIncusBackendAttachDisk_ShiftValidation(t *testing.T) {
	vmInst := initialContainer()
	vmInst.Name = "vm1"
	vmInst.Type = string(api.InstanceTypeVM)

	sock, _ := newFakeLXD3(t, map[string]*api.Instance{
		"ct1": initialContainer(),
		"vm1": vmInst,
	}, nil)
	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		id   string
		req  models.AttachDiskRequest
	}{
		{
			name: "blank disk without source", id: "ct1", req: models.AttachDiskRequest{Pool: "webkvm-disks", SizeGB: 1},
		}, {
			name: "shift with pool",
			id:   "ct1",
			req:  models.AttachDiskRequest{Pool: "default", Source: "vol1", Shift: true},
		},
		{
			name: "shift without source",
			id:   "ct1",
			req:  models.AttachDiskRequest{Shift: true},
		},
		{
			name: "shift on incus VM",
			id:   "vm1",
			req:  models.AttachDiskRequest{Source: "/srv/shared", Shift: true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := b.AttachDisk(tc.id, tc.req)
			if !errors.Is(err, compute.ErrInvalidInput) {
				t.Fatalf("got err = %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestIncusBackendAttachSharedFolder_Shift(t *testing.T) {
	sock, _ := newFakeLXD3(t, map[string]*api.Instance{"ct1": initialContainer()}, nil)
	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatal(err)
	}

	if err := b.AttachSharedFolder("ct1", "/mnt/pool/share", "docs", false, true); err != nil {
		t.Fatalf("AttachSharedFolder shift=true failed: %v", err)
	}
	inst, _, err := b.client.GetInstance("ct1")
	if err != nil {
		t.Fatal(err)
	}
	dev := inst.Devices["shared-docs"]
	if dev["type"] != "disk" || dev["source"] != "/mnt/pool/share" || dev["path"] != "/mnt/docs" || dev["shift"] != "true" {
		t.Fatalf("unexpected shared folder device: %+v", dev)
	}
	vm, err := b.GetDomain("ct1")
	if err != nil {
		t.Fatal(err)
	}
	if len(vm.SharedFolders) != 1 || !vm.SharedFolders[0].Shift {
		t.Fatalf("SharedFolders = %+v, want Shift=true", vm.SharedFolders)
	}
}

func TestIncusBackendCreateDomain_RawIDMap(t *testing.T) {
	// Serve local image metadata and bridge for CreateDomain without real Incus.
	bridge := findAnyPhysicalBridge()
	if bridge == "" {
		t.Skip("no physical Linux bridge on host for CreateDomain test")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	sock, _ := newFakeLXD3(t, map[string]*api.Instance{}, nil)
	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatal(err)
	}

	// Privileged container + raw.idmap must be rejected.
	_, err = b.CreateDomain(models.CreateVMRequest{
		Name:       "priv-ct",
		Type:       "container",
		Image:      srv.URL + ":ubuntu/24.04",
		Network:    bridge,
		Privileged: boolPtr(true),
		RawIDMap:   "both 1000 1000",
		Scope:      models.MediaScope{Admin: true},
	})
	if !errors.Is(err, compute.ErrInvalidInput) || !strings.Contains(strings.ToLower(err.Error()), "privileged") {
		t.Fatalf("expected privileged rejection, got %v", err)
	}

	// Unprivileged container + valid raw.idmap sets config["raw.idmap"].
	vm, err := b.CreateDomain(models.CreateVMRequest{
		Name:       "unpriv-ct",
		Type:       "container",
		Image:      srv.URL + ":ubuntu/24.04",
		Network:    bridge,
		Privileged: boolPtr(false),
		RawIDMap:   "both 1000 1000\nuid 50-60 500-510",
		Scope:      models.MediaScope{Admin: true},
	})
	if err != nil {
		t.Fatalf("CreateDomain unprivileged with raw.idmap failed: %v", err)
	}
	if vm.RawIDMap != "both 1000 1000\nuid 50-60 500-510" {
		t.Fatalf("vm.RawIDMap = %q", vm.RawIDMap)
	}
	inst, _, err := b.client.GetInstance("unpriv-ct")
	if err != nil || inst == nil || inst.Config["raw.idmap"] != "both 1000 1000\nuid 50-60 500-510" {
		t.Fatalf("created config raw.idmap = %+v, err = %v", inst, err)
	}
}

func TestIncusBackendUpdateDomain_RawIDMapAndPrivilegedRules(t *testing.T) {
	priv := initialContainer()
	priv.Name = "priv-ct"
	priv.Config["security.privileged"] = "true"

	sock, _ := newFakeLXD3(t, map[string]*api.Instance{
		"ct1":     initialContainer(),
		"priv-ct": priv,
	}, nil)
	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatal(err)
	}

	// Setting raw.idmap on an already privileged container fails clearly.
	_, err = b.UpdateDomain("priv-ct", models.UpdateVMRequest{
		RawIDMap: strPtr("both 1000 1000"),
	})
	if !errors.Is(err, compute.ErrInvalidInput) || !strings.Contains(strings.ToLower(err.Error()), "privileged") {
		t.Fatalf("expected privileged rejection, got %v", err)
	}

	// Disabling privileged and setting raw.idmap together succeeds.
	vm, err := b.UpdateDomain("priv-ct", models.UpdateVMRequest{
		Privileged: boolPtr(false),
		RawIDMap:   strPtr("both 1000 1000"),
	})
	if err != nil {
		t.Fatalf("UpdateDomain unprivilege+raw.idmap failed: %v", err)
	}
	if vm.Privileged || vm.RawIDMap != "both 1000 1000" {
		t.Fatalf("unexpected vm after update: %+v", vm)
	}

	// Setting raw.idmap on unprivileged ct1 succeeds.
	vm, err = b.UpdateDomain("ct1", models.UpdateVMRequest{
		RawIDMap: strPtr("gid 1000-1010 2000-2010"),
	})
	if err != nil {
		t.Fatalf("UpdateDomain set raw.idmap failed: %v", err)
	}
	if vm.RawIDMap != "gid 1000-1010 2000-2010" {
		t.Fatalf("vm.RawIDMap = %q", vm.RawIDMap)
	}

	// Trying to mark ct1 privileged while raw.idmap is still set fails clearly.
	_, err = b.UpdateDomain("ct1", models.UpdateVMRequest{
		Privileged: boolPtr(true),
		Scope:      models.MediaScope{Admin: true},
	})
	if !errors.Is(err, compute.ErrInvalidInput) || !strings.Contains(strings.ToLower(err.Error()), "raw.idmap") {
		t.Fatalf("expected rejection when enabling privileged with raw.idmap set, got %v", err)
	}

	// Clearing raw.idmap with empty string deletes the key.
	vm, err = b.UpdateDomain("ct1", models.UpdateVMRequest{
		RawIDMap: strPtr(""),
	})
	if err != nil {
		t.Fatalf("UpdateDomain clear raw.idmap failed: %v", err)
	}
	if vm.RawIDMap != "" {
		t.Fatalf("expected cleared RawIDMap, got %q", vm.RawIDMap)
	}
	inst, _, _ := b.client.GetInstance("ct1")
	if _, exists := inst.Config["raw.idmap"]; exists {
		t.Fatalf("expected raw.idmap key deleted from Incus config, got %q", inst.Config["raw.idmap"])
	}
}

// Keep unused os/filepath check clean in case tests expand.
var _ = os.DevNull
var _ = filepath.Join

func TestContainerCableToggleRejectedBeforeDaemonCall(t *testing.T) {
	state := "down"
	err := (&IncusBackend{}).UpdateNetworkIface("ct1", "eth0", models.UpdateNetIfaceRequest{LinkState: &state})
	if !errors.Is(err, compute.ErrInvalidInput) {
		t.Fatal(err)
	}
}
