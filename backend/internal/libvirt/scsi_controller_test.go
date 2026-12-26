package libvirt

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"libvirt.org/go/libvirt"
)

type fakeSCSIDomain struct {
	live, config string
	attached     []libvirt.DomainDeviceModifyFlags
	err          error
}

func (d *fakeSCSIDomain) GetXMLDesc(flags libvirt.DomainXMLFlags) (string, error) {
	if flags == libvirt.DOMAIN_XML_INACTIVE {
		return d.config, nil
	}
	return d.live, nil
}

func (d *fakeSCSIDomain) AttachDeviceFlags(xml string, flags libvirt.DomainDeviceModifyFlags) error {
	if !strings.Contains(xml, "model='virtio-scsi'") {
		return errors.New("unexpected device " + xml)
	}
	d.attached = append(d.attached, flags)
	return d.err
}

func TestEnsureSCSIController(t *testing.T) {
	const (
		config = libvirt.DOMAIN_DEVICE_MODIFY_CONFIG
		live   = libvirt.DOMAIN_DEVICE_MODIFY_LIVE
		with   = `<devices><controller type='scsi' index='0' model='lsilogic'/></devices>`
		none   = `<devices><controller type='sata' index='0'/></devices>`
	)
	for _, tc := range []struct {
		name         string
		live, config string
		flags        libvirt.DomainDeviceModifyFlags
		want         []libvirt.DomainDeviceModifyFlags
	}{
		{"off", "", none, config, []libvirt.DomainDeviceModifyFlags{config}},
		{"off with one", "", with, config, nil},
		{"on", none, none, config | live, []libvirt.DomainDeviceModifyFlags{config, live}},
		{"on, only in the definition", none, with, config | live, []libvirt.DomainDeviceModifyFlags{live}},
	} {
		d := &fakeSCSIDomain{live: tc.live, config: tc.config}
		if err := ensureSCSIController(d, tc.flags); err != nil || !slices.Equal(d.attached, tc.want) {
			t.Errorf("%s: attached %v, %v; want %v", tc.name, d.attached, err, tc.want)
		}
	}
	if err := ensureSCSIController(&fakeSCSIDomain{config: none, err: errors.New("no slot")}, config); err == nil {
		t.Error("the failure is lost")
	}
}
