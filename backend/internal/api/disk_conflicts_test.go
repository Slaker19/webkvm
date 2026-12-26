package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

func TestDiskConflictsCarryACode(t *testing.T) {
	for err, code := range map[error]string{
		compute.ErrDisksBusy:          "vm_disks_busy",
		compute.ErrHasLinkedClones:    "vm_has_linked_clones",
		compute.ErrSourceAutostarts:   "vm_autostarts",
		compute.ErrHasSnapshotsToMove: "vm_has_snapshots",
		errVMExpired:                  "vm_expired",
		errVMIsTemplate:               "vm_is_template",
	} {
		err = &startupPolicyError{fmt.Errorf("%w: clone.qcow2", err)}
		rec := httptest.NewRecorder()
		(&Handler{}).vmActionErr(rec, err, nil)
		var body struct{ Code, Error string }
		if json.Unmarshal(rec.Body.Bytes(), &body) != nil || rec.Code != http.StatusConflict ||
			body.Code != code || body.Error != err.Error() {
			t.Errorf("%v: %d %s", err, rec.Code, rec.Body)
		}
		if got := codeOf(fmt.Errorf("failed creating web-01: %w", err)); got != code {
			t.Errorf("job failing with %v has code %q", err, got)
		}
	}
}

// diskBackend is a host with one instance.
type diskBackend struct {
	compute.Backend
	vm        models.VM
	snapshots []models.Snapshot

	mu       sync.Mutex
	cloned   []models.CloneVMRequest
	started  []string
	startErr map[string]error
	moved    []string
}

func (b *diskBackend) GetDomain(id string) (models.VM, error) {
	if id == b.vm.ID {
		return b.vm, nil
	}
	return models.VM{ID: id, Name: id, State: models.VMStateShutoff}, nil
}
func (b *diskBackend) DomainExists(string) (bool, error)                         { return false, nil }
func (b *diskBackend) ListSnapshots(string) ([]models.Snapshot, error)           { return b.snapshots, nil }
func (b *diskBackend) DiskPoolName() string                                      { return "disks" }
func (b *diskBackend) ListDomains() ([]models.VM, error)                         { return []models.VM{b.vm}, nil }
func (b *diskBackend) GetVMMeta(string) (models.VMMeta, error)                   { return models.VMMeta{}, nil }
func (b *diskBackend) ListStorageVolumes(string) ([]models.StorageVolume, error) { return nil, nil }
func (b *diskBackend) UpdateVMMeta(string, models.VMMetaUpdate) (models.VMMeta, error) {
	return models.VMMeta{}, nil
}
func (b *diskBackend) ListStoragePools() ([]models.StoragePool, error) {
	return []models.StoragePool{
		{Name: "disks", Purpose: compute.PoolPurposeDisk},
		{Name: "containers", Purpose: compute.PoolPurposeContainer},
	}, nil
}
func (b *diskBackend) CloneDomain(_ string, req models.CloneVMRequest) (models.VM, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cloned = append(b.cloned, req)
	return models.VM{ID: req.Name, Name: req.Name}, nil
}
func (b *diskBackend) StartDomain(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.started = append(b.started, id)
	return b.startErr[id]
}
func (b *diskBackend) MoveDomainStorage(id, pool string, _ func(float64, string), _ func([]models.VolumeRelocation) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.moved = append(b.moved, id+">"+pool)
	return nil
}

func post(handler http.HandlerFunc, id, user, role, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("X-User", user)
	req.Header.Set("X-Role", role)
	rec := httptest.NewRecorder()
	handler(rec, withVMID(req, id))
	return rec
}

// finishedJob waits for the job that a handler answered with.
func finishedJob(t *testing.T, rec *httptest.ResponseRecorder) models.DownloadJob {
	t.Helper()
	var accepted struct{ Job, ID string }
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &accepted) != nil {
		t.Fatalf("no job: %d %s", rec.Code, rec.Body)
	}
	id := cmp.Or(accepted.Job, accepted.ID)
	for range 500 {
		jobsMu.Lock()
		job := *isoJobs[id]
		jobsMu.Unlock()
		if job.Status != "running" {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the job does not end")
	return models.DownloadJob{}
}

func TestMoveVMStorageRefusesSnapshots(t *testing.T) {
	b := &diskBackend{
		vm:        models.VM{ID: "web", Name: "web", Hypervisor: "kvm", State: models.VMStateShutoff},
		snapshots: []models.Snapshot{{Name: "before"}},
	}
	h := &Handler{compute: b, audit: &audit.Logger{}}

	rec := post(h.MoveVMStorage, "web", "root", models.RoleAdmin, `{"pool":"disks"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "vm_has_snapshots") {
		t.Fatalf("a VM with snapshots: %d %s", rec.Code, rec.Body)
	}
	b.snapshots = nil
	finishedJob(t, post(h.MoveVMStorage, "web", "root", models.RoleAdmin, `{"pool":"disks"}`))

	// Incus moves the snapshots of a container with it.
	b.vm = models.VM{ID: "web", Name: "web", Type: "container", Hypervisor: "incus", State: models.VMStateShutoff}
	b.snapshots = []models.Snapshot{{Name: "before"}}
	finishedJob(t, post(h.MoveVMStorage, "web", "root", models.RoleAdmin, `{"pool":"containers"}`))
	if want := []string{"web>disks", "web>containers"}; !slices.Equal(b.moved, want) {
		t.Fatalf("moved %v, want %v", b.moved, want)
	}
}

func TestBatchCloneStartsTheClones(t *testing.T) {
	newHost := func(t *testing.T) (*Handler, *diskBackend) {
		b := &diskBackend{vm: models.VM{ID: "web", Name: "web", Hypervisor: "kvm", State: models.VMStateShutoff}}
		return &Handler{compute: b, audit: &audit.Logger{}, workloadStarter: NewWorkloadStarter(b, nil)}, b
	}

	t.Run("only when asked", func(t *testing.T) {
		h, b := newHost(t)
		job := finishedJob(t, post(h.BatchCloneVM, "web", "root", models.RoleAdmin, `{"base_name":"w","count":2}`))
		if job.Status != "done" || len(b.cloned) != 2 || len(b.started) != 0 {
			t.Fatalf("%+v: cloned %v, started %v", job, b.cloned, b.started)
		}
		job = finishedJob(t, post(h.BatchCloneVM, "web", "root", models.RoleAdmin, `{"base_name":"w","count":2,"autostart":true}`))
		if want := []string{"w-01", "w-02"}; job.Status != "done" || !slices.Equal(b.started, want) {
			t.Fatalf("%+v: started %v, want %v", job, b.started, want)
		}
	})

	t.Run("one that fails does not stop the rest", func(t *testing.T) {
		h, b := newHost(t)
		b.startErr = map[string]error{"w-01": errors.New("no memory left")}
		job := finishedJob(t, post(h.BatchCloneVM, "web", "root", models.RoleAdmin, `{"base_name":"w","count":3,"autostart":true}`))
		if len(b.cloned) != 3 || len(b.started) != 3 {
			t.Fatalf("cloned %v, started %v", b.cloned, b.started)
		}
		if job.Status != "error" || !strings.Contains(job.Error, "w-01") || !strings.Contains(job.Error, "no memory left") || strings.Contains(job.Error, "w-02") {
			t.Fatalf("job = %+v", job)
		}
	})

	t.Run("needs the permission to start", func(t *testing.T) {
		users, err := user.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := users.Create(models.CreateUserRequest{Username: "bob", Password: "bob-password-1", Role: models.RoleOperator,
			Permissions: &models.UserPermissions{CanControlPower: boolFalse()}}); err != nil {
			t.Fatal(err)
		}
		h, b := newHost(t)
		h.userStore = users
		rec := post(h.BatchCloneVM, "web", "bob", models.RoleOperator, `{"base_name":"w","count":2,"autostart":true}`)
		if rec.Code != http.StatusForbidden || len(b.cloned) != 0 {
			t.Fatalf("%d %s, cloned %v", rec.Code, rec.Body, b.cloned)
		}
	})
}

func TestClusterVMsHaveNoLinkedClones(t *testing.T) {
	useRunner(t, &wlRunner{hasCP: true, vm: true, started: true})
	h := haModuleHandler(t)
	h.audit = &audit.Logger{}
	b := &diskBackend{vm: models.VM{ID: "web", Name: "web", Hypervisor: "kvm", State: models.VMStateShutoff}}
	h.compute = b
	for name, try := range map[string]struct {
		handler http.HandlerFunc
		body    string
	}{
		"clone": {h.CloneVM, `{"name":"copy","linked":true}`},
		"batch": {h.BatchCloneVM, `{"base_name":"copy","count":1,"linked":true}`},
	} {
		rec := post(try.handler, "web", "root", models.RoleAdmin, try.body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "vm_autostarts") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		finishedJob(t, post(try.handler, "web", "root", models.RoleAdmin, strings.Replace(try.body, "true", "false", 1)))
	}
	if len(b.cloned) != 2 {
		t.Errorf("full clones are fine: %v", b.cloned)
	}
}

func TestExportNeedsAStoppedVM(t *testing.T) {
	for _, state := range []models.VMState{models.VMStateRunning, models.VMStatePaused, models.VMStateUnknown} {
		h := &Handler{compute: &diskBackend{vm: models.VM{ID: "web", Name: "web", Hypervisor: "kvm", State: state}}}
		rec := httptest.NewRecorder()
		h.ExportVM(rec, withVMID(httptest.NewRequest(http.MethodGet, "/", nil), "web"))
		if rec.Code != http.StatusConflict {
			t.Errorf("%s: %d %s", state, rec.Code, rec.Body)
		}
	}
}
