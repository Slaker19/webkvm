package backupstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webkvm/internal/models"
)

// fakeHost is a KVMHost whose VMs tests change in the middle of a copy.
type fakeHost struct {
	vms      map[string]models.VM
	held     int
	released int
	busy     error
}

func (h *fakeHost) ShareDisks(context.Context, string) (func(), error) {
	if h.busy != nil {
		return nil, h.busy
	}
	h.held++
	return func() { h.released++ }, nil
}

func (h *fakeHost) CurrentVM(id string) (models.VM, bool, error) {
	vm, ok := h.vms[id]
	return vm, ok, nil
}

// steadyRunner has a VM that the host may see in another state than the run did.
func steadyRunner(t *testing.T, state models.VMState) (r *Runner, h *fakeHost, live *fakeLive, tgt Target, vm models.VM) {
	t.Helper()
	live = &fakeLive{}
	r, tgt, disk := liveRunner(t, state, live, nil)
	vm = models.VM{ID: "vm-1", State: state, Disks: []models.DiskInfo{{Device: "disk", Target: "vda", Source: disk}}}
	h = &fakeHost{vms: map[string]models.VM{vm.ID: vm}}
	r.SetKVMHost(h)
	tgt, _ = r.store.GetTarget(tgt.ID)
	return r, h, live, tgt, vm
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func archivesOf(t *testing.T, tgt Target, vm string) (names []string) {
	t.Helper()
	left, err := os.ReadDir(tgt.Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range left {
		if strings.Contains(e.Name(), vm) {
			names = append(names, e.Name())
		}
	}
	return names
}

// The state of a VM is the one at its turn, not when the run began.
func TestBackupReadsTheVMAtItsTurn(t *testing.T) {
	r, h, live, tgt, vm := steadyRunner(t, models.VMStateShutoff)
	vm.State = models.VMStateRunning
	h.vms[vm.ID] = vm
	job, err := r.RunOnce(t.Context(), tgt.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if live.disks == nil {
		t.Error("read the disks of a running VM directly")
	}
	if got := readArchiveMember(t, filepath.Join(tgt.Path, job.Files[0].Filename), "disks/web.qcow2"); got != "one instant" {
		t.Errorf("disk = %q", got)
	}
	if h.held != 1 || h.released != 1 {
		t.Errorf("disks held %d times, released %d", h.held, h.released)
	}
}

func TestVMThatStartsDuringItsBackupIsCopiedAgain(t *testing.T) {
	r, h, live, tgt, vm := steadyRunner(t, models.VMStateShutoff)
	started := false
	files, _, err := r.writeBackupContext(t.Context(), tgt, tgt.Path, Job{}, func(_ int, stage string, _ map[string]any) {
		if stage == "compress_vm" && !started {
			started = true
			vm.State = models.VMStateRunning
			h.vms[vm.ID] = vm
			write(t, vm.Disks[0].Source, "half of one moment and half of another")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if live.disks == nil {
		t.Error("the second copy did not go through QEMU")
	}
	if got := readArchiveMember(t, filepath.Join(tgt.Path, files[0].Filename), "disks/web.qcow2"); got != "one instant" {
		t.Errorf("disk = %q", got)
	}
	if names := archivesOf(t, tgt, vm.ID); len(names) != 1 {
		t.Errorf("archives: %v", names)
	}
}

// Something that writes all the time on the disk of a VM that is off, such as
// another host, can never give a good copy.
func TestVMThatNeverStopsChangingFails(t *testing.T) {
	r, _, _, tgt, vm := steadyRunner(t, models.VMStateShutoff)
	tries := 0
	_, _, err := r.writeBackupContext(t.Context(), tgt, tgt.Path, Job{}, func(pct int, stage string, _ map[string]any) {
		if stage == "compress_vm" && pct == 0 {
			tries++
			write(t, vm.Disks[0].Source, strings.Repeat("x", 100+tries))
		}
	})
	if !errors.Is(err, ErrDisksChanged) || tries != copyTries {
		t.Fatalf("%d tries, %v", tries, err)
	}
	if names := archivesOf(t, tgt, vm.ID); len(names) != 0 {
		t.Errorf("left behind: %v", names)
	}
}

func TestVMDeletedDuringTheBackup(t *testing.T) {
	r, h, _, tgt, vm := steadyRunner(t, models.VMStateShutoff)
	remove := func(_ int, stage string, _ map[string]any) {
		if stage == "compress_vm" {
			delete(h.vms, vm.ID)
			_ = os.Remove(vm.Disks[0].Source)
		}
	}
	files, _, err := r.writeBackupContext(t.Context(), tgt, tgt.Path, Job{}, remove)
	if err != nil || len(files) != 1 || files[0].Kind != "config" {
		t.Fatalf("the others must still have their backup: %+v, %v", files, err)
	}
	if names := archivesOf(t, tgt, vm.ID); len(names) != 0 {
		t.Errorf("left behind: %v", names)
	}
	// Whoever asked for that VM alone has no backup.
	if _, _, err := r.writeBackupContext(t.Context(), tgt, tgt.Path, Job{ScopeVMID: vm.ID}, remove); !errors.Is(err, errVMGone) {
		t.Fatalf("err = %v", err)
	}
}

func TestBackupWaitsForNobodyForever(t *testing.T) {
	r, h, _, tgt, _ := steadyRunner(t, models.VMStateShutoff)
	h.busy = errors.New("being moved")
	if _, err := r.RunOnce(t.Context(), tgt.ID, ""); !errors.Is(err, h.busy) {
		t.Fatalf("err = %v", err)
	}
}

// A run used to have 30 minutes for all its VMs.
func TestEachVMHasHoursForItsBackup(t *testing.T) {
	r, _, _, tgt, vm := steadyRunner(t, models.VMStateRunning)
	var left time.Duration
	r.SetLiveCopier(deadlineLive{r.live, &left}, nil)
	if _, err := r.RunOnce(t.Context(), tgt.ID, ""); err != nil {
		t.Fatal(err)
	}
	if left < 12*time.Hour {
		t.Errorf("%s has %v", vm.ID, left)
	}
}

type deadlineLive struct {
	LiveCopier
	left *time.Duration
}

func (l deadlineLive) InternalSnapshots(ctx context.Context, path, format string) ([]string, error) {
	at, _ := ctx.Deadline()
	*l.left = time.Until(at)
	return l.LiveCopier.InternalSnapshots(ctx, path, format)
}

func incrementalJob(t *testing.T, r *Runner, tgt Target) (Job, error) {
	t.Helper()
	sc, err := r.store.CreateSchedule("nightly", "0 3 * * *", tgt.ID, "incremental")
	if err != nil {
		t.Fatal(err)
	}
	return r.RunOnce(t.Context(), tgt.ID, sc.ID)
}

func TestIncrementalArchivesVMsThatAreOff(t *testing.T) {
	r, h, _, tgt, off := steadyRunner(t, models.VMStateShutoff)
	on := models.VM{ID: "vm-2", State: models.VMStateRunning, Disks: []models.DiskInfo{{Device: "disk", Target: "vda", Source: off.Disks[0].Source}}}
	h.vms[on.ID] = on
	r.vms = stubVMSource([]models.VM{off, on})
	var copied []string
	r.beginBackup = func(_ context.Context, id, backupXML, _ string, _ func(func() error) error) error {
		copied = append(copied, id)
		write(t, pushTarget(t, backupXML), "changes")
		return nil
	}
	job, err := incrementalJob(t, r, tgt)
	if err != nil || job.Status != "success" {
		t.Fatalf("%+v, %v", job, err)
	}
	if len(copied) != 1 || copied[0] != on.ID || len(job.Files) != 3 {
		t.Fatalf("incremental copies of %v, files %+v", copied, job.Files)
	}
	if f := job.Files[0]; f.VMID != off.ID || !strings.HasSuffix(f.Filename, ".tar.zst") {
		t.Errorf("VM that is off: %+v", f)
	}
	if f := job.Files[1]; f.VMID != on.ID || !strings.HasSuffix(f.Filename, "-vda.qcow2") {
		t.Errorf("running VM: %+v", f)
	}
	if n := job.Notes; len(n) != 1 || n[0] != (JobNote{Code: "incremental_vm_off", VMID: off.ID}) {
		t.Errorf("notes: %+v", n)
	}
}

func TestIncrementalOfAVMThatShutsDown(t *testing.T) {
	r, h, _, tgt, vm := steadyRunner(t, models.VMStateRunning)
	var forgotten []string
	r.deleteCheckpoint = func(_, name string) error {
		forgotten = append(forgotten, name)
		return nil
	}
	r.beginBackup = func(_ context.Context, id, backupXML, _ string, _ func(func() error) error) error {
		write(t, pushTarget(t, backupXML), "not finished")
		vm.State = models.VMStateShutoff
		h.vms[id] = vm
		return errors.New("the VM stopped or the copy was cancelled")
	}
	job, err := incrementalJob(t, r, tgt)
	if err != nil {
		t.Fatal(err)
	}
	names := archivesOf(t, tgt, vm.ID)
	if len(names) != 1 || !strings.HasSuffix(names[0], ".tar.zst") || job.Files[0].Filename != names[0] {
		t.Errorf("on disk %v, job %+v", names, job.Files)
	}
	if len(forgotten) != 1 {
		t.Errorf("checkpoints removed: %v", forgotten)
	}
}

// pushTarget returns the file that a <domainbackup> writes.
func pushTarget(t *testing.T, backupXML string) string {
	t.Helper()
	_, rest, ok := strings.Cut(backupXML, "<target file='")
	if !ok {
		_, rest, ok = strings.Cut(backupXML, `<target file="`)
	}
	if !ok {
		t.Fatalf("no target in %s", backupXML)
	}
	return rest[:strings.IndexAny(rest, `'"`)]
}

func TestSteady(t *testing.T) {
	vm := func(state models.VMState, uptime int64, disk string) models.VM {
		return models.VM{State: state, UptimeSec: uptime, Disks: []models.DiskInfo{{Target: "vda", Source: disk}}}
	}
	on, off := models.VMStateRunning, models.VMStateShutoff
	for _, tc := range []struct {
		name string
		a, b models.VM
		want bool
	}{
		{"off", vm(off, 0, "a"), vm(off, 0, "a"), true},
		{"on", vm(on, 100, "a"), vm(on, 160, "a"), true},
		{"started", vm(off, 0, "a"), vm(on, 3, "a"), false},
		{"new snapshot", vm(on, 100, "a"), vm(on, 160, "a.s1"), false},
		{"turned off and on", vm(on, 100, "a"), vm(on, 30, "a"), false},
		{"turned off and on after long", vm(on, 1, "a"), vm(on, 30, "a"), false},
		{"unknown start", vm(on, 0, "a"), vm(on, 30, "a"), true},
	} {
		if got := steady(tc.a, tc.b, time.Minute); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestWatchDisks(t *testing.T) {
	dir := t.TempDir()
	disk, other := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, tc := range []struct {
		name   string
		change func()
		want   error
	}{
		{"nothing", func() {}, nil},
		{"read", func() { _, _ = os.ReadFile(disk) }, nil},
		{"new owner", func() { _ = os.Chmod(disk, 0o640) }, nil},
		{"written", func() { write(t, disk, "2") }, ErrDisksChanged},
		{"replaced", func() { write(t, disk+".new", "1"); _ = os.Rename(disk+".new", disk) }, ErrDisksChanged},
		{"removed", func() { _ = os.Remove(other) }, ErrDisksChanged},
	} {
		write(t, disk, "1")
		write(t, other, "1")
		time.Sleep(20 * time.Millisecond) // the clock of the file system is coarse
		changed := WatchDisks([]string{disk, other})
		tc.change()
		if err := changed(); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
