package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type startupBackend struct {
	compute.Backend
	mu      sync.Mutex
	vms     []models.VM
	readErr error
	starts  int
}

func (b *startupBackend) GetDomain(id string) (models.VM, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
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

func (b *startupBackend) ListDomains() ([]models.VM, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.vms), nil
}

func (b *startupBackend) StartDomain(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.starts++
	for i := range b.vms {
		if b.vms[i].ID == id {
			b.vms[i].State = models.VMStateRunning
		}
	}
	return nil
}

// Without its cloud-init a guest boots with no user and no network, and it does
// not look for them again.
func TestStartWaitsForTheVMToBeCreated(t *testing.T) {
	be := &startupBackend{vms: []models.VM{{ID: "uuid", Name: "nueva", State: models.VMStateShutoff}}}
	h := &Handler{workloadStarter: NewWorkloadStarter(be, nil)}
	first, second := h.workloadStarter.Creating("nueva"), h.workloadStarter.Creating("nueva")
	first()
	first()
	err := h.workloadStarter.Start("uuid")
	w := httptest.NewRecorder()
	h.vmActionErr(w, err, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "vm_being_created") || be.starts != 0 {
		t.Fatalf("start of a VM being created: %d %s, %d starts", w.Code, w.Body, be.starts)
	}
	second()
	if err := h.workloadStarter.Start("uuid"); err != nil || be.starts != 1 {
		t.Fatalf("start of a VM that is ready: %v, %d starts", err, be.starts)
	}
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

// blockingBackend blocks the calls whose workload ID has a channel until it
// is closed, and records what reached the hypervisor.
type blockingBackend struct {
	compute.Backend
	mu         sync.Mutex
	vms        []models.VM
	blockGet   map[string]chan struct{}
	blockStart map[string]chan struct{}
	started    []string
}

func (b *blockingBackend) GetDomain(id string) (models.VM, error) {
	if c := b.blockGet[id]; c != nil {
		<-c
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, vm := range b.vms {
		if vm.ID == id {
			return vm, nil
		}
	}
	return models.VM{}, compute.ErrNotFound
}

func (b *blockingBackend) ListDomains() ([]models.VM, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.vms, nil
}

func (b *blockingBackend) StartDomain(id string) error {
	b.mu.Lock()
	b.started = append(b.started, id)
	b.mu.Unlock()
	if c := b.blockStart[id]; c != nil {
		<-c
	}
	return nil
}

func (b *blockingBackend) startedIDs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.started)
}

func waitIdle(t *testing.T, s *WorkloadStarter) {
	t.Helper()
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.inflight) == 0
	})
}

func TestWorkloadStarterHungStartDoesNotBlockOthers(t *testing.T) {
	_, users := setupSchedHandler(t, &fakeSchedBackend{}, nil)
	if _, err := users.Update("op", models.UpdateUserRequest{Quota: &models.Quota{MaxVCPUs: 2}}); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	be := &blockingBackend{
		vms: []models.VM{
			{ID: "hung", OwnerID: "op", VCPUs: 1, State: models.VMStateShutoff},
			{ID: "same-owner", OwnerID: "op", VCPUs: 1, State: models.VMStateShutoff},
			{ID: "over-quota", OwnerID: "op", VCPUs: 1, State: models.VMStateShutoff},
			{ID: "unowned", State: models.VMStateShutoff},
		},
		blockStart: map[string]chan struct{}{"hung": release, "same-owner": release},
	}
	s := NewWorkloadStarter(be, users)
	s.timeout = 50 * time.Millisecond

	err := s.Start("hung")
	if err == nil || !strings.Contains(err.Error(), "may still complete") {
		t.Fatalf("hung start error = %v, want the 'may still complete' timeout", err)
	}
	if err := s.Start("unowned"); err != nil {
		t.Fatalf("unowned workload blocked by a hung start: %v", err)
	}
	// The second vCPU of the quota is still free, the third is not: the hung
	// start counts as running even though the backend lists it as shut off.
	if err := s.Start("same-owner"); err == nil || !strings.Contains(err.Error(), "may still complete") {
		t.Fatalf("same owner start = %v, want it to reach the backend", err)
	}
	if err := s.Start("over-quota"); err == nil || !strings.Contains(err.Error(), "vCPUs (running)") {
		t.Fatalf("quota ignored the in-flight starts: %v", err)
	}

	var policyErr *startupPolicyError
	if err := s.Start("hung"); !errors.As(err, &policyErr) {
		t.Fatalf("duplicate start = %v, want a conflict", err)
	}
	close(release)
	waitIdle(t, s)
	if got := be.startedIDs(); !slices.Equal(got, []string{"hung", "unowned", "same-owner"}) {
		t.Fatalf("backend starts = %v", got)
	}
}

func TestWorkloadStarterNeverStartsAfterReportingNotSent(t *testing.T) {
	release := make(chan struct{})
	be := &blockingBackend{
		vms:      []models.VM{{ID: "slow", State: models.VMStateShutoff}},
		blockGet: map[string]chan struct{}{"slow": release},
	}
	s := NewWorkloadStarter(be, nil)
	s.timeout = 30 * time.Millisecond

	err := s.Start("slow")
	if err == nil || !strings.Contains(err.Error(), "was not sent") {
		t.Fatalf("error = %v, want the 'was not sent' timeout", err)
	}
	close(release)
	waitIdle(t, s)
	if got := be.startedIDs(); len(got) != 0 {
		t.Fatalf("backend starts = %v after the request was reported as not sent", got)
	}
	if err := s.Start("slow"); err != nil {
		t.Fatalf("retry after recovery: %v", err)
	}
}

func TestWorkloadStarterRecoversFromBackendPanic(t *testing.T) {
	// The embedded nil Backend panics on GetDomain.
	s := NewWorkloadStarter(struct{ compute.Backend }{}, nil)
	if err := s.Start("x"); err == nil || !strings.Contains(err.Error(), "internal error") {
		t.Fatalf("error = %v, want the recovered panic", err)
	}
	waitIdle(t, s)
}
