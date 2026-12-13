package incus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

// TestInstanceToVM maps a running container to the neutral model.
func TestInstanceToVM(t *testing.T) {
	inst := &api.Instance{
		Name:   "web",
		Status: "Running",
		Type:   string(api.InstanceTypeContainer),
		InstancePut: api.InstancePut{
			Config: map[string]string{
				"limits.cpu":     "2",
				"limits.memory":  "1GiB",
				"boot.autostart": "true",
			},
		},
	}
	vm := instanceToVM(inst)
	if vm.ID != "web" || vm.Name != "web" {
		t.Errorf("id/name = %q/%q", vm.ID, vm.Name)
	}
	if vm.Type != "container" || vm.Hypervisor != "incus" {
		t.Errorf("type/hypervisor = %q/%q", vm.Type, vm.Hypervisor)
	}
	if vm.State != models.VMStateRunning {
		t.Errorf("state = %q, want running", vm.State)
	}
	if vm.VCPUs != 2 {
		t.Errorf("vcpus = %d, want 2", vm.VCPUs)
	}
	if vm.RAMMB != 1024 {
		t.Errorf("ram_mb = %d, want 1024 (1GiB)", vm.RAMMB)
	}
	if !vm.Autostart {
		t.Error("autostart should be true")
	}
	if vm.ProvisionMethod != "" {
		t.Errorf("provision_method = %q, want empty without user-data", vm.ProvisionMethod)
	}
}

// A container created with native cloud-init carries user.user-data in
// its config -> the provisioning chip should read "cloud-init".
func TestInstanceToVM_ProvisionMethod(t *testing.T) {
	provisioned := instanceToVM(&api.Instance{
		Name:   "web2",
		Status: "Running",
		Type:   "container",
		InstancePut: api.InstancePut{
			Config: map[string]string{"user.user-data": "#cloud-config\n"},
		},
	})
	if provisioned.ProvisionMethod != "cloud-init" {
		t.Errorf("provision_method = %q, want cloud-init", provisioned.ProvisionMethod)
	}
	plain := instanceToVM(&api.Instance{Name: "plain", Status: "Stopped", Type: "container"})
	if plain.ProvisionMethod != "" {
		t.Errorf("provision_method = %q, want empty", plain.ProvisionMethod)
	}
}

// An LXD virtual-machine maps Type=vm; a stopped container -> shutoff.
func TestInstanceToVM_VMTypeAndStates(t *testing.T) {
	lxdVM := instanceToVM(&api.Instance{
		Name: "vm1", Status: "Running", Type: string(api.InstanceTypeVM),
	})
	if lxdVM.Type != "vm" {
		t.Errorf("lxd VM type = %q, want vm", lxdVM.Type)
	}
	stopped := instanceToVM(&api.Instance{Name: "c1", Status: "Stopped", Type: "container"})
	if stopped.State != models.VMStateShutoff {
		t.Errorf("stopped state = %q, want shutoff", stopped.State)
	}
	frozen := instanceToVM(&api.Instance{Name: "c2", Status: "Frozen", Type: "container"})
	if frozen.State != models.VMStatePaused {
		t.Errorf("frozen state = %q, want paused", frozen.State)
	}
}

func TestParseMemoryMB(t *testing.T) {
	// Per the Incus reference ("Units for storage, memory and network
	// limits"), the plain spellings are DECIMAL (GB = 1000^3) and only
	// the iB spellings are binary. The returned unit is MiB, matching
	// the writer side (formatMemoryMB emits "%dMiB") so an edit/save
	// round trip does not drift: 2GB = 2e9 bytes = 1907 MiB.
	cases := map[string]int64{
		"1GiB": 1024, "2GB": 1907, "512MiB": 512, "256MB": 244,
		"": 0, "bogus": 0, "1KiB": 1,
		// Case-insensitive: Incus accepts these and they used to
		// parse as 0, showing the instance with no RAM at all.
		"4gib": 4096, "4GIB": 4096, "512mib": 512, "2gb": 1907,
		// A bare number is a byte count.
		"2147483648": 2048,
	}
	for in, want := range cases {
		if got := parseMemoryMB(in); got != want {
			t.Errorf("parseMemoryMB(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestParseIntConfig(t *testing.T) {
	if parseIntConfig("4") != 4 {
		t.Error("plain int should parse")
	}
	if parseIntConfig("2-4") != 0 || parseIntConfig("50%") != 0 || parseIntConfig("") != 0 {
		t.Error("ranges/percentages/empty should map to 0")
	}
}

// TestIncusBackendFailSafe: every not-yet-implemented operation returns
// the ErrNotImplemented sentinel (which the handlers surface as 501).
func TestIncusBackendFailSafe(t *testing.T) {
	b := &IncusBackend{} // no client needed for stubs
	ops := []func() error{
		func() error { _, err := b.ListSnapshots("x"); return err },
		func() error { _, err := b.ListStoragePools(); return err },
		func() error { return b.AttachDisk("x", models.AttachDiskRequest{}) },
		func() error { return b.ExportDomainOVA(context.Background(), "x", compute.OVAOptions{}, nil) },
		func() error { _, err := b.ListHostUSBDevices(); return err },
	}
	for i, op := range ops {
		if err := op(); !errors.Is(err, compute.ErrNotImplemented) {
			t.Errorf("op %d: err = %v, want compute.ErrNotImplemented", i, err)
		}
	}
	if c := b.Capabilities(); c.SupportsOVA || c.SupportsVNC || c.SupportsSnapshots {
		t.Errorf("LXD must not advertise OVA/VNC/snapshots, got %+v", c)
	}
	if c := b.Capabilities(); !c.SupportsSerialConsole {
		t.Error("LXD advertises the interactive serial console since Fase 2")
	}
}

// fakeLXDServer is a minimal LXD daemon over a unix socket: enough for
// ConnectIncusUnix (GET /1.0) and GetInstances (GET /1.0/instances).
func fakeLXDServer(t *testing.T, instances []api.Instance) string {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "unix.socket")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/1.0", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"type":"sync","status":"Success","status_code":200,"metadata":{"api_extensions":["instances","snapshots","resources","networks"],"api_status":"stable","api_version":"1.0","auth":"trusted","public":false,"environment":{"server_version":"6.0.0-fake","certificate":""}}}`)
	})
	mux.HandleFunc("/1.0/instances", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		meta, _ := json.Marshal(instances)
		fmt.Fprintf(w, `{"type":"sync","status":"Success","status_code":200,"metadata":%s}`, meta)
	})
	go http.Serve(l, mux)
	t.Cleanup(func() { _ = l.Close(); _ = os.Remove(sock) })
	return sock
}

// TestIncusBackendConnectAndList is the Fase 1 gate: connect to the LXD
// daemon over a unix socket (simulated) and list instances mapped to the
// neutral model — the exact path the backend follows in production.
func TestIncusBackendConnectAndList(t *testing.T) {
	instances := []api.Instance{
		{Name: "web", Status: "Running", Type: "container",
			InstancePut: api.InstancePut{Config: map[string]string{"limits.cpu": "2", "limits.memory": "1GiB"}}},
		{Name: "db", Status: "Stopped", Type: "container",
			InstancePut: api.InstancePut{Config: map[string]string{"limits.memory": "512MiB"}}},
	}
	sock := fakeLXDServer(t, instances)

	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatalf("connect to LXD socket: %v", err)
	}
	if v, err := b.ServerInfo(); err != nil || v != "6.0.0-fake" {
		t.Fatalf("ServerInfo = %q, %v", v, err)
	}
	vms, err := b.ListDomains()
	if err != nil {
		t.Fatalf("list instances: %v", err)
	}
	if len(vms) != 2 {
		t.Fatalf("got %d instances, want 2: %+v", len(vms), vms)
	}
	if vms[0].Name != "web" || vms[0].State != models.VMStateRunning || vms[0].RAMMB != 1024 {
		t.Errorf("web mapping wrong: %+v", vms[0])
	}
	if vms[1].Name != "db" || vms[1].State != models.VMStateShutoff || vms[1].Hypervisor != "incus" {
		t.Errorf("db mapping wrong: %+v", vms[1])
	}
}

// TestNewIncusBackendMissingSocket: a missing socket returns an error so
// the caller can degrade to KVM-only (fail-safe, no crash).
func TestNewIncusBackendMissingSocket(t *testing.T) {
	_, err := NewIncusBackend(filepath.Join(t.TempDir(), "no-such.socket"))
	if err == nil {
		t.Fatal("expected connection error for a missing socket")
	}
	if strings.Contains(err.Error(), "panic") {
		t.Fatalf("should be a clean error, got %v", err)
	}
}

// The official client import must not leak into the neutral interface:
// compute.Backend is implemented by *IncusBackend (compile-time check).
var _ compute.Backend = (*IncusBackend)(nil)

func TestIncusDevicesMapping(t *testing.T) {
	inst := &api.Instance{
		Name:   "ct1",
		Status: "Running",
		Type:   "container",
		InstancePut: api.InstancePut{
			Config: map[string]string{
				"limits.cpu":    "4",
				"limits.memory": "2GiB",
			},
			Devices: map[string]map[string]string{
				"root": {
					"type": "disk",
					"pool": "default",
					"size": "20GiB",
				},
				"data": {
					"type":   "disk",
					"source": "/var/data",
					"path":   "/mnt/data",
					"size":   "50GiB",
				},
				"shared-docs": {
					"type":     "disk",
					"source":   "/home/user/docs",
					"path":     "/mnt/docs",
					"readonly": "true",
				},
				"usb-yubikey": {
					"type":      "usb",
					"vendorid":  "1050",
					"productid": "0407",
				},
			},
		},
	}

	vm := instanceToVM(inst)
	if len(vm.Disks) != 2 {
		t.Fatalf("expected 2 disks, got %d", len(vm.Disks))
	}
	if len(vm.SharedFolders) != 1 {
		t.Fatalf("expected 1 shared folder, got %d", len(vm.SharedFolders))
	}
	if vm.SharedFolders[0].Tag != "docs" || !vm.SharedFolders[0].ReadOnly || vm.SharedFolders[0].HostPath != "/home/user/docs" {
		t.Errorf("unexpected shared folder: %+v", vm.SharedFolders[0])
	}
	if len(vm.USBDevices) != 1 {
		t.Fatalf("expected 1 USB device, got %d", len(vm.USBDevices))
	}
	if vm.USBDevices[0].VendorID != "0x1050" || vm.USBDevices[0].ProductID != "0x0407" {
		t.Errorf("unexpected USB device: %+v", vm.USBDevices[0])
	}
}

func TestValidateProfiles(t *testing.T) {
	if err := validateProfiles([]string{"default"}); err != nil {
		t.Errorf("default profile should be valid: %v", err)
	}
	if err := validateProfiles([]string{"default", "gpu"}); err != nil {
		t.Errorf("multi profile should be valid: %v", err)
	}
	for _, bad := range []string{"", " has space", "tab\t", "new\nline"} {
		if err := validateProfiles([]string{bad}); err == nil {
			t.Errorf("profile %q should be rejected", bad)
		}
	}
}

func TestInstanceToVM_Advanced(t *testing.T) {
	inst := &api.Instance{
		Name:   "web",
		Status: "Running",
		Type:   "container",
		InstancePut: api.InstancePut{
			Config: map[string]string{
				"security.privileged": "true",
				"security.nesting":    "true",
				"boot.autostart":      "false",
				"user.webkvm.desc":    `{"alias":"Web Server","notes":"production","cover":"/api/covers/web.png","groups":["prod","web"],"owner_id":"admin","template":true,"ci_user":"demo"}`,
			},
			Profiles: []string{"default", "gpu"},
		},
	}
	vm := instanceToVM(inst)
	if !vm.Privileged {
		t.Error("expected Privileged=true from security.privileged=true")
	}
	if !vm.Nesting {
		t.Error("expected Nesting=true from security.nesting=true")
	}
	if vm.Autostart {
		t.Error("expected Autostart=false from boot.autostart=false")
	}
	if len(vm.Profiles) != 2 || vm.Profiles[0] != "default" || vm.Profiles[1] != "gpu" {
		t.Errorf("Profiles = %v, want [default gpu]", vm.Profiles)
	}
	if vm.Alias != "Web Server" {
		t.Errorf("Alias = %q, want %q", vm.Alias, "Web Server")
	}
	if vm.Cover != "/api/covers/web.png" {
		t.Errorf("Cover = %q, want %q", vm.Cover, "/api/covers/web.png")
	}
	if len(vm.Groups) != 2 || vm.Groups[0] != "prod" || vm.Groups[1] != "web" {
		t.Errorf("Groups = %v, want [prod web]", vm.Groups)
	}
	if vm.ProvisionMethod != "cloud-init" {
		t.Errorf("ProvisionMethod = %q, want %q", vm.ProvisionMethod, "cloud-init")
	}
}

// fakeInstanceServer serves a single container instance over a unix socket
// for UpdateDomain tests (GET /1.0 + GET /1.0/instances/<name>).
func fakeInstanceServer(t *testing.T, inst api.Instance) string {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "unix.socket")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/1.0", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"type":"sync","status":"Success","status_code":200,"metadata":{"api_extensions":["instances"],"api_status":"stable","api_version":"1.0","auth":"trusted","public":false,"environment":{"server_version":"6.0.0-fake","certificate":""}}}`)
	})
	mux.HandleFunc("/1.0/instances/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		meta, _ := json.Marshal(inst)
		fmt.Fprintf(w, `{"type":"sync","status":"Success","status_code":200,"metadata":%s}`, meta)
	})
	go http.Serve(l, mux)
	t.Cleanup(func() { _ = l.Close(); _ = os.Remove(sock) })
	return sock
}

func TestUpdateDomain_PrivilegedHotChangeLocked(t *testing.T) {
	inst := api.Instance{
		Name:       "web",
		Status:     "Running",
		StatusCode: api.Running,
		Type:       "container",
		InstancePut: api.InstancePut{
			Config:   map[string]string{"security.privileged": "false"},
			Profiles: []string{"default"},
		},
	}
	b, err := NewIncusBackend(fakeInstanceServer(t, inst))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	priv := true
	_, err = b.UpdateDomain("web", models.UpdateVMRequest{Privileged: &priv, Scope: models.MediaScope{Admin: true}})
	if err == nil {
		t.Fatal("expected an error when toggling security.privileged on a running container")
	}
	if !strings.Contains(err.Error(), "stop it first") {
		t.Errorf("error should ask to stop the container, got: %v", err)
	}
}

// fakeInstanceStateServer serves a container plus its live state (with a LAN
// IPv4 on eth0) so GetDomain/ListDomains can surface the IP, fixing the
// "containers look isolated" UI issue.
func fakeInstanceStateServer(t *testing.T, inst api.Instance, ip string) string {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "unix.socket")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/1.0", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"type":"sync","status":"Success","status_code":200,"metadata":{"api_extensions":["instances"],"api_status":"stable","api_version":"1.0","auth":"trusted","public":false,"environment":{"server_version":"6.0.0-fake","certificate":""}}}`)
	})
	mux.HandleFunc("/1.0/instances", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		meta, _ := json.Marshal([]api.Instance{inst})
		fmt.Fprintf(w, `{"type":"sync","status":"Success","status_code":200,"metadata":%s}`, meta)
	})
	mux.HandleFunc("/1.0/instances/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/state") {
			state := fmt.Sprintf(`{"type":"sync","status":"Success","status_code":200,"metadata":{"status":"Running","pid":1234,"network":{"eth0":{"addresses":[{"family":"inet","address":%q,"netmask":"24","scope":"global"}],"hwaddr":"00:16:3e:aa:bb:cc","mtu":1500,"state":"up","type":"broadcast"},"lo":{"addresses":[{"family":"inet","address":"127.0.0.1","netmask":"8","scope":"local"}],"mtu":65536,"state":"up","type":"loopback"}}}}`, ip)
			fmt.Fprint(w, state)
			return
		}
		meta, _ := json.Marshal(inst)
		fmt.Fprintf(w, `{"type":"sync","status":"Success","status_code":200,"metadata":%s}`, meta)
	})
	go http.Serve(l, mux)
	t.Cleanup(func() { _ = l.Close(); _ = os.Remove(sock) })
	return sock
}

func TestIncusBackendSurfacesContainerIP(t *testing.T) {
	inst := api.Instance{
		Name:       "wk-lan",
		Status:     "Running",
		StatusCode: api.Running,
		Type:       "container",
		InstancePut: api.InstancePut{
			Config:   map[string]string{"limits.cpu": "2"},
			Profiles: []string{"default"},
		},
	}
	b, err := NewIncusBackend(fakeInstanceStateServer(t, inst, "192.168.1.121"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	vm, err := b.GetDomain("wk-lan")
	if err != nil {
		t.Fatalf("GetDomain: %v", err)
	}
	if vm.IP != "192.168.1.121" {
		t.Errorf("GetDomain IP = %q, want 192.168.1.121 (container must show its LAN IP, not look isolated)", vm.IP)
	}
	if len(vm.IPs) != 1 || vm.IPs[0] != "192.168.1.121" {
		t.Errorf("GetDomain IPs = %v, want [192.168.1.121]", vm.IPs)
	}

	vms, err := b.ListDomains()
	if err != nil {
		t.Fatalf("ListDomains: %v", err)
	}
	if len(vms) != 1 || vms[0].IP != "192.168.1.121" {
		t.Errorf("ListDomains IP = %+v, want the container LAN IP surfaced", vms)
	}
	if len(vms[0].IPs) != 1 || vms[0].IPs[0] != "192.168.1.121" {
		t.Errorf("ListDomains IPs = %v, want [192.168.1.121]", vms[0].IPs)
	}
}

func TestInstanceIPFallbackAnyInterface(t *testing.T) {
	if got := instanceIP(nil); got != "" {
		t.Errorf("nil state: got %q, want empty", got)
	}
	st := &api.InstanceState{
		Network: map[string]api.InstanceStateNetwork{
			"eth0": {Addresses: []api.InstanceStateNetworkAddress{
				{Family: "inet6", Address: "fd66::1"},
			}},
			"eth1": {Addresses: []api.InstanceStateNetworkAddress{
				{Family: "inet", Address: "10.0.0.7"},
			}},
		},
	}
	if got := instanceIP(st); got != "10.0.0.7" {
		t.Errorf("eth0 without IPv4 should fall back to eth1: got %q", got)
	}
}

// TestInstanceIPsAll: a container with several NICs must expose EVERY IPv4,
// eth0 first — the whole reason IPs[] exists (one IP per interface).
func TestInstanceIPsAll(t *testing.T) {
	st := &api.InstanceState{
		Network: map[string]api.InstanceStateNetwork{
			"eth0": {Addresses: []api.InstanceStateNetworkAddress{
				{Family: "inet", Address: "192.168.1.121"},
				{Family: "inet", Address: "192.168.1.121"}, // duplicate
			}},
			"eth1": {Addresses: []api.InstanceStateNetworkAddress{
				{Family: "inet", Address: "100.0.0.118"},
			}},
			"lo": {Addresses: []api.InstanceStateNetworkAddress{
				{Family: "inet", Address: "127.0.0.1"},
			}},
		},
	}
	got := instanceIPs(st)
	want := []string{"192.168.1.121", "100.0.0.118"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("instanceIPs = %v, want %v (all NICs, deduped, no loopback)", got, want)
	}
	if instanceIP(st) != "192.168.1.121" {
		t.Errorf("instanceIP should return the primary (eth0): %v", instanceIP(st))
	}
}

func TestBridgeForNetwork(t *testing.T) {
	b := &IncusBackend{}

	// Empty network: uses the host's PHYSICAL bridge when present, else
	// fails with the fatal no-physical-bridge error (never virbr0/lxdbr0).
	if real := findAnyPhysicalBridge(); real != "" {
		if br, err := b.bridgeForNetwork(""); err != nil || br != real {
			t.Errorf("empty network: bridge=%q err=%v (want %q)", br, err, real)
		}
	} else if _, err := b.bridgeForNetwork(""); !errors.Is(err, compute.ErrNoPhysicalBridge) {
		t.Errorf("empty network without a physical bridge: err=%v, want ErrNoPhysicalBridge", err)
	}

	// A named network must BE a real host Linux bridge. Logical names
	// ("webkvm-bridge", "default") are rejected — never a logical→physical
	// guess. Existing NAT bridges are explicit choices (below).
	for _, bad := range []string{"webkvm-bridge", "default", "lan", "does-not-exist"} {
		if _, err := b.bridgeForNetwork(bad); !errors.Is(err, compute.ErrNoPhysicalBridge) {
			t.Errorf("bridgeForNetwork(%q): want ErrNoPhysicalBridge, got %v", bad, err)
		}
	}

	// A named REAL physical bridge is used directly as the NIC parent.
	if real := findAnyPhysicalBridge(); real != "" {
		if br, err := b.bridgeForNetwork(real); err != nil || br != real {
			t.Errorf("named physical bridge: bridge=%q err=%v (want %q)", br, err, real)
		}
	}

	// Explicitly selected NAT bridges are allowed when they exist; only
	// the empty/auto path insists on a physical bridge.
	for _, nat := range []string{"virbr0", "incusbr0"} {
		if isLinuxBridge(nat) {
			if br, err := b.bridgeForNetwork(nat); err != nil || br != nat {
				t.Errorf("named NAT bridge %q: bridge=%q err=%v", nat, br, err)
			}
		}
	}
}

// findAnyPhysicalBridge returns the host's primary PHYSICAL Linux bridge
// matching incusMainBridge() behavior.
func findAnyPhysicalBridge() string {
	return incusMainBridge()
}

// TestParseTransferPercent pins the parsing of Incus's progress
// metadata, which is a display string rather than a number.
//
// A misparse is not cosmetic: the value drives the progress bar, and
// accepting garbage as a percentage would make a move appear finished
// while it is still copying.
func TestParseTransferPercent(t *testing.T) {
	ok := map[string]float64{
		"45% (123.45MB/s)": 45,
		"0% (0B/s)":        0,
		"100% (1.2GB/s)":   100,
		" 7.5% (4MB/s)":    7.5,
	}
	for in, want := range ok {
		got, valid := parseTransferPercent(in)
		if !valid || got != want {
			t.Errorf("parseTransferPercent(%q) = %v,%v; want %v,true", in, got, valid, want)
		}
	}

	// No percentage to be had: a byte counter with no total, an empty
	// string, or a figure outside 0-100 that can only be a misread.
	for _, in := range []string{
		"", "1.20GB (45.00MB/s)", "%", "abc% (1MB/s)", "-5% (1MB/s)", "140% (1MB/s)",
	} {
		if got, valid := parseTransferPercent(in); valid {
			t.Errorf("parseTransferPercent(%q) = %v,true; want rejected", in, got)
		}
	}
}

// TestInstanceRootPool: the pool of an instance's root disk decides
// whether a move is a no-op. Profiles matter — a container that took
// its root from the default profile has no "root" entry of its own, and
// missing that would let a same-pool move run as a full copy.
func TestInstanceRootPool(t *testing.T) {
	b := &IncusBackend{}

	cases := map[string]struct {
		inst *api.Instance
		want string
	}{
		"own device": {&api.Instance{InstancePut: api.InstancePut{
			Devices: map[string]map[string]string{
				"root": {"type": "disk", "path": "/", "pool": "Lexar-Contenedores"},
			},
		}}, "Lexar-Contenedores"},
		"from profile": {&api.Instance{
			ExpandedDevices: map[string]map[string]string{
				"root": {"type": "disk", "path": "/", "pool": "webkvm-incus"},
			},
		}, "webkvm-incus"},
		"no root disk": {&api.Instance{InstancePut: api.InstancePut{
			Devices: map[string]map[string]string{
				"eth0": {"type": "nic", "network": "vmbr0"},
			},
		}}, ""},
		// A root device that names no pool tells us nothing; reporting
		// "" lets the move proceed rather than guessing.
		"root without pool": {&api.Instance{InstancePut: api.InstancePut{
			Devices: map[string]map[string]string{"root": {"type": "disk", "path": "/"}},
		}}, ""},
		"nil": {nil, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := b.instanceRootPool(c.inst); got != c.want {
				t.Errorf("instanceRootPool = %q, want %q", got, c.want)
			}
		})
	}
}

func TestParseIncusGuestTelemetry(t *testing.T) {
	raw := `6.8.0-45-generic
x86_64
NAME="Ubuntu"
VERSION="24.04.1 LTS (Noble Numbat)"
ID=ubuntu
VERSION_ID="24.04"
PRETTY_NAME="Ubuntu 24.04.1 LTS"
---DF---
/dev/sda1      10485760   3145728   7340032      30% /
`
	var info compute.GuestInfo
	parseIncusGuestTelemetry(raw, &info)
	if info.OS == nil {
		t.Fatal("expected OS info to be populated")
	}
	if info.OS.ID != "ubuntu" || info.OS.PrettyName != "Ubuntu 24.04.1 LTS" || info.OS.KernelRelease != "6.8.0-45-generic" || info.OS.Machine != "x86_64" {
		t.Errorf("unexpected OS info: %+v", info.OS)
	}
	if len(info.Filesystems) != 1 {
		t.Fatalf("expected 1 filesystem, got %d", len(info.Filesystems))
	}
	fs := info.Filesystems[0]
	if fs.Mountpoint != "/" || fs.TotalBytes != 10485760*1024 || fs.UsedBytes != 3145728*1024 || fs.UsedPct != 30 {
		t.Errorf("unexpected filesystem: %+v", fs)
	}
}

func TestIncusGuestStubsRequireClient(t *testing.T) {
	b := &IncusBackend{}
	if _, err := b.GetGuestInfo("ct1"); !errors.Is(err, compute.ErrNotImplemented) {
		t.Errorf("GetGuestInfo err = %v, want ErrNotImplemented", err)
	}
	if _, err := b.GuestExec("ct1", "id", nil, 5); !errors.Is(err, compute.ErrNotImplemented) {
		t.Errorf("GuestExec err = %v, want ErrNotImplemented", err)
	}
}
