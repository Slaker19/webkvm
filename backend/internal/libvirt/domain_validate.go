package libvirt

import (
	"fmt"
	"regexp"

	"webkvm/internal/models"
)

// maxVCPUs is the most vCPUs any machine type of QEMU takes. A negative
// number must never reach libvirt: it reads it as an unsigned one and the
// daemon dies allocating the vCPUs.
const maxVCPUs = 4096

var (
	cpuFlagRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	cpuModelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	machineRE  = regexp.MustCompile(`^(q35|i440fx|pc|pc-(q35|i440fx)-[A-Za-z0-9._-]{1,32})$`)
)

// libvirtCPUMode gives the name libvirt has for a CPU mode of the API, where
// "maximum" is "max".
func libvirtCPUMode(mode string) string {
	if mode == "max" {
		return "maximum"
	}
	return mode
}

func validateCPUMode(mode string) error {
	switch mode {
	case "", "host-passthrough", "host-model", "custom", "max", "maximum":
		return nil
	}
	return badInput("cpu_mode must be one of: host-passthrough, host-model, max, custom")
}

func validateGraphicsType(kind string) error {
	switch kind {
	case "", "vnc", "spice", "both", "none":
		return nil
	}
	return badInput("graphics_type must be one of: vnc, spice, both, none")
}

func validateTuning(vcpus, cpuUnits, iothreads int) error {
	if vcpus < 1 || vcpus > maxVCPUs {
		return badInput("vcpus must be between 1 and %d", maxVCPUs)
	}
	// 0 means the default of the host.
	if cpuUnits != 0 && (cpuUnits < 2 || cpuUnits > 262144) {
		return badInput("cpu_units must be between 2 and 262144, or 0 for the default")
	}
	if iothreads < 0 || iothreads > 64 {
		return badInput("iothreads must be between 0 and 64")
	}
	return nil
}

// validateUpdate rejects what libvirt would refuse, or worse, before anything
// of the VM changes. A rename is applied on its own, so a later error would
// leave the change half done.
func validateUpdate(req models.UpdateVMRequest) error {
	vcpus := 1
	if req.VCPUs != nil {
		vcpus = *req.VCPUs
	}
	if err := validateTuning(vcpus, deref(req.CPUUnits), deref(req.IOThreads)); err != nil {
		return err
	}
	for _, f := range []struct {
		value *string
		check func(string) error
	}{
		{req.CPUMode, validateCPUMode},
		{req.CPUModel, checkCPUModelName},
		{req.GraphicsType, validateGraphicsType},
		{req.Chipset, validateChipset},
		{req.VideoModel, validateVideoModel},
		{req.NetworkModel, validateNetworkModel},
		{req.AudioModel, validateAudioModel},
	} {
		if f.value == nil {
			continue
		}
		if err := f.check(*f.value); err != nil {
			return err
		}
	}
	if req.CPUMode != nil && *req.CPUMode == "custom" && req.CPUModel != nil {
		if err := validateCPUModel(*req.CPUModel); err != nil {
			return err
		}
	}
	return validateCPUFlags(req.CPUFlags)
}

func validateChipset(chipset string) error {
	if !machineRE.MatchString(chipset) {
		return badInput("chipset must be q35 or i440fx")
	}
	return nil
}

func checkCPUModelName(model string) error {
	if model != "" && !cpuModelRE.MatchString(model) {
		return badInput("invalid CPU model %q", model)
	}
	return nil
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// inputError is an ErrInvalidInput whose text is only the reason.
type inputError string

func (e inputError) Error() string        { return string(e) }
func (e inputError) Is(target error) bool { return target == ErrInvalidInput }

func badInput(format string, args ...any) error { return inputError(fmt.Sprintf(format, args...)) }

// missingError is an ErrDeviceNotFound that names the device.
type missingError string

func (e missingError) Error() string        { return string(e) }
func (e missingError) Is(target error) bool { return target == ErrDeviceNotFound }

func noDevice(format string, args ...any) error { return missingError(fmt.Sprintf(format, args...)) }
