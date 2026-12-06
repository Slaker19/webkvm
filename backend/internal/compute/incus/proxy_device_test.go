package incus

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

func TestInstanceToVM_ProxyDevices(t *testing.T) {
	inst := &api.Instance{
		Name:   "ct1",
		Status: "Running",
		Type:   "container",
		InstancePut: api.InstancePut{
			Devices: map[string]map[string]string{
				"proxy1": {
					"type":    "proxy",
					"listen":  "udp:0.0.0.0:5353",
					"connect": "udp:127.0.0.1:53",
					"nat":     "false",
				},
				"proxy0": {
					"type":    "proxy",
					"listen":  "tcp:0.0.0.0:8080",
					"connect": "tcp:127.0.0.1:80",
					"nat":     "true",
				},
			},
		},
	}
	vm := instanceToVM(inst)
	if len(vm.ProxyDevices) != 2 {
		t.Fatalf("got %d proxy devices, want 2", len(vm.ProxyDevices))
	}
	if vm.ProxyDevices[0] != (models.ProxyDevice{
		Name:    "proxy0",
		Listen:  "tcp:0.0.0.0:8080",
		Connect: "tcp:127.0.0.1:80",
		NAT:     true,
	}) {
		t.Errorf("proxy0 = %+v", vm.ProxyDevices[0])
	}
	if vm.ProxyDevices[1] != (models.ProxyDevice{
		Name:    "proxy1",
		Listen:  "udp:0.0.0.0:5353",
		Connect: "udp:127.0.0.1:53",
		NAT:     false,
	}) {
		t.Errorf("proxy1 = %+v", vm.ProxyDevices[1])
	}
}

func TestBuildIncusProxyDeviceJSON(t *testing.T) {
	dev := buildIncusProxyDevice(models.AttachProxyRequest{
		Listen:  "tcp:0.0.0.0:8080",
		Connect: "tcp:127.0.0.1:80",
		NAT:     true,
	})
	raw, err := json.Marshal(dev)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"type":    "proxy",
		"listen":  "tcp:0.0.0.0:8080",
		"connect": "tcp:127.0.0.1:80",
		"nat":     "true",
	}
	for k, wv := range want {
		if decoded[k] != wv {
			t.Errorf("json[%q] = %q, want %q", k, decoded[k], wv)
		}
	}
}

func TestIncusBackendProxyLifecycle(t *testing.T) {
	sock, _ := newFakeLXD3(t, map[string]*api.Instance{"ct1": initialContainer()}, nil)
	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatal(err)
	}

	// Auto-named attach (proxy0)
	if err := b.AttachProxyDevice("ct1", models.AttachProxyRequest{
		Listen:  "tcp:0.0.0.0:8080",
		Connect: "tcp:127.0.0.1:80",
		NAT:     true,
	}); err != nil {
		t.Fatalf("AttachProxyDevice auto-named: %v", err)
	}

	// Named attach
	if err := b.AttachProxyDevice("ct1", models.AttachProxyRequest{
		Name:    "metrics",
		Listen:  "tcp:127.0.0.1:9100",
		Connect: "tcp:127.0.0.1:9100",
	}); err != nil {
		t.Fatalf("AttachProxyDevice named: %v", err)
	}

	// Duplicate named attach -> ErrDeviceAlreadyExists
	err = b.AttachProxyDevice("ct1", models.AttachProxyRequest{
		Name:    "metrics",
		Listen:  "tcp:127.0.0.1:9101",
		Connect: "tcp:127.0.0.1:9101",
	})
	if !errors.Is(err, compute.ErrDeviceAlreadyExists) {
		t.Fatalf("duplicate attach err = %v, want ErrDeviceAlreadyExists", err)
	}

	// Verify raw Incus instance JSON/devices
	inst, _, err := b.client.GetInstance("ct1")
	if err != nil {
		t.Fatal(err)
	}
	p0 := inst.Devices["proxy0"]
	if p0["type"] != "proxy" || p0["listen"] != "tcp:0.0.0.0:8080" || p0["connect"] != "tcp:127.0.0.1:80" || p0["nat"] != "true" {
		t.Fatalf("incus devices[proxy0] = %+v", p0)
	}
	pm := inst.Devices["metrics"]
	if pm["type"] != "proxy" || pm["nat"] != "false" {
		t.Fatalf("incus devices[metrics] = %+v", pm)
	}

	// Verify GetDomain lists both
	vm, err := b.GetDomain("ct1")
	if err != nil {
		t.Fatal(err)
	}
	if len(vm.ProxyDevices) != 2 {
		t.Fatalf("vm.ProxyDevices len = %d, want 2: %+v", len(vm.ProxyDevices), vm.ProxyDevices)
	}

	// Detach existing
	if err := b.DetachProxyDevice("ct1", "proxy0"); err != nil {
		t.Fatalf("DetachProxyDevice: %v", err)
	}
	vm, _ = b.GetDomain("ct1")
	if len(vm.ProxyDevices) != 1 || vm.ProxyDevices[0].Name != "metrics" {
		t.Fatalf("after detach: %+v", vm.ProxyDevices)
	}

	// Detach missing -> ErrDeviceNotFound
	if err := b.DetachProxyDevice("ct1", "proxy0"); !errors.Is(err, compute.ErrDeviceNotFound) {
		t.Fatalf("detach missing err = %v, want ErrDeviceNotFound", err)
	}
	// Detach non-proxy device (e.g. root disk) -> ErrDeviceNotFound
	if err := b.DetachProxyDevice("ct1", "root"); !errors.Is(err, compute.ErrDeviceNotFound) {
		t.Fatalf("detach non-proxy err = %v, want ErrDeviceNotFound", err)
	}
}

func TestIncusBackendProxyValidationBeforeClientCall(t *testing.T) {
	sock, _ := newFakeLXD3(t, map[string]*api.Instance{"ct1": initialContainer()}, nil)
	b, err := NewIncusBackend(sock)
	if err != nil {
		t.Fatal(err)
	}
	err = b.AttachProxyDevice("ct1", models.AttachProxyRequest{
		Listen:  "http:0.0.0.0:8080",
		Connect: "tcp:127.0.0.1:80",
	})
	if !errors.Is(err, compute.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput, got %v", err)
	}
}
