package libvirt

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"libvirt.org/go/libvirt"

	"webkvm/internal/models"
)

func TestStalled(t *testing.T) {
	for _, tc := range []struct {
		name string
		info *libvirt.DomainControlInfo
		err  error
		want bool
	}{
		{"idle", &libvirt.DomainControlInfo{State: libvirt.DOMAIN_CONTROL_OK}, nil, false},
		{"a command in flight", &libvirt.DomainControlInfo{State: libvirt.DOMAIN_CONTROL_OCCUPIED, StateTime: 40}, nil, false},
		{"no answer", &libvirt.DomainControlInfo{State: libvirt.DOMAIN_CONTROL_OCCUPIED, StateTime: 1500}, nil, true},
		{"a long job", &libvirt.DomainControlInfo{State: libvirt.DOMAIN_CONTROL_JOB, StateTime: 90000}, nil, false},
		{"unsupported", nil, errors.New("no"), false},
	} {
		if got := stalled(tc.info, tc.err); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestActivationErrorSaysWhenTheOutcomeIsUnknown(t *testing.T) {
	if err := activationError(libvirt.Error{Domain: libvirt.FROM_RPC, Message: "reset"}); !strings.Contains(err.Error(), "may still complete") {
		t.Error(err)
	}
	if err := activationError(libvirt.Error{Domain: libvirt.FROM_QEMU, Message: "no KVM"}); strings.Contains(err.Error(), "may still complete") {
		t.Error(err)
	}
	if activationError(nil) != nil {
		t.Error("success became an error")
	}
}

func TestKnownVMsAreForgottenAndNotShared(t *testing.T) {
	c := &Connector{}
	vm := models.VM{ID: "a", Disks: []models.DiskInfo{{Name: "d"}}}
	c.remember(vm)
	c.remember(models.VM{ID: "b"})
	vm.Disks[0].Name = "changed"
	if v, _ := c.known.Load("a"); v.(models.VM).Disks[0].Name != "d" {
		t.Error("the stored copy follows its caller")
	}
	c.forgetOthers([]models.VM{{ID: "a"}})
	if _, ok := c.known.Load("b"); ok {
		t.Error("a deleted domain is still known")
	}
}

// One VM that never answers must not stop the metrics of the others.
func TestSampleSkipsAStuckDomain(t *testing.T) {
	m := NewMetricsCollector(nil, nil)
	release := make(chan struct{})
	defer close(release)
	var n atomic.Int32
	for range 3 {
		m.sample("stuck", 10*time.Millisecond, func() { n.Add(1); <-release })
	}
	ran := false
	m.sample("fine", time.Second, func() { ran = true })
	if n.Load() != 1 || !ran {
		t.Fatalf("stuck sampled %d times, the other one: %v", n.Load(), ran)
	}
	// Each stuck domain keeps a call on the shared connection: stop in time.
	for _, id := range []string{"s2", "s3", "s4", "s5"} {
		m.sample(id, time.Millisecond, func() { n.Add(1); <-release })
	}
	if n.Load() != maxStuckSamples {
		t.Fatalf("%d domains hold a call, want %d", n.Load(), maxStuckSamples)
	}
}
