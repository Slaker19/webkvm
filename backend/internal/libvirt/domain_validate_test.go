package libvirt

import (
	"errors"
	"strings"
	"testing"

	"webkvm/internal/models"
)

func ptr[T any](v T) *T { return &v }

// A negative vCPU count reached libvirt as an unsigned number and killed its
// daemon, and a quote in a CPU flag came back from libvirt as XML of its own.
func TestValidateUpdateRejects(t *testing.T) {
	for name, req := range map[string]models.UpdateVMRequest{
		"negative vcpus":   {VCPUs: ptr(-1)},
		"no vcpus":         {VCPUs: ptr(0)},
		"too many vcpus":   {VCPUs: ptr(5000)},
		"cpu units":        {CPUUnits: ptr(-3)},
		"iothreads":        {IOThreads: ptr(9999)},
		"cpu mode":         {CPUMode: ptr("zzz")},
		"cpu model":        {CPUModel: ptr("a</model><x/>")},
		"flag with quote":  {CPUFlags: []string{"+x'/></cpu><devices>"}},
		"flag with markup": {CPUFlags: []string{"zz<x>"}},
		"chipset":          {Chipset: ptr("zzz")},
		"graphics":         {GraphicsType: ptr("zzz")},
	} {
		if err := validateUpdate(req); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	ok := models.UpdateVMRequest{
		VCPUs: ptr(4), CPUUnits: ptr(0), IOThreads: ptr(1), CPUMode: ptr("max"),
		CPUFlags: []string{"+aes", "-hle", "sse4.1", ""}, Chipset: ptr("pc-q35-10.2"), GraphicsType: ptr("both"),
	}
	if err := validateUpdate(ok); err != nil {
		t.Fatal(err)
	}
	if err := validateUpdate(models.UpdateVMRequest{}); err != nil {
		t.Fatal(err)
	}
}

func TestMaxCPUModeIsMaximumForLibvirt(t *testing.T) {
	if x := buildCPUXML("max", "", nil, nil, nil, nil); !strings.Contains(x, "mode='maximum'") {
		t.Fatal(x)
	}
}
