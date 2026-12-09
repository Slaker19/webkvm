package api

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type startupBackend struct {
	compute.Backend
	vms     []models.VM
	readErr error
	starts  int
}

func (b *startupBackend) GetDomain(id string) (models.VM, error) {
	if b.readErr != nil {
		return models.VM{}, b.readErr
	}
	for _, vm := range b.vms {
		if vm.ID == id {
			return vm, nil
		}
	}
	return models.VM{}, compute.ErrNotFound
}

func (b *startupBackend) ListDomains() ([]models.VM, error) { return b.vms, nil }

func (b *startupBackend) StartDomain(id string) error {
	b.starts++
	for i := range b.vms {
		if b.vms[i].ID == id {
			b.vms[i].State = models.VMStateRunning
		}
	}
	return nil
}

func TestWorkloadStarterReadsCurrentPolicy(t *testing.T) {
	_, users := setupSchedHandler(t, &fakeSchedBackend{}, nil)
	be := &startupBackend{vms: []models.VM{
		{ID: "target", OwnerID: "op", State: models.VMStateShutoff, VCPUs: 2, RAMMB: 512,
			Disks: []models.DiskInfo{{Pool: "disks", SizeGB: 4}}},
		{ID: "active", OwnerID: "op", State: models.VMStatePaused, VCPUs: 2, RAMMB: 512},
	}}
	start := NewWorkloadStarter(be, users).Start // callback bound before the policy changes
	try := func(want string) {
		t.Helper()
		if err := start("target"); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("start error = %v, want %q", err, want)
		}
		if be.starts != 0 {
			t.Fatal("denied start reached compute backend")
		}
	}

	be.vms[0].Template = true
	try("marked as a template")
	be.vms[0].Template = false

	be.readErr = errors.New("workload lookup failed")
	try("workload lookup failed")
	be.readErr = nil

	for _, tc := range []struct {
		quota models.Quota
		want  string
	}{
		{models.Quota{MaxVCPUs: 3}, "vCPUs (running)"},
		{models.Quota{MaxRAMMB: 900}, "MB RAM (running)"},
		{models.Quota{MaxDiskGB: 3}, "disk (global)"},
		{models.Quota{PoolQuotas: map[string]int{"disks": 3}}, "disk on pool"},
	} {
		if _, err := users.Update("op", models.UpdateUserRequest{Quota: &tc.quota}); err != nil {
			t.Fatal(err)
		}
		try(tc.want)
	}

	if _, err := users.Update("op", models.UpdateUserRequest{
		Quota: &models.Quota{MaxVCPUs: 4, MaxRAMMB: 1024, MaxDiskGB: 4},
	}); err != nil {
		t.Fatal(err)
	}
	if err := start("target"); err != nil || be.starts != 1 {
		t.Fatalf("within quota: start returned %v with %d backend starts", err, be.starts)
	}
}

func TestWorkloadStarterSerializesQuotaCheckAndStart(t *testing.T) {
	_, users := setupSchedHandler(t, &fakeSchedBackend{}, nil)
	if _, err := users.Update("op", models.UpdateUserRequest{Quota: &models.Quota{MaxVCPUs: 1}}); err != nil {
		t.Fatal(err)
	}
	be := &startupBackend{vms: []models.VM{
		{ID: "first", OwnerID: "op", VCPUs: 1, State: models.VMStateShutoff},
		{ID: "second", OwnerID: "op", VCPUs: 1, State: models.VMStateShutoff},
	}}
	starter := NewWorkloadStarter(be, users)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"first", "second"} {
		wg.Go(func() { errs <- starter.Start(id) })
	}
	wg.Wait()
	close(errs)
	var denied int
	for err := range errs {
		if err == nil {
			continue
		}
		if !strings.Contains(err.Error(), "vCPUs (running)") {
			t.Fatal(err)
		}
		denied++
	}
	if be.starts != 1 || denied != 1 {
		t.Fatalf("backend starts = %d, quota denials = %d, want one each", be.starts, denied)
	}
}
