package incus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/safego"
)

// --- Disks / Devices / USB / PCI / Shared Folders ---

func incusBridgedNIC(name, parent string, vlan *int) map[string]string {
	device := map[string]string{"type": "nic", "nictype": "bridged", "parent": parent, "name": name}
	if vlan != nil && *vlan > 0 {
		device["vlan"] = strconv.Itoa(*vlan)
	}
	return device
}

// incusNICForNetwork builds the native NIC device for a selected network:
// a bridge NIC (host/Linux or managed Incus bridge) or a macvlan NIC when
// the selected Incus network is of type macvlan.
func (b *IncusBackend) incusNICForNetwork(name, nicName string, vlan *int) (map[string]string, error) {
	if name != "" && b.client != nil {
		if n, _, err := b.client.GetNetwork(name); err == nil && n != nil {
			// Use the managed network reference so Incus applies its settings,
			// tracks consumers and keeps the network identity visible. An
			// explicit VLAN override still uses a physical parent.
			if n.Managed && n.Name == name && (vlan == nil || *vlan == 0) {
				return map[string]string{"type": "nic", "network": name, "name": nicName}, nil
			}
			if n.Type != "macvlan" {
				// Fall through to a plain Linux bridge parent below.
				return b.linuxBridgeNIC(name, nicName, vlan)
			}
			parent := strings.TrimSpace(n.Config["parent"])
			if parent == "" {
				return nil, fmt.Errorf("incus macvlan network %q has no parent interface", name)
			}
			dev := map[string]string{"type": "nic", "nictype": "macvlan", "parent": parent, "name": nicName}
			if vlan != nil && *vlan > 0 {
				dev["vlan"] = strconv.Itoa(*vlan)
			}
			return dev, nil
		}
	}
	return b.linuxBridgeNIC(name, nicName, vlan)
}

func (b *IncusBackend) linuxBridgeNIC(name, nicName string, vlan *int) (map[string]string, error) {
	bridge, err := b.bridgeForNetwork(name)
	if err != nil {
		return nil, err
	}
	return incusBridgedNIC(nicName, bridge, vlan), nil
}

func (b *IncusBackend) AttachDisk(id string, req models.AttachDiskRequest) error {
	if req.SharedMediaOnly {
		return fmt.Errorf("%w: shared ISO media requires a read-only CD-ROM", compute.ErrInvalidInput)
	}
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	mountPath, err := compute.ValidateContainerMountPath(req.Path)
	if err != nil {
		return err
	}
	if req.Shift {
		if req.Pool != "" {
			return fmt.Errorf("%w: shift cannot be used with custom storage pool volumes (use bind-mount source without pool)", compute.ErrInvalidInput)
		}
		if strings.TrimSpace(req.Source) == "" {
			return fmt.Errorf("%w: shift requires a bind-mount source path", compute.ErrInvalidInput)
		}
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	if req.Shift && inst.Type == string(api.InstanceTypeVM) {
		return fmt.Errorf("%w: shift is only supported on container bind mounts, not VMs", compute.ErrInvalidInput)
	}
	if inst.Devices == nil {
		inst.Devices = make(map[string]map[string]string)
	}

	devName := req.Alias
	if devName == "" {
		for i := 1; i <= 64; i++ {
			candidate := fmt.Sprintf("disk%d", i)
			if _, exists := inst.Devices[candidate]; !exists {
				devName = candidate
				break
			}
		}
	}
	if devName == "" {
		devName = fmt.Sprintf("disk-%d", timeNow().Unix())
	}
	if mountPath == "" {
		mountPath = "/mnt/" + devName
	}

	dev := map[string]string{
		"type": "disk",
		"path": mountPath,
	}
	if req.Pool != "" {
		dev["pool"] = req.Pool
	}
	if req.Source != "" {
		dev["source"] = req.Source
	}
	if req.SizeGB > 0 {
		dev["size"] = fmt.Sprintf("%dGiB", req.SizeGB)
	}
	if req.Shift {
		dev["shift"] = "true"
	}

	inst.Devices[devName] = dev
	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func (b *IncusBackend) DetachDisk(id, target string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	if target == "root" {
		return fmt.Errorf("cannot detach container root device")
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	found := false
	for name, dev := range inst.Devices {
		if dev["type"] == "disk" && (name == target || dev["path"] == target || dev["source"] == target) {
			delete(inst.Devices, name)
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("disk %q not found on container", target)
	}
	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func (b *IncusBackend) DetachDiskConfigOnly(id, target string) error {
	return compute.ErrNotImplemented
}

func (b *IncusBackend) ChangeDiskBus(id, target, newBus string) error {
	return compute.ErrNotImplemented
}

func (b *IncusBackend) UpdateDiskSource(id, target, source string, mediaOnly bool) error {
	return compute.ErrNotImplemented
}

func (b *IncusBackend) RunCloudInitReprovision(id string) error {
	return compute.ErrNotImplemented
}

func (b *IncusBackend) ResizeDomainDisk(ctx context.Context, id, target string, newSizeGB int64) (int64, error) {
	if target != "" && target != "root" {
		return 0, fmt.Errorf("only the root device can be resized on a container: %w", compute.ErrNotImplemented)
	}
	if newSizeGB <= 0 {
		return 0, errors.New("size must be positive")
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return 0, err
	}
	root, ok := inst.Devices["root"]
	if !ok {
		return 0, errors.New("container has no root device")
	}
	root["size"] = fmt.Sprintf("%dGB", newSizeGB)
	inst.Devices["root"] = root
	if err := b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation); err != nil {
		return 0, err
	}
	return newSizeGB, nil
}

func (b *IncusBackend) AttachNetworkIface(id string, req models.AttachNetRequest) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	nicName := nextNicName(inst.Devices)
	dev, err := b.incusNICForNetwork(req.Network, nicName, req.VLANTag)
	if err != nil {
		return err
	}
	inst.Devices[nicName] = dev
	inst.Config["user.network-config"] = lxdNetworkConfig(inst.Devices, nil)
	if err := b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer safego.Recover("incus_attach_guest_network")
		b.afterAttachConfigureGuestNetwork(id, nicName)
	}()
	select {
	case <-done:
	case <-time.After(guestNetworkWait):
	}
	return nil
}

// guestNetworkWait is how long attaching a card waits for the container to get
// its address: a network without DHCP keeps it asking for a minute.
const guestNetworkWait = 6 * time.Second

func (b *IncusBackend) afterAttachConfigureGuestNetwork(id, nicName string) {
	state, _, err := b.client.GetInstanceState(id)
	if err != nil || state.Status != "Running" {
		return
	}
	dhcpScript := fmt.Sprintf(
		`ip link set %s up 2>/dev/null; `+
			`if command -v dhclient >/dev/null 2>&1; then dhclient -1 %s; `+
			`elif command -v udhcpc >/dev/null 2>&1; then udhcpc -i %s -n -q -t 3; fi`,
		nicName, nicName, nicName,
	)
	if _, err := b.runInGuest(id, []string{"sh", "-c", dhcpScript}); err != nil {
		slog.Debug("incus_attach_guest_dhcp_kick_failed", "instance", id, "nic", nicName, "err", err)
	}
	if b.guestUsesNetworkd(id) {
		unit := fmt.Sprintf("[Match]\nName=%s\n\n[Network]\nDHCP=true\n", nicName)
		err := b.client.CreateInstanceFile(id, "/etc/systemd/network/"+nicName+".network", incus.InstanceFileArgs{
			Content: strings.NewReader(unit),
			Mode:    0644,
			Type:    "file",
		})
		if err != nil {
			slog.Debug("incus_attach_networkd_unit_push_failed", "instance", id, "nic", nicName, "err", err)
			return
		}
		if _, err := b.runInGuest(id, []string{"networkctl", "reload"}); err != nil {
			slog.Debug("incus_attach_networkd_reload_failed", "instance", id, "nic", nicName, "err", err)
		}
	}
}

func (b *IncusBackend) runInGuest(id string, cmd []string) (exitCode int, err error) {
	op, err := b.client.ExecInstance(id, api.InstanceExecPost{Command: cmd}, nil)
	if err != nil {
		return -1, err
	}
	if err := waitOperation(op); err != nil {
		return -1, err
	}
	if rc, ok := op.Get().Metadata["return"].(float64); ok {
		return int(rc), nil
	}
	return -1, nil
}

func (b *IncusBackend) guestUsesNetworkd(id string) bool {
	rc, err := b.runInGuest(id, []string{"sh", "-c", "ls /etc/systemd/network/*.network >/dev/null 2>&1"})
	return err == nil && rc == 0
}

func (b *IncusBackend) DetachNetworkIface(id, mac string) error {
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	devName := nicDeviceByMAC(inst, mac)
	if devName == "" {
		return fmt.Errorf("no network interface with MAC %s", mac)
	}
	delete(inst.Devices, devName)
	inst.Config["user.network-config"] = lxdNetworkConfig(inst.Devices, nil)
	if err := b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation); err != nil {
		return err
	}
	if state, _, err := b.client.GetInstanceState(id); err == nil && state.Status == "Running" {
		_, _ = b.runInGuest(id, []string{"rm", "-f", "/etc/systemd/network/" + devName + ".network"})
	}
	return nil
}

func (b *IncusBackend) DetachNetworkIfaceConfigOnly(id, mac string) error {
	return compute.ErrNotImplemented
}

func (b *IncusBackend) UpdateNetworkIface(id, oldMAC string, req models.UpdateNetIfaceRequest) error {
	if req.MAC != nil && *req.MAC != oldMAC {
		return fmt.Errorf("changing a container NIC MAC is not supported: %w", compute.ErrNotImplemented)
	}

	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	devName := nicDeviceByMAC(inst, oldMAC)
	if devName == "" {
		return fmt.Errorf("no network interface with MAC %s", oldMAC)
	}

	needsUpdate := false
	if req.VLANTag != nil {
		if *req.VLANTag > 0 {
			inst.Devices[devName]["vlan"] = strconv.Itoa(*req.VLANTag)
		} else {
			delete(inst.Devices[devName], "vlan")
		}
		needsUpdate = true
	}
	if req.Network != nil && *req.Network != "" {
		dev, err := b.incusNICForNetwork(*req.Network, devName, req.VLANTag)
		if err != nil {
			return err
		}
		delete(inst.Devices[devName], "network")
		delete(inst.Devices[devName], "parent")
		delete(inst.Devices[devName], "nictype")
		if dev["network"] != "" {
			delete(inst.Devices[devName], "vlan")
		}
		for k, v := range dev {
			if k == "type" || k == "name" {
				continue
			}
			inst.Devices[devName][k] = v
		}
		needsUpdate = true
	}

	if req.LinkState != nil && *req.LinkState != "" {
		ls := strings.ToLower(strings.TrimSpace(*req.LinkState))
		if ls != "up" && ls != "down" {
			return fmt.Errorf("invalid link state %q (expected 'up' or 'down')", *req.LinkState)
		}
		inst.Devices[devName]["link_state"] = ls
		needsUpdate = true
	}

	if !needsUpdate {
		return nil
	}

	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func (b *IncusBackend) AttachUSBDevice(id, vendorID, productID string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	if inst.Devices == nil {
		inst.Devices = make(map[string]map[string]string)
	}

	vClean := strings.TrimPrefix(strings.ToLower(vendorID), "0x")
	pClean := strings.TrimPrefix(strings.ToLower(productID), "0x")
	devName := fmt.Sprintf("usb-%s-%s", vClean, pClean)

	inst.Devices[devName] = map[string]string{
		"type":      "usb",
		"vendorid":  vClean,
		"productid": pClean,
	}

	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func (b *IncusBackend) DetachUSBDevice(id, vendorID, productID string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}

	vClean := strings.TrimPrefix(strings.ToLower(vendorID), "0x")
	pClean := strings.TrimPrefix(strings.ToLower(productID), "0x")

	found := false
	for name, dev := range inst.Devices {
		if dev["type"] == "usb" {
			devV := strings.TrimPrefix(strings.ToLower(dev["vendorid"]), "0x")
			devP := strings.TrimPrefix(strings.ToLower(dev["productid"]), "0x")
			if devV == vClean && devP == pClean {
				delete(inst.Devices, name)
				found = true
				break
			}
		}
	}
	if !found {
		return fmt.Errorf("USB device %s:%s not found on container", vendorID, productID)
	}

	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func (b *IncusBackend) ListHostUSBDevices() ([]models.USBDevice, error) {
	return nil, compute.ErrNotImplemented
}

func (b *IncusBackend) AttachPCIDevice(id string, addresses []string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	if inst.Devices == nil {
		inst.Devices = make(map[string]map[string]string)
	}

	for _, addr := range addresses {
		addrClean := strings.TrimSpace(addr)
		if addrClean == "" {
			continue
		}
		safeName := "pci-" + strings.ReplaceAll(strings.ReplaceAll(addrClean, ":", "-"), ".", "-")
		inst.Devices[safeName] = map[string]string{
			"type":    "pci",
			"address": addrClean,
		}
	}

	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func (b *IncusBackend) DetachPCIDevice(id, address string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}

	addrClean := strings.TrimSpace(address)
	found := false
	for name, dev := range inst.Devices {
		if dev["type"] == "pci" && strings.EqualFold(dev["address"], addrClean) {
			delete(inst.Devices, name)
			found = true
			break
		}
	}
	if !found {
		safeName := "pci-" + strings.ReplaceAll(strings.ReplaceAll(addrClean, ":", "-"), ".", "-")
		if _, ok := inst.Devices[safeName]; ok {
			delete(inst.Devices, safeName)
			found = true
		}
	}
	if !found {
		return fmt.Errorf("PCI device %s not found on container", address)
	}

	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func (b *IncusBackend) ListHostPCIDevices() ([]models.PCIIOMMUGroup, error) {
	return nil, compute.ErrNotImplemented
}
func (b *IncusBackend) GetHostPCIPreflight() (models.PCIPreflightInfo, error) {
	return models.PCIPreflightInfo{}, compute.ErrNotImplemented
}
func (b *IncusBackend) BindHostPCIDeviceVFIO(address string) error {
	return compute.ErrNotImplemented
}
func (b *IncusBackend) UnbindHostPCIDeviceVFIO(address string) error {
	return compute.ErrNotImplemented
}

func (b *IncusBackend) AttachSharedFolder(id, hostPath, tag string, readOnly, shift bool) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	if shift && inst.Type == string(api.InstanceTypeVM) {
		return fmt.Errorf("%w: shift is only supported on container bind mounts, not VMs", compute.ErrInvalidInput)
	}
	if inst.Devices == nil {
		inst.Devices = make(map[string]map[string]string)
	}

	devName := "shared-" + tag
	ro := "false"
	if readOnly {
		ro = "true"
	}

	mountPath := "/mnt/" + tag
	dev := map[string]string{
		"type":     "disk",
		"source":   hostPath,
		"path":     mountPath,
		"readonly": ro,
	}
	if shift {
		dev["shift"] = "true"
	}
	inst.Devices[devName] = dev

	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func (b *IncusBackend) DetachSharedFolder(id, tag string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return err
	}
	devName := "shared-" + tag
	found := false
	if _, ok := inst.Devices[devName]; ok {
		delete(inst.Devices, devName)
		found = true
	} else {
		for name, dev := range inst.Devices {
			if dev["type"] == "disk" && (name == tag || dev["path"] == "/mnt/"+tag) {
				delete(inst.Devices, name)
				found = true
				break
			}
		}
	}
	if !found {
		return fmt.Errorf("shared folder %q not found on container", tag)
	}
	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

func nextProxyName(devices map[string]map[string]string) string {
	n := 0
	for name := range devices {
		if len(name) > 5 && name[:5] == "proxy" {
			if v, err := strconv.Atoi(name[5:]); err == nil && v >= n {
				n = v + 1
			}
		}
	}
	return fmt.Sprintf("proxy%d", n)
}

func buildIncusProxyDevice(req models.AttachProxyRequest) map[string]string {
	return map[string]string{
		"type":    "proxy",
		"listen":  req.Listen,
		"connect": req.Connect,
		"nat":     strconv.FormatBool(req.NAT),
	}
}

// AttachProxyDevice adds an Incus "proxy" device to an instance.
func (b *IncusBackend) AttachProxyDevice(id string, req models.AttachProxyRequest) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	if err := compute.ValidateAttachProxyRequest(&req); err != nil {
		return err
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return mapLXErr(err)
	}
	if inst.Type == string(api.InstanceTypeVM) && !req.NAT {
		return fmt.Errorf("%w: only NAT mode (nat=true) is supported for proxy devices on VM instances", compute.ErrInvalidInput)
	}
	if inst.Devices == nil {
		inst.Devices = make(map[string]map[string]string)
	}

	devName := req.Name
	if devName == "" {
		devName = nextProxyName(inst.Devices)
	} else if _, exists := inst.Devices[devName]; exists {
		return fmt.Errorf("%w: device %q already exists on instance", compute.ErrDeviceAlreadyExists, devName)
	}

	inst.Devices[devName] = buildIncusProxyDevice(req)
	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}

// DetachProxyDevice removes an Incus "proxy" device from an instance.
func (b *IncusBackend) DetachProxyDevice(id, name string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("%w: proxy device name is required", compute.ErrInvalidInput)
	}
	inst, etag, err := b.client.GetInstance(id)
	if err != nil {
		return mapLXErr(err)
	}
	dev, ok := inst.Devices[name]
	if !ok || dev["type"] != "proxy" {
		return fmt.Errorf("%w: proxy device %q not found on instance", compute.ErrDeviceNotFound, name)
	}
	delete(inst.Devices, name)
	return b.updateInstance(id, api.InstancePut{
		Config:      inst.Config,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, etag, waitOperation)
}
