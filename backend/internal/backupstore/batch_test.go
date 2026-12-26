package backupstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"webkvm/internal/models"
)

func TestBatchRestoresGoodVMsAroundFailure(t *testing.T) {
	var vms []models.VM
	dir := t.TempDir()
	for _, id := range []string{"alpha", "broken", "omega"} {
		path := filepath.Join(dir, id+".raw")
		if err := os.WriteFile(path, []byte("payload-"+id), 0600); err != nil {
			t.Fatal(err)
		}
		vms = append(vms, models.VM{ID: id, Disks: []models.DiskInfo{{Device: "disk", Source: path}}})
	}
	r, tgt := regressionRun(t, vms, func(id string) (string, error) {
		if id == "broken" {
			return "", errors.New("XML unavailable")
		}
		return "<domain><name>" + id + "</name><devices><disk type='file' device='disk'><source file='" + filepath.Join(dir, id+".raw") + "'/></disk></devices></domain>", nil
	})
	var notice string
	r.alertFunc = func(_, _, msg string) { notice = msg }
	ctx := context.Background()
	job, err := r.RunOnce(ctx, tgt.ID, "")
	if err == nil || job.Outcome != "partial" || job.Status != "error" || len(job.Files) != 3 {
		t.Fatalf("%+v %v", job, err)
	}
	for _, part := range []string{"alpha", "omega", "broken", "XML unavailable"} {
		if !strings.Contains(notice, part) {
			t.Errorf("missing %s in %s", part, notice)
		}
	}
	if _, err := r.store.RestoreIndexedRun(ctx, tgt, job.RunSuffix, t.TempDir(), nil); err == nil {
		t.Fatal("incomplete fleet accepted")
	}
	tgt.Retention = RetentionPolicy{KeepLast: 1}
	if n, err := ApplyRetention(r.store, tgt); err != nil || n != 0 {
		t.Fatalf("pruned partial batch: %d %v", n, err)
	}
	for _, f := range job.Files {
		if f.Kind == "config" {
			continue
		}
		res, err := r.store.RestoreFiles(ctx, tgt, job.RunSuffix, t.TempDir(), []string{f.Filename})
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(res.Destination, res.Files[0].Subdir, "disks", f.VMID+".raw"))
		if err != nil || string(data) != "payload-"+f.VMID {
			t.Fatalf("%s: %q %v", f.VMID, data, err)
		}
	}
}
func TestBatchStopsOnTargetFailure(t *testing.T) {
	for _, failure := range []error{syscall.ENOSPC, syscall.EDQUOT, ErrShareDown, ErrTargetPathUnwritable, ErrDiskFull} {
		var b batchFailure
		if err := b.record(context.Background(), Target{}, models.VM{Name: "demo"}, vmBackup{}, failure); !errors.Is(err, failure) {
			t.Fatalf("expected %v, got %v", failure, err)
		}
	}
}

func TestBatchCancelled(t *testing.T) {
	r, tgt := regressionRun(t, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	job, err := r.RunOnce(ctx, tgt.ID, "")
	if !errors.Is(err, context.Canceled) || job.Outcome != "cancelled" || job.Status != "error" {
		t.Fatalf("job %+v, error %v", job, err)
	}
}

func TestIncrementalBatchSkipsUnavailableSource(t *testing.T) {
	r, h, _, tgt, good := steadyRunner(t, models.VMStateRunning)
	broken := models.VM{ID: "unavailable", State: models.VMStateRunning, Disks: []models.DiskInfo{{Device: "disk", Target: "vda", Source: filepath.Join(t.TempDir(), "missing.raw")}}}
	h.vms[broken.ID] = broken
	r.vms = stubVMSource([]models.VM{broken, good})
	r.beginBackup = func(_ context.Context, id, xml, _ string, _ func(func() error) error) error {
		if id != good.ID {
			t.Fatalf("unexpected checkpoint for %s", id)
		}
		write(t, pushTarget(t, xml), "changes")
		return nil
	}
	job, err := incrementalJob(t, r, tgt)
	if err == nil || job.Outcome != "partial" || len(job.Files) != 2 || job.Files[0].VMID != good.ID || !strings.Contains(job.Error, broken.ID) {
		t.Fatalf("%+v %v", job, err)
	}
}

func TestDeletedVMDoesNotStopTheOthers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alpha.raw")
	if err := os.WriteFile(path, []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	vms := []models.VM{{ID: "alpha", Disks: []models.DiskInfo{{Device: "disk", Source: path}}}}
	xml := func(string) (string, error) {
		return "<domain><name>alpha</name><devices><disk type='file' device='disk'><source file='" + path + "'/></disk></devices></domain>", nil
	}
	r, tgt := regressionRun(t, vms, xml, "gone", "alpha")
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	if !errors.Is(err, errVMMissing) || job.Outcome != "partial" || len(job.Files) != 2 || job.Files[0].VMID != "alpha" {
		t.Fatalf("%+v %v", job, err)
	}
	if !strings.Contains(job.Error, "VM gone: ") || strings.Contains(job.Error, "alpha") {
		t.Errorf("the job does not say which one: %s", job.Error)
	}

	// Deleting it in the panel takes it out of the target.
	if err := r.store.ForgetVM("gone"); err != nil {
		t.Fatal(err)
	}
	if job, err := r.RunOnce(context.Background(), tgt.ID, ""); err != nil || job.Status != "success" {
		t.Errorf("%+v %v", job, err)
	}
	// The last one stays: a target that copies nothing must not report success.
	if err := r.store.ForgetVM("alpha"); err != nil {
		t.Fatal(err)
	}
	if now, _ := r.store.GetTarget(tgt.ID); len(now.VMIDs) != 1 || now.VMIDs[0] != "alpha" {
		t.Errorf("chosen VMs: %v", now.VMIDs)
	}
	r.vms = stubVMSource(nil)
	if job, err := r.RunOnce(context.Background(), tgt.ID, ""); !errors.Is(err, errVMMissing) || job.Outcome == "partial" || len(job.Files) != 0 {
		t.Errorf("%+v %v", job, err)
	}
}
