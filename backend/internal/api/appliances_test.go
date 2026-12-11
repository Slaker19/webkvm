package api

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

func TestMoveFile(t *testing.T) {
	for _, test := range []struct {
		name        string
		crossDevice bool
	}{
		{name: "same filesystem"},
		{name: "cross filesystem", crossDevice: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			srcDir, dstDir := t.TempDir(), t.TempDir()
			if test.crossDevice {
				var err error
				dstDir, err = os.MkdirTemp("/dev/shm", "webkvm-appliance-test-")
				if err != nil {
					t.Skipf("second filesystem unavailable: %v", err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(dstDir) })
				var srcFS, dstFS syscall.Stat_t
				if syscall.Stat(srcDir, &srcFS) != nil || syscall.Stat(dstDir, &dstFS) != nil || srcFS.Dev == dstFS.Dev {
					t.Skip("source and destination must be on different filesystems")
				}
			}

			src := filepath.Join(srcDir, "source.qcow2")
			dst := filepath.Join(dstDir, "disk.qcow2")
			write := func(path, content string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(path, want string) {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil || string(data) != want {
					t.Fatalf("read %s = %q, %v; want %q", path, data, err, want)
				}
			}

			write(src, "appliance image")
			write(dst, "existing volume")
			if published, err := moveFile(src, dst); !errors.Is(err, os.ErrExist) {
				if published != nil {
					_ = published.Close()
				}
				t.Fatalf("occupied destination: got %v, want already exists", err)
			}
			check(dst, "existing volume")
			check(src, "appliance image")

			if err := os.Remove(dst); err != nil {
				t.Fatal(err)
			}
			published, err := moveFile(src, dst)
			if err != nil {
				t.Fatal(err)
			}
			defer published.Close()
			check(dst, "appliance image")
			if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("source should be removed after publication: %v", err)
			}
			entries, err := os.ReadDir(dstDir)
			if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(dst) {
				t.Fatalf("unexpected pool contents after publication: %v, %v", entries, err)
			}
			if !ownsPublishedImage(published, dst) {
				t.Fatal("published disk should belong to the job")
			}
			if err := os.Remove(dst); err != nil {
				t.Fatal(err)
			}
			write(dst, "replacement volume")
			if ownsPublishedImage(published, dst) {
				t.Fatal("replacement volume must not qualify for rollback")
			}
		})
	}
}

func TestPublishApplianceImage(t *testing.T) {
	for _, tc := range []struct {
		name        string
		upload      bool
		staleOwner  bool
		saveFailure bool
	}{
		{name: "new disk"},
		{name: "concurrent upload", upload: true, staleOwner: true},
		{name: "upload before ownership registration", upload: true},
		{name: "stale owner without a file", staleOwner: true},
		{name: "ownership persistence fails", saveFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			storeDir := t.TempDir()
			store, err := volumes.New(storeDir)
			if err != nil {
				t.Fatal(err)
			}
			h := &Handler{volumeOwners: store}
			const pool, name = "pool", "vm.qcow2"
			const deployer, uploader = "carol", "dave"
			src, dst := filepath.Join(dir, "source"), filepath.Join(dir, name)
			write := func(path, content string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(src, "appliance disk")
			if tc.upload {
				write(dst, "concurrent upload")
			}
			if tc.staleOwner {
				if err := store.Set(pool, name, volumes.Owner{Owner: uploader}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.saveFailure {
				if err := os.Mkdir(filepath.Join(storeDir, "volumes.json.tmp"), 0700); err != nil {
					t.Fatal(err)
				}
			}

			file, info, err := h.publishApplianceImage(src, pool, dst, deployer)
			switch {
			case tc.upload || tc.staleOwner:
				if !errors.Is(err, os.ErrExist) {
					t.Fatalf("expected name or owner conflict, got %v", err)
				}
			case tc.saveFailure:
				if err == nil {
					t.Fatal("published without saving ownership")
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				if !sameApplianceImage(dst, info) {
					t.Fatal("published disk differs from the staged image")
				}
			}
			wantBytes := "appliance disk"
			if tc.upload {
				wantBytes = "concurrent upload"
			} else if tc.staleOwner || tc.saveFailure {
				wantBytes = ""
			}
			got, err := os.ReadFile(dst)
			if wantBytes == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected no published file, got %q, %v", got, err)
				}
			} else if err != nil || string(got) != wantBytes {
				t.Fatalf("disk contents = %q, %v; want %q", got, err, wantBytes)
			}

			wantOwner := deployer
			if tc.staleOwner {
				wantOwner = uploader
			} else if tc.upload || tc.saveFailure {
				wantOwner = ""
			}
			reopened, err := volumes.New(storeDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range []*volumes.Store{store, reopened} {
				if got, ok := s.Get(pool, name); got.Owner != wantOwner || ok != (wantOwner != "") {
					t.Fatalf("owner = %+v, %v; want %q", got, ok, wantOwner)
				}
			}
		})
	}
}

func TestPublishApplianceImageAcrossFilesystems(t *testing.T) {
	// /dev/shm is normally a separate tmpfs on Linux. Skip when the
	// runner does not provide a writable second filesystem.
	dir, err := os.MkdirTemp("/dev/shm", "webkvm-appliance-test-")
	if err != nil {
		t.Skipf("no writable second filesystem: %v", err)
	}
	defer os.RemoveAll(dir)
	src, dst := filepath.Join(dir, "source"), filepath.Join(t.TempDir(), "vm.img")
	if err := os.WriteFile(src, []byte("raw disk"), 0600); err != nil {
		t.Fatal(err)
	}
	var sourceFS, destFS syscall.Stat_t
	if err := syscall.Stat(dir, &sourceFS); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(filepath.Dir(dst), &destFS); err != nil {
		t.Fatal(err)
	}
	if sourceFS.Dev == destFS.Dev {
		t.Skip("runner places both directories on the same filesystem")
	}
	h := &Handler{volumeOwners: volumeStore(t, nil)}
	image, info, err := h.publishApplianceImage(src, "pool", dst, "carol")
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("expected cross filesystem staging to leave the original for job cleanup: %v", err)
	}
	if !sameApplianceImage(dst, info) {
		t.Fatal("published disk differs from the staged image")
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "raw disk" {
		t.Fatalf("disk contents = %q, %v; want raw disk", data, err)
	}
}

func TestAppliancePublicationVolumeAccess(t *testing.T) {
	h, _ := newCreateContainerHarness(t, models.Quota{})
	if _, err := h.userStore.Create(models.CreateUserRequest{
		Username: "dave", Password: "Str0ng-Pass#2026", Role: models.RoleOperator,
	}); err != nil {
		t.Fatal(err)
	}
	h.volumeOwners = volumeStore(t, nil)
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "vm.qcow2")
	if err := os.WriteFile(src, []byte("appliance disk"), 0600); err != nil {
		t.Fatal(err)
	}
	file, _, err := h.publishApplianceImage(src, "pool", dst, "carol")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, user := range []string{"carol", "dave"} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set("X-User", user)
		r.Header.Set("X-Role", "operator")
		if ok, err := h.requireVolumeAccess(r, "pool", "vm.qcow2"); err != nil || ok != (user == "carol") {
			t.Fatalf("volume access for %s = %v, %v", user, ok, err)
		}
	}
}

// TestPoolStateUsable pins the cross-backend vocabulary. libvirt calls a
// healthy pool "active" and Incus calls it "created"; an earlier literal
// comparison against "active" refused every working Incus pool with
// "storage pool is not active", which no operator could have acted on.
func TestPoolStateUsable(t *testing.T) {
	for state, want := range map[string]bool{
		"active":     true,
		"created":    true,
		"ACTIVE":     true,
		"  created ": true,
		"inactive":   false,
		"pending":    false,
		"errored":    false,
		"unknown":    false,
		"":           false,
	} {
		if got := poolStateUsable(state); got != want {
			t.Errorf("poolStateUsable(%q) = %v, want %v", state, got, want)
		}
	}
}
