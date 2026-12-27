package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/backupstore"
	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
)

type backupRestoreBackend struct {
	compute.Backend
	pool  string
	kind  string
	calls chan string
}

func (b *backupRestoreBackend) ListStoragePools() ([]models.StoragePool, error) {
	if b.kind == "incus" {
		return []models.StoragePool{{Name: "qa-incus", Purpose: compute.PoolPurposeContainer}}, nil
	}
	return []models.StoragePool{{Name: config.DiskPoolName, Purpose: compute.PoolPurposeDisk}}, nil
}

func (b *backupRestoreBackend) GetPoolPath(string) (string, error) {
	return b.pool, nil
}

func (b *backupRestoreBackend) GetDomain(id string) (models.VM, error) {
	if id != b.kind+"-new-id" {
		return models.VM{}, compute.ErrNotImplemented
	}
	return models.VM{ID: id}, nil
}

func (b *backupRestoreBackend) ImportDomain(file, name, pool string, opts compute.ImportOpts) (string, string, []string, error) {
	b.calls <- b.kind
	wantPool := config.DiskPoolName
	if b.kind == "incus" {
		wantPool = "qa-incus"
	}
	if name != "restored" || pool != wantPool || !opts.Admin {
		return "", "", nil, fmt.Errorf("unexpected import arguments: %q, %q, admin=%t", name, pool, opts.Admin)
	}
	f, err := os.Open(file)
	if err != nil {
		return "", "", nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", "", nil, err
	}
	defer gz.Close()
	wantEntry, wantBody := "disks/source.raw", "fake VM disk contents"
	if b.kind == "incus" {
		wantEntry, wantBody = "backup/index.yaml", "container: {}\n"
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err != nil {
			return "", "", nil, fmt.Errorf("find %s: %w", wantEntry, err)
		}
		if hdr.Name != wantEntry {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return "", "", nil, err
		}
		if string(body) != wantBody {
			return "", "", nil, fmt.Errorf("unexpected payload in %s", wantEntry)
		}
		break
	}
	return b.kind + "-new-id", name, nil, nil
}

func (b *backupRestoreBackend) UpdateVMMeta(string, models.VMMetaUpdate) (models.VMMeta, error) {
	return models.VMMeta{}, nil
}

func fakeContainerArchive(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	gz := gzip.NewWriter(&data)
	tw := tar.NewWriter(gz)
	const contents = "container: {}\n"
	if err := tw.WriteHeader(&tar.Header{Name: "backup/index.yaml", Mode: 0600, Size: int64(len(contents))}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(tw, contents); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestBackupRestoreJobWithFakeCompute(t *testing.T) {
	for _, tc := range []struct {
		name, kind, wantError string
		truncate, baseline    bool
	}{
		{name: "KVM", kind: "kvm", baseline: true},
		{name: "Incus", kind: "incus", baseline: true},
		{name: "changed verified backup", kind: "kvm", truncate: true, baseline: true, wantError: "checksum mismatch"},
		{name: "truncated legacy backup", kind: "incus", truncate: true, wantError: "corrupt or incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, dest := t.TempDir(), t.TempDir()
			store, err := backupstore.New(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			target, err := store.CreateTargetOpts("local", dest, backupstore.TargetLocal, "all", nil, backupstore.TargetOptions{Compression: "gzip"})
			if err != nil {
				t.Fatal(err)
			}
			export := fakeContainerArchive(t)
			vm := models.VM{ID: "source", Hypervisor: tc.kind, State: models.VMStateShutoff}
			domain := "<domain><name>source</name></domain>"
			if tc.kind == "kvm" {
				disk := filepath.Join(dataDir, "source.raw")
				if err := os.WriteFile(disk, []byte("fake VM disk contents"), 0600); err != nil {
					t.Fatal(err)
				}
				vm.Disks = []models.DiskInfo{{Source: disk, Device: "disk"}}
				domain = fmt.Sprintf("<domain><name>source</name><devices><disk type='file' device='disk'><source file='%s'/></disk></devices></domain>", disk)
			}
			runner := backupstore.NewRunnerWithConfig(store, dataDir,
				func() backupstore.BackupConfig { return backupstore.BackupConfig{} },
				func() ([]models.VM, error) { return []models.VM{vm}, nil },
				func(string) (string, error) { return domain, nil },
				nil,
				func(_ context.Context, _ models.VM, w io.Writer) (int64, error) {
					return io.Copy(w, bytes.NewReader(export))
				}, nil)
			job, err := runner.RunOnce(context.Background(), target.ID, "")
			if err != nil || len(job.Files) != 2 || job.Files[0].VMID != "source" {
				t.Fatalf("backup job = %+v, error = %v", job, err)
			}
			file := job.Files[0]
			if tc.baseline {
				if err := store.VerifyAndRecordBackup(target, file.Filename); err != nil {
					t.Fatal(err)
				}
			}
			if tc.truncate {
				// Remove only the trailer. The tar entry itself is readable.
				path := filepath.Join(dest, file.Filename)
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(path, info.Size()-1); err != nil {
					t.Fatal(err)
				}
			}

			calls := make(chan string, 2)
			kvm := &backupRestoreBackend{pool: dest, kind: "kvm", calls: calls}
			incus := &backupRestoreBackend{pool: dest, kind: "incus", calls: calls}
			h := &Handler{backupStore: store, compute: compute.NewCombined(kvm, incus)}
			router := chi.NewRouter()
			router.Post("/{id}/restore-as-vm", h.RestoreAsVM)
			pool := config.DiskPoolName
			if tc.kind == "incus" {
				pool = "qa-incus"
			}
			req := httptest.NewRequest(http.MethodPost, "/"+target.ID+"/restore-as-vm",
				strings.NewReader(fmt.Sprintf(`{"filename":%q,"name":"restored","pool":%q}`, file.Filename, pool)))
			req.Header.Set("X-Role", models.RoleAdmin)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("restore HTTP %d: %s", rec.Code, rec.Body.String())
			}
			var response struct {
				JobID string `json:"job_id"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.JobID == "" {
				t.Fatalf("restore response = %q, error = %v", rec.Body.String(), err)
			}
			restore := waitForBackupRestoreJob(t, store, response.JobID)
			if tc.wantError != "" {
				if restore.Status != "error" || !strings.Contains(restore.Error, tc.wantError) || len(calls) != 0 {
					t.Fatalf("restore = %+v, importer calls = %d", restore, len(calls))
				}
				return
			}
			if restore.Status != "success" || restore.VMID != tc.kind+"-new-id" || restore.VMName != "restored" {
				t.Fatalf("restore = %+v", restore)
			}
			select {
			case kind := <-calls:
				if kind != tc.kind || len(calls) != 0 {
					t.Fatalf("importer = %q, additional calls = %d", kind, len(calls))
				}
			default:
				t.Fatal("importer was not called")
			}
		})
	}
}

func waitForBackupRestoreJob(t *testing.T, store *backupstore.Store, id string) backupstore.Job {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		for _, job := range store.ListJobs(10) {
			if job.ID == id && !job.EndedAt.IsZero() {
				return job
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("restore job %q did not finish", id)
	return backupstore.Job{}
}
