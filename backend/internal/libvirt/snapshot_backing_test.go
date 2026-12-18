package libvirt

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"webkvm/internal/models"
)

func TestSnapshotBackingChainFiltering(t *testing.T) {
	dir := t.TempDir()
	pool := filepath.Join(dir, "pool")
	if err := os.Mkdir(pool, 0700); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(pool, "vm.s2")
	middle := filepath.Join(pool, "vm.s1")
	base := filepath.Join(pool, "vm.qcow2")
	foreign := filepath.Join(pool, "other.qcow2")
	outside := filepath.Join(dir, "vm.outside")
	for _, path := range []string{active, middle, base, foreign, outside} {
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(pool, "vm.link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	jsonData, err := json.Marshal([]map[string]string{
		{"filename": active}, {"filename": middle}, {"filename": base},
		{"filename": foreign}, {"filename": outside}, {"filename": link},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := snapshotBackingRefs(jsonData, "vm", "pool", pool, active)
	if err != nil {
		t.Fatal(err)
	}
	want := []models.DiskVolumeRef{
		{Pool: "pool", Name: "vm.s1", Source: middle, Snapshot: true},
		{Pool: "pool", Name: "vm.qcow2", Source: base, Snapshot: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v, want %+v", got, want)
	}
	if refs, err := snapshotBackingRefs([]byte(`[]`), "vm", "pool", pool, active); err != nil || len(refs) != 0 {
		t.Fatalf("empty chain: %+v %v", refs, err)
	}
	if _, err := snapshotBackingRefs([]byte(`{`), "vm", "pool", pool, active); err == nil {
		t.Fatal("invalid JSON accepted")
	}
}

func TestSnapshotBackingChainRunningQEMU(t *testing.T) {
	for _, binary := range []string{"qemu-img", "qemu-system-x86_64"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s not installed", binary)
		}
	}
	pool := t.TempDir()
	base := filepath.Join(pool, "vm.qcow2")
	active := filepath.Join(pool, "vm.s1")
	for _, args := range [][]string{
		{"create", "-f", "qcow2", base, "1M"},
		{"create", "-f", "qcow2", "-F", "qcow2", "-b", base, active},
	} {
		if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img create: %v: %s", err, out)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "qemu-system-x86_64", "-machine", "pc,accel=tcg",
		"-m", "16M", "-nodefaults", "-display", "none", "-serial", "none",
		"-monitor", "none", "-qmp", "stdio", "-drive", "if=none,id=disk0,format=qcow2,file="+active,
		"-device", "virtio-blk-pci,drive=disk0")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		t.Fatalf("QMP greeting missing: %v", scanner.Err())
	}
	if _, err := io.WriteString(stdin, "{\"execute\":\"qmp_capabilities\"}\n{\"execute\":\"query-status\"}\n"); err != nil {
		t.Fatal(err)
	}
	running := false
	for scanner.Scan() {
		var reply struct {
			Return struct {
				Status string `json:"status"`
			} `json:"return"`
		}
		if json.Unmarshal(scanner.Bytes(), &reply) == nil && reply.Return.Status != "" {
			running = reply.Return.Status == "running"
			break
		}
	}
	if !running {
		t.Fatalf("QEMU guest not running: %v", scanner.Err())
	}
	if err := exec.Command("qemu-img", "info", "--backing-chain", "--output=json", active).Run(); err == nil {
		t.Log("ordinary qemu-img info also succeeds on this QEMU/filesystem")
	}
	refs, err := snapshotBackingChain("vm", "pool", pool, active)
	if err != nil || len(refs) != 1 || refs[0].Source != base {
		t.Fatalf("running QEMU backing chain: %+v %v", refs, err)
	}
}

func TestSnapshotBackingChainQemuImg(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	pool := t.TempDir()
	base := filepath.Join(pool, "vm.qcow2")
	active := filepath.Join(pool, "vm.s1")
	for _, args := range [][]string{
		{"create", "-f", "qcow2", base, "1M"},
		{"create", "-f", "qcow2", "-F", "qcow2", "-b", base, active},
	} {
		if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img create: %v: %s", err, out)
		}
	}
	refs, err := snapshotBackingChain("vm", "pool", pool, active)
	if err != nil || len(refs) != 1 || refs[0].Source != base || !refs[0].Snapshot {
		t.Fatalf("chain: %+v %v", refs, err)
	}
}

func TestRootBackingVolume(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	pool := t.TempDir()
	base := filepath.Join(pool, "base-debian-13.qcow2")
	active := filepath.Join(pool, "vm.qcow2")
	standalone := filepath.Join(pool, "plain.qcow2")
	for _, args := range [][]string{
		{"create", "-f", "qcow2", base, "1M"},
		{"create", "-f", "qcow2", "-F", "qcow2", "-b", base, active},
		{"create", "-f", "qcow2", standalone, "1M"},
	} {
		if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img create: %v: %s", err, out)
		}
	}
	got, err := rootBackingVolume(active, []string{pool})
	if err != nil || got != base {
		t.Fatalf("base image root = %q, %v; want %q", got, err, base)
	}
	if got, err := rootBackingVolume(standalone, []string{pool}); err != nil || got != "" {
		t.Fatalf("standalone root = %q, %v; want empty", got, err)
	}
	outside := filepath.Join(t.TempDir(), "outside.qcow2")
	linked := filepath.Join(pool, "linked.qcow2")
	for _, args := range [][]string{
		{"create", "-f", "qcow2", outside, "1M"},
		{"create", "-f", "qcow2", "-F", "qcow2", "-b", outside, linked},
	} {
		if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img create: %v: %s", err, out)
		}
	}
	if _, err := rootBackingVolume(linked, []string{pool}); err == nil {
		t.Fatal("base image outside allowed roots accepted")
	}
}
