package api

import (
	"net/http"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

// reservationProbe records whether the caller holds a disk reservation at
// the moment the backend starts creating the VM.
type reservationProbe struct {
	h     *Handler
	owner string
	saw   bool
}

func (p *reservationProbe) note() {
	p.saw = len(p.h.reservations.Usage(p.owner)) > 0
}

type probeCreateBackend struct {
	*createContainerBackend
	*reservationProbe
}

func (b *probeCreateBackend) CreateDomain(req models.CreateVMRequest) (models.VM, error) {
	b.note()
	return b.createContainerBackend.CreateDomain(req)
}

type probeExistingDiskBackend struct {
	*existingDiskQuotaBackend
	*reservationProbe
}

func (b *probeExistingDiskBackend) CreateDomain(req models.CreateVMRequest) (models.VM, error) {
	b.note()
	return b.existingDiskQuotaBackend.CreateDomain(req)
}

// Both creation paths must hold the reservation while the backend works, so
// two concurrent creations cannot pass the same quota check. The second half
// of each case checks that the reservation is released afterwards.
func TestCreateVMReservesDiskQuota(t *testing.T) {
	t.Run("new disk", func(t *testing.T) {
		h, base := newCreateContainerHarness(t, models.Quota{MaxDiskGB: 20})
		h.reservations = newQuotaReservations()
		probe := &reservationProbe{h: h, owner: "carol"}
		h.compute = &probeCreateBackend{createContainerBackend: base, reservationProbe: probe}

		rec := postCreateVM(t, h, models.CreateVMRequest{
			Name: "vm1", Image: "images:debian/12", DiskGB: 5,
		}, "carol", models.RoleOperator)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		if !probe.saw {
			t.Fatal("no disk reservation held while the VM was being created")
		}
		if held := h.reservations.Usage("carol"); len(held) != 0 {
			t.Fatalf("reservation leaked after the creation: %v", held)
		}
	})

	t.Run("existing disk", func(t *testing.T) {
		h, base := newCreateContainerHarness(t, models.Quota{MaxDiskGB: 20})
		h.reservations = newQuotaReservations()
		probe := &reservationProbe{h: h, owner: "carol"}
		disk := &existingDiskQuotaBackend{createContainerBackend: base, size: 5 << 30}
		h.compute = &probeExistingDiskBackend{existingDiskQuotaBackend: disk, reservationProbe: probe}
		allowed := []string{"webkvm-disks"}
		if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
			t.Fatal(err)
		}
		store, err := volumes.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Set("webkvm-disks", "disk.qcow2", volumes.Owner{Owner: "carol"}); err != nil {
			t.Fatal(err)
		}
		h.volumeOwners = store

		rec := postCreateVM(t, h, models.CreateVMRequest{
			Name: "vm2", ExistingDiskPool: "webkvm-disks", ExistingDiskName: "disk.qcow2",
		}, "carol", models.RoleOperator)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		if !probe.saw {
			t.Fatal("no disk reservation held while the VM was being created")
		}
		if held := h.reservations.Usage("carol"); len(held) != 0 {
			t.Fatalf("reservation leaked after the creation: %v", held)
		}
	})
}

// A backend built without the reservation ledger must still enforce the
// quota instead of skipping it.
func TestReserveDiskQuotaWithoutLedgerFailsClosed(t *testing.T) {
	h, _ := newCreateContainerHarness(t, models.Quota{MaxDiskGB: 10})
	if h.reservations != nil {
		t.Fatal("test expects no ledger")
	}
	if _, err := h.reserveDiskQuota("carol", map[string]int64{"webkvm-disks": 20}); err == nil {
		t.Fatal("quota was not enforced without a reservation ledger")
	}
	if _, err := h.reserveDiskQuota("carol", map[string]int64{"webkvm-disks": 5}); err != nil {
		t.Fatalf("a request that fits was rejected: %v", err)
	}
}
