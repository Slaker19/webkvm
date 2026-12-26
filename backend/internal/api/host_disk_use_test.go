package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"webkvm/internal/audit"
	"webkvm/internal/diskstate"
	"webkvm/internal/models"
	"webkvm/internal/sysutil"
)

// fakeDiskHost is a host with /dev/sdb1 mounted at /mnt/data by a unit of ours
// and its automount.
type fakeDiskHost struct {
	t        *testing.T
	units    string // the directory of the unit files
	table    string // the mount table
	busy     bool   // something has files open in /mnt/data
	claimed  bool   // the kernel does not give the disk
	extra    string // more JSON fields of the partition in lsblk
	commands []string
}

const mountedLine = "95 30 8:17 / /mnt/data rw - ext4 /dev/sdb1 rw\n"

func newFakeDiskHost(t *testing.T) *fakeDiskHost {
	t.Helper()
	f := &fakeDiskHost{t: t, units: t.TempDir(), table: filepath.Join(t.TempDir(), "mountinfo")}
	f.mount(true)
	for _, name := range []string{"mnt-data.mount", "mnt-data.automount"} {
		content := "[Unit]\nDescription=WebKVM Mount for data (/mnt/data)\n"
		if err := os.WriteFile(filepath.Join(f.units, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runner, mounts, dir, open := sysutil.DefaultRunner, hostMounts, systemdUnitDir, openExclusive
	t.Cleanup(func() { sysutil.DefaultRunner, hostMounts, systemdUnitDir, openExclusive = runner, mounts, dir, open })
	sysutil.DefaultRunner = &sysutil.MockCommandRunner{Handler: f.run}
	systemdUnitDir = f.units
	hostMounts = &diskstate.Resolver{
		MountInfoPath: f.table,
		FstabPath:     filepath.Join(f.units, "fstab"),
		Systemd: func(context.Context) ([]diskstate.SystemdUnit, error) {
			if !f.hasUnit("mnt-data.mount") {
				return nil, nil
			}
			return []diskstate.SystemdUnit{
				{Name: "mnt-data.mount", What: "/dev/sdb1", Where: "/mnt/data"},
				{Name: "mnt-data.automount", What: "/dev/sdb1", Where: "/mnt/data"},
			}, nil
		},
		Libvirt: func(context.Context) (map[string]string, error) { return nil, nil },
	}
	openExclusive = func(string) error {
		if f.claimed || f.mounted() {
			return unix.EBUSY
		}
		return nil
	}
	return f
}

func (f *fakeDiskHost) hasUnit(name string) bool {
	_, err := os.Stat(filepath.Join(f.units, name))
	return err == nil
}

func (f *fakeDiskHost) mounted() bool {
	table, _ := os.ReadFile(f.table)
	return strings.Contains(string(table), "ext4")
}

func (f *fakeDiskHost) mount(on bool) {
	line := "94 30 0:40 / /mnt/data rw - autofs systemd-1 rw\n"
	if on {
		line += mountedLine
	}
	if err := os.WriteFile(f.table, []byte(line), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeDiskHost) run(_ context.Context, name string, args ...string) ([]byte, error) {
	cmd := strings.Join(append([]string{name}, args...), " ")
	switch {
	case name == "lsblk":
		point := ""
		if f.mounted() {
			point = `"/mnt/data"`
		}
		return []byte(`lsblk: a warning
{"blockdevices":[{"name":"sdb","path":"/dev/sdb","type":"disk","mountpoints":[],"children":[
 {"name":"sdb1","path":"/dev/sdb1","type":"part","mountpoints":[` + point + `]` + f.extra + `}]}]}`), nil
	case name == "systemd-escape":
		return []byte(strings.ReplaceAll(strings.Trim(args[len(args)-1], "/"), "/", "-") + ".mount\n"), nil
	case name == "systemctl" && strings.HasPrefix(args[len(args)-1], "mnt-nothing."):
		return []byte("inactive\n"), errors.New("exit status 5")
	case cmd == "systemctl is-active mnt-data.mount":
		if f.mounted() {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), errors.New("exit status 3")
	}
	f.commands = append(f.commands, cmd)
	switch cmd {
	case "systemctl stop mnt-data.mount":
		if f.busy {
			return []byte("Job failed."), errors.New("exit status 1")
		}
		f.mount(false)
	case "systemctl stop mnt-data.automount":
		f.mount(false) // it detaches what is mounted there, used or not
	}
	return nil, nil
}

func (f *fakeDiskHost) call(handler http.HandlerFunc, body string) (int, map[string]any) {
	f.t.Helper()
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		f.t.Fatalf("%v: %s", err, rec.Body.String())
	}
	return rec.Code, answer
}

func diskUseHandler(t *testing.T, vms ...models.VM) *Handler {
	t.Helper()
	aud, err := audit.New(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	return &Handler{audit: aud, compute: &fakeVMBackend{vms: vms}}
}

func vmWithDisk(name string, state models.VMState, source string) models.VM {
	return models.VM{Name: name, State: state, Disks: []models.DiskInfo{{Source: source}}}
}

func TestUnmountDiskRemovesItsUnits(t *testing.T) {
	f := newFakeDiskHost(t)
	h := diskUseHandler(t, vmWithDisk("off", models.VMStateShutoff, "/mnt/data/off.qcow2"))
	code, answer := f.call(h.UnmountHostDisk, `{"path":"/dev/sdb"}`)
	if code != http.StatusOK || f.mounted() || f.hasUnit("mnt-data.mount") || f.hasUnit("mnt-data.automount") {
		t.Fatalf("%d %v mounted=%v commands=%v", code, answer, f.mounted(), f.commands)
	}
	if stop, auto := slices.Index(f.commands, "systemctl stop mnt-data.mount"), slices.Index(f.commands, "systemctl stop mnt-data.automount"); stop < 0 || auto < stop {
		t.Fatalf("the automount must stop after the mount: %v", f.commands)
	}
}

// The automount unmounts an idle disk after a minute, and mounts it again with
// the next access.
func TestUnmountDiskDisarmsAnIdleAutomount(t *testing.T) {
	f := newFakeDiskHost(t)
	f.mount(false)
	code, answer := f.call(diskUseHandler(t).UnmountHostDisk, `{"path":"/dev/sdb"}`)
	if code != http.StatusOK || f.hasUnit("mnt-data.automount") {
		t.Fatalf("%d %v %v", code, answer, f.commands)
	}
}

func TestDiskInUseIsNotUnmounted(t *testing.T) {
	running := vmWithDisk("web", models.VMStateRunning, "/mnt/data/web.qcow2")
	for name, tc := range map[string]struct {
		vms  []models.VM
		busy bool
		body string
		code string
	}{
		"files open":             {busy: true, body: `{"path":"/dev/sdb"}`, code: "disk_in_use"},
		"files open, by mount":   {busy: true, body: `{"mount_point":"/mnt/data/"}`, code: "disk_in_use"},
		"running VM":             {vms: []models.VM{running}, body: `{"path":"/dev/sdb"}`, code: "disk_used_by_vms"},
		"running VM, by mount":   {vms: []models.VM{running}, body: `{"mount_point":"/mnt/data"}`, code: "disk_used_by_vms"},
		"paused VM, and another": {vms: []models.VM{vmWithDisk("x", models.VMStatePaused, "/mnt/data/x"), running}, body: `{"path":"/dev/sdb1"}`, code: "disk_used_by_vms"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeDiskHost(t)
			f.busy = tc.busy
			code, answer := f.call(diskUseHandler(t, tc.vms...).UnmountHostDisk, tc.body)
			if code != http.StatusConflict || answer["code"] != tc.code {
				t.Fatalf("%d %v", code, answer)
			}
			if !f.mounted() || !f.hasUnit("mnt-data.mount") || !f.hasUnit("mnt-data.automount") {
				t.Fatalf("a disk in use was touched: %v", f.commands)
			}
			if vms, _ := answer["vms"].([]any); len(vms) != len(tc.vms) {
				t.Fatalf("vms = %v", answer["vms"])
			}
		})
	}
}

func TestDiskInUseIsNotErased(t *testing.T) {
	raw := vmWithDisk("raw", models.VMStateShutoff, "/dev/sdb1")
	erase := map[string]struct {
		handler func(*Handler) http.HandlerFunc
		body    string
	}{
		"wipe": {func(h *Handler) http.HandlerFunc { return h.WipeHostDisk }, `{"disk_path":"/dev/sdb"}`},
		"init": {func(h *Handler) http.HandlerFunc { return h.InitHostDiskDirectory }, `{"disk_path":"/dev/sdb","volume_name":"new"}`},
		"raid": {func(h *Handler) http.HandlerFunc { return h.CreateHostRAID }, `{"devices":["/dev/sdb"," /dev/sdc"],"level":"1","auto_unmount":true}`},
		"zfs":  {func(h *Handler) http.HandlerFunc { return h.CreateHostZPool }, `{"name":"tank","devices":["/dev/sdb"],"auto_unmount":true}`},
	}
	for name, op := range erase {
		for why, set := range map[string]func(*fakeDiskHost) []models.VM{
			"files open":         func(f *fakeDiskHost) []models.VM { f.busy = true; return nil },
			"held by the kernel": func(f *fakeDiskHost) []models.VM { f.mount(false); f.claimed = true; return nil },
			"disk of a VM": func(f *fakeDiskHost) []models.VM {
				f.mount(false)
				return []models.VM{raw}
			},
		} {
			t.Run(name+", "+why, func(t *testing.T) {
				f := newFakeDiskHost(t)
				vms := set(f)
				if why != "files open" { // nothing declares the disk any more
					_ = os.Remove(filepath.Join(f.units, "mnt-data.mount"))
				}
				ctx, cancel := context.WithCancel(t.Context())
				cancel() // do not wait for the disk to be free
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(op.body)).WithContext(ctx)
				rec := httptest.NewRecorder()
				op.handler(diskUseHandler(t, vms...))(rec, req)
				if rec.Code != http.StatusConflict {
					t.Fatalf("%d %s", rec.Code, rec.Body.String())
				}
				if slices.ContainsFunc(f.commands, func(c string) bool { return strings.HasPrefix(c, "wipefs") }) {
					t.Fatalf("a disk in use was erased: %v", f.commands)
				}
			})
		}
	}
}

func TestUnmountRefusesWhatWebKVMNeeds(t *testing.T) {
	f := newFakeDiskHost(t)
	h := diskUseHandler(t)
	for body, want := range map[string]int{
		`{"mount_point":"/home"}`:        http.StatusForbidden,
		`{"mount_point":"/opt/webkvm"}`:  http.StatusForbidden,
		`{"mount_point":"/mnt/../var"}`:  http.StatusForbidden,
		`{"mount_point":"-a"}`:           http.StatusBadRequest,
		`{"path":"-a"}`:                  http.StatusBadRequest,
		`{"path":"/dev/../etc"}`:         http.StatusBadRequest,
		`{"mount_point":"/mnt/nothing"}`: http.StatusNotFound,
		`{"mount_point":"/mnt/data"}`:    http.StatusOK,
	} {
		if code, answer := f.call(h.UnmountHostDisk, body); code != want {
			t.Errorf("%s: %d %v, want %d", body, code, answer, want)
		}
	}
	f.extra = `,"children":[{"name":"swap","path":"/dev/dm-3","type":"lvm","mountpoints":["[SWAP]"]}]`
	if code, answer := f.call(h.UnmountHostDisk, `{"path":"/dev/sdb"}`); code != http.StatusConflict || answer["code"] != "disk_in_use" {
		t.Errorf("swap: %d %v", code, answer)
	}
}

func TestPartitionOfStoppedGuestDisk(t *testing.T) {
	f := newFakeDiskHost(t)
	sysutil.DefaultRunner = &sysutil.MockCommandRunner{Handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "lsblk" {
			return []byte(`{"blockdevices":[{"type":"part","path":"/dev/sdb1","pkname":"sdb"}]}`), nil
		}
		return f.run(ctx, name, args...)
	}}
	h := diskUseHandler(t, vmWithDisk("off", models.VMStateShutoff, "/dev/sdb"))
	var busy *diskInUseError
	if err := h.assertDiskUnused(t.Context(), "/dev/sdb1"); !errors.As(err, &busy) || !slices.Contains(busy.vms, "off") {
		t.Fatalf("expected owner of parent disk, got %v", err)
	}
}

func TestFreeDisksChecksEveryMountBeforeUnmount(t *testing.T) {
	f := newFakeDiskHost(t)
	sysutil.DefaultRunner = &sysutil.MockCommandRunner{Handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "lsblk" && args[len(args)-1] == "/dev/sdc" {
			return []byte(`{"blockdevices":[{"type":"disk","path":"/dev/sdc","mountpoints":["/mnt/other"]}]}`), nil
		}
		return f.run(ctx, name, args...)
	}}
	h := diskUseHandler(t, vmWithDisk("web", models.VMStateRunning, "/mnt/other/web.qcow2"))
	var busy *diskInUseError
	if err := h.freeDisks(t.Context(), []string{"/dev/sdb", "/dev/sdc"}, true); !errors.As(err, &busy) || !f.mounted() || !f.hasUnit("mnt-data.mount") {
		t.Fatalf("first disk changed or wrong error: %v %v", err, f.commands)
	}
}
