package incus

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	incusclient "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/cloudinit"
	"webkvm/internal/compute"
	"webkvm/internal/models"
)

// --- Instance lifecycle ---

// ListDomains lists every LXD instance (containers + VMs) and maps them to
// the neutral domain model.
func (b *IncusBackend) ListDomains() ([]models.VM, error) {
	instances, err := b.client.GetInstances(api.InstanceTypeAny)
	if err != nil {
		return nil, err
	}
	out := make([]models.VM, 0, len(instances))
	online := b.memberOnlineMap()
	for i := range instances {
		vm := instanceToVM(&instances[i])
		applyMemberOnline(&vm, online)
		// N+1: surface the container's LAN IP (Incus GetInstance does not include it).
		if st, _, err := b.client.GetInstanceState(instances[i].Name); err == nil {
			vm.IP = instanceIP(st)
			vm.IPs = instanceIPs(st)
			vm.UptimeSec = instanceUptimeSec(st)
			macIPs := instanceIfaceIPs(st)
			for j := range vm.Networks {
				vm.Networks[j].IPs = macIPs[strings.ToLower(vm.Networks[j].MAC)]
			}
		}
		out = append(out, vm)
	}
	return out, nil
}

func (b *IncusBackend) GetDomain(id string) (models.VM, error) {
	inst, _, err := b.client.GetInstance(id)
	if err != nil {
		return models.VM{}, err
	}
	vm := instanceToVM(inst)
	applyMemberOnline(&vm, b.memberOnlineMap())
	// Surface the container's IP from the live instance state (eth0 IPv4).
	if st, _, err := b.client.GetInstanceState(id); err == nil {
		vm.IP = instanceIP(st)
		vm.IPs = instanceIPs(st)
		vm.UptimeSec = instanceUptimeSec(st)
		macIPs := instanceIfaceIPs(st)
		for j := range vm.Networks {
			vm.Networks[j].IPs = macIPs[strings.ToLower(vm.Networks[j].MAC)]
		}
	}
	return vm, nil
}

// applyMemberOnline sets vm.MemberOnline from the cluster member map.
func applyMemberOnline(vm *models.VM, online map[string]bool) {
	if online == nil || vm.Node == "" {
		return
	}
	if v, ok := online[vm.Node]; ok {
		vm.MemberOnline = &v
	}
}

func (b *IncusBackend) DomainExists(name string) (bool, error) {
	_, _, err := b.client.GetInstance(name)
	if err == nil {
		return true, nil
	}
	if isNotFound(err) {
		return false, nil
	}
	return false, err
}

func (b *IncusBackend) DeleteDomain(id string) error {
	// Incus refuses DeleteInstance while the instance is running; stop it
	// first to match libvirt's DeleteDomain semantics.
	if state, _, err := b.client.GetInstanceState(id); err == nil && !strings.EqualFold(state.Status, "Stopped") {
		if err := b.ForceOffDomain(id); err != nil {
			return err
		}
	}
	finish := b.trackInstanceMutation(id, api.EventLifecycleInstanceDeleted)
	op, err := b.client.DeleteInstance(id)
	defer finish(err == nil)
	if err != nil {
		return err
	}
	return waitOperationLong(op)
}

func (b *IncusBackend) CloneDomain(id string, req models.CloneVMRequest) (models.VM, error) {
	if b == nil || b.client == nil {
		return models.VM{}, compute.ErrNotImplemented
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || strings.ContainsAny(name, `/\\`) || strings.Contains(name, "..") {
		return models.VM{}, fmt.Errorf("invalid instance name %q", req.Name)
	}
	if req.Linked {
		return models.VM{}, fmt.Errorf("linked clones are not supported for Incus instances")
	}

	source, _, err := b.client.GetInstance(id)
	if err != nil {
		return models.VM{}, mapLXErr(err)
	}
	if !strings.EqualFold(source.Status, "Stopped") {
		return models.VM{}, compute.ErrDomainMustBeStoppedToClone
	}

	// CopyInstance uses the writable device map as the destination spec.
	devices := make(map[string]map[string]string, len(source.Devices)+2)
	for key, device := range source.Devices {
		copy := make(map[string]string, len(device))
		for k, v := range device {
			copy[k] = v
		}
		devices[key] = copy
	}
	if req.Pool != "" {
		rootName := "root"
		root := map[string]string{"type": "disk", "path": "/"}
		for key, device := range source.ExpandedDevices {
			if device["type"] == "disk" && device["path"] == "/" {
				rootName = key
				for k, v := range device {
					root[k] = v
				}
				break
			}
		}
		root["pool"] = req.Pool
		devices[rootName] = root
	}
	if req.Network != "" {
		nic, err := b.incusNICForNetwork(req.Network, "eth0", nil)
		if err != nil {
			return models.VM{}, err
		}
		devices["eth0"] = nic
	}
	source.Devices = devices
	// Do not carry the source's volatile identity into the copy: the copy
	// request sends this config, and keeping volatile.eth0.hwaddr made the
	// clone reuse the source MAC, so starting it failed with "MAC address
	// already defined on another NIC". UUID, idmap and cloud-init id must be
	// generated fresh by Incus too; the base image reference stays.
	for k := range source.Config {
		if strings.HasPrefix(k, "volatile.") && k != "volatile.base_image" {
			delete(source.Config, k)
		}
	}

	finish := b.trackInstanceMutation(name, api.EventLifecycleInstanceCreated)
	op, err := b.client.CopyInstance(b.client, *source, &incusclient.InstanceCopyArgs{
		Name: name, InstanceOnly: true,
	})
	defer finish(err == nil)
	if err != nil {
		return models.VM{}, err
	}
	if err := op.Wait(); err != nil {
		return models.VM{}, err
	}
	return b.GetDomain(name)
}

func (b *IncusBackend) StartDomain(id string) error {
	return mapStateConflict(b.setState(id, "start", -1, false))
}

func (b *IncusBackend) ShutdownDomain(id string) error {
	// Timeout 30s matches KVM graceful shutdown window; force=false requests
	// clean guest OS shutdown via SIGPWR/systemd rather than hard kill.
	return mapStateConflict(b.setState(id, "stop", 30, false))
}

// mapStateConflict turns Incus's human-phrased lifecycle errors into the
// compute sentinels so handlers answer 409 instead of 500, matching KVM.
func mapStateConflict(err error) error {
	if err == nil {
		return nil
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "already running"):
		return compute.ErrDomainAlreadyRunning
	case strings.Contains(low, "already frozen"):
		return compute.ErrDomainAlreadyPaused
	case strings.Contains(low, "already stopped"), strings.Contains(low, "is not running"):
		return compute.ErrDomainNotRunning
	}
	return err
}

func (b *IncusBackend) ForceOffDomain(id string) error {
	// Force=true is equivalent to pulling the plug (SIGKILL from the
	// container's perspective). Timeout is irrelevant when forcing.
	//
	// Idempotency: if the container is ALREADY stopped, LXD returns
	// "The instance is already stopped" as an error. For an idempotent
	// kill (e.g. clean-up after a failed test, or operator hammering
	// Force Off on an unresponsive UI), that is not a failure — the
	// desired state (container not running) is already met.
	err := b.setState(id, "stop", -1, true)
	if err == nil {
		return nil
	}
	if strings.Contains(strings.ToLower(err.Error()), "already stopped") {
		return nil
	}
	return err
}

func (b *IncusBackend) RebootDomain(id string) error {
	return mapStateConflict(b.setState(id, "restart", 30, false))
}

func (b *IncusBackend) SuspendDomain(id string) error {
	return mapStateConflict(b.setState(id, "freeze", 30, false))
}

func (b *IncusBackend) ResumeDomain(id string) error {
	err := mapStateConflict(b.setState(id, "unfreeze", 30, false))
	if errors.Is(err, compute.ErrDomainAlreadyRunning) {
		return compute.ErrDomainNotPaused
	}
	return err
}

func (b *IncusBackend) SetDomainAutostart(id string, enabled bool) error {
	return b.setMetaConfig(id, func(cfg map[string]string) { cfg["boot.autostart"] = strconv.FormatBool(enabled) })
}

func (b *IncusBackend) GetDomainAutostart(id string) (bool, error) {
	inst, _, err := b.client.GetInstance(id)
	if err != nil {
		return false, err
	}
	return inst.Config["boot.autostart"] == "true", nil
}

func (b *IncusBackend) SetBootDevice(id string, device string) error {
	return compute.ErrNotImplemented
}

func (b *IncusBackend) GetBootDevice(id string) (string, error) { return "", compute.ErrNotImplemented }
func (b *IncusBackend) ValidateDomainDisks(id string) error     { return compute.ErrNotImplemented }

// CreateDomain creates an Incus instance (container) from an image reference.
func (b *IncusBackend) CreateDomain(req models.CreateVMRequest) (models.VM, error) {
	if strings.TrimSpace(req.Image) == "" {
		return models.VM{}, errors.New("an LXD image reference is required to create a container (e.g. ubuntu:24.04)")
	}
	if b.client == nil {
		return models.VM{}, compute.ErrNotImplemented
	}
	// Validate the target member first: an unknown or offline member must
	// fail fast, before any image or network work.
	target := strings.TrimSpace(req.TargetMember)
	if target != "" {
		if _, err := b.onlineMember(target); err != nil {
			return models.VM{}, err
		}
	}
	fingerprint := ""
	var server, alias string
	if isImageFingerprint(req.Image) {
		fingerprint = strings.ToLower(strings.TrimSpace(req.Image))
		if _, _, err := b.client.GetImage(fingerprint); err != nil {
			return models.VM{}, fmt.Errorf("no local image with fingerprint %q", req.Image)
		}
	} else if fp, ok, err := b.localImageByBareRef(req.Image); err != nil {
		return models.VM{}, err
	} else if ok {
		fingerprint = fp
	} else {
		var err error
		server, alias, err = parseImageRef(req.Image)
		if err != nil {
			return models.VM{}, err
		}
	}
	noCloudInit := false
	if needsCloudInit(req.CloudInit) && fingerprint == "" {
		alias = cloudVariantAlias(server, alias)
		noCloudInit = !strings.Contains(alias, "/cloud")
	}
	nic, err := b.incusNICForNetwork(req.Network, "eth0", req.VLANTag)
	if err != nil {
		return models.VM{}, err
	}
	if err := b.authorizeSpec(req.Scope, req.Privileged, req.Nesting, req.Profiles); err != nil {
		return models.VM{}, err
	}
	config := map[string]string{
		"boot.autostart":   "true",
		"security.nesting": "false",
	}
	if req.VCPUs > 0 {
		config["limits.cpu"] = strconv.Itoa(req.VCPUs)
	}
	if req.RAMMB > 0 {
		config["limits.memory"] = formatMemoryMB(req.RAMMB)
	}
	if req.Autostart != nil {
		config["boot.autostart"] = strconv.FormatBool(*req.Autostart)
	}
	if req.Privileged != nil {
		config["security.privileged"] = strconv.FormatBool(*req.Privileged)
	}
	if req.Nesting != nil {
		config["security.nesting"] = strconv.FormatBool(*req.Nesting)
	}
	if rawIDMap, err := compute.ValidateRawIDMap(req.RawIDMap); err != nil {
		return models.VM{}, err
	} else if rawIDMap != "" {
		if strings.EqualFold(req.Type, "vm") {
			return models.VM{}, fmt.Errorf("%w: raw.idmap is only supported on unprivileged containers", compute.ErrInvalidInput)
		}
		if req.Privileged != nil && *req.Privileged {
			return models.VM{}, fmt.Errorf("%w: raw.idmap cannot be used on privileged containers", compute.ErrInvalidInput)
		}
		config["raw.idmap"] = rawIDMap
	}
	profiles := req.Profiles
	if len(profiles) == 0 {
		profiles = []string{"default"}
	}
	if err := validateProfiles(profiles); err != nil {
		return models.VM{}, err
	}
	devices := map[string]map[string]string{}
	if req.DiskGB > 0 {
		pool := strings.TrimSpace(req.StoragePool)
		if pool == "" {
			pool = b.rootPoolForProfiles(profiles)
		}
		if pool == "" {
			logWarnNoPool(req.Name, profiles, req.DiskGB)
		} else {
			devices["root"] = map[string]string{
				"type": "disk",
				"path": "/",
				"pool": pool,
				"size": fmt.Sprintf("%dGB", req.DiskGB),
			}
		}
	}
	devices["eth0"] = nic
	if req.GPU != nil && *req.GPU {
		devices["gpu0"] = map[string]string{"type": "gpu"}
	}
	if req.CloudInit != nil {
		ci := cloudinit.FromRequest(req.CloudInit)
		ci.SkipGuestAgent = true
		if err := ci.Validate(); err != nil {
			return models.VM{}, err
		}
		cloudKeys, _ := lxdCloudInitConfig(ci, req.Network)
		for k, v := range cloudKeys {
			config[k] = v
		}
	}
	meta := models.VMMeta{OwnerID: req.OwnerID}
	var ciNetworks []models.CloudInitNetworkConfig
	if req.CloudInit != nil {
		ciNetworks = req.CloudInit.Networks
		meta.CiUser = req.CloudInit.User
	}
	if meta.OwnerID != "" || meta.CiUser != "" {
		meta.UpdatedAt = time.Now().Unix()
		applyMetaToConfig(config, meta)
	}
	config["user.network-config"] = lxdNetworkConfig(devices, ciNetworks)
	source := api.InstanceSource{Type: "image"}
	if fingerprint != "" {
		source.Fingerprint = fingerprint
	} else {
		source.Protocol = "simplestreams"
		source.Server = server
		source.Alias = alias
	}
	instanceType := api.InstanceTypeContainer
	if strings.EqualFold(req.Type, "vm") {
		instanceType = api.InstanceTypeVM
	}
	post := api.InstancesPost{
		Name:   req.Name,
		Type:   instanceType,
		Source: source,
		InstancePut: api.InstancePut{
			Config:   config,
			Devices:  devices,
			Profiles: profiles,
		},
	}
	creator := b.client
	if target != "" {
		creator = b.client.UseTarget(target)
	}
	finish := b.trackInstanceMutation(req.Name, api.EventLifecycleInstanceCreated)
	op, err := creator.CreateInstance(post)
	defer finish(err == nil)
	if err != nil {
		return models.VM{}, err
	}
	if err := waitOperationLong(op); err != nil {
		return models.VM{}, err
	}
	vm, err := b.GetDomain(req.Name)
	if err != nil {
		vm = instanceToVM(&api.Instance{
			Name: req.Name, Type: string(post.Type), Location: target, InstancePut: post.InstancePut,
		})
		vm.CreateWarning = "Instance created, but its details could not be read"
	}
	if noCloudInit {
		if vm.CreateWarning != "" {
			vm.CreateWarning += ". "
		}
		vm.CreateWarning += "This image has no cloud-init: the user, password, SSH key and setup script were not applied"
	}
	return vm, nil
}

// UpdateDomain updates a container's writable properties: name, CPU/RAM, and options.
func (b *IncusBackend) UpdateDomain(id string, req models.UpdateVMRequest) (models.VM, error) {
	if err := b.authorizeSpec(req.Scope, req.Privileged, req.Nesting, req.Profiles); err != nil {
		return models.VM{}, err
	}
	for name, v := range map[string]bool{
		"CPUMode": req.CPUMode != nil, "VideoModel": req.VideoModel != nil,
		"OSType": req.OSType != nil, "OSVersion": req.OSVersion != nil,
		"Chipset": req.Chipset != nil, "SecureBoot": req.SecureBoot != nil,
		"TPMEnabled": req.TPMEnabled != nil, "Firmware": req.Firmware != nil,
		"NetworkModel": req.NetworkModel != nil, "Network": req.Network != nil,
		"BootOrder":       req.BootOrder != nil,
		"TPMVersion":      req.TPMVersion != nil,
		"WatchdogEnabled": req.WatchdogEnabled != nil,
	} {
		if v {
			return models.VM{}, fmt.Errorf("field %s is not applicable to a container: %w", name, compute.ErrNotImplemented)
		}
	}

	if req.Name != nil && *req.Name != id {
		op, err := b.client.RenameInstance(id, api.InstancePost{Name: *req.Name})
		if err != nil {
			return models.VM{}, mapRequestErr(err)
		}
		if err := waitOperation(op); err != nil {
			return models.VM{}, mapRequestErr(err)
		}
		id = *req.Name
	}
	if req.VCPUs != nil || req.RAMMB != nil {
		inst, etag, err := b.client.GetInstance(id)
		if err != nil {
			return models.VM{}, err
		}
		cfg := inst.Config
		if req.VCPUs != nil {
			if *req.VCPUs > 0 {
				cfg["limits.cpu"] = strconv.Itoa(*req.VCPUs)
			} else {
				delete(cfg, "limits.cpu")
			}
		}
		if req.RAMMB != nil {
			if *req.RAMMB > 0 {
				cfg["limits.memory"] = formatMemoryMB(*req.RAMMB)
			} else {
				delete(cfg, "limits.memory")
			}
		}
		if err := b.updateInstance(id, api.InstancePut{
			Config:      cfg,
			Devices:     inst.Devices,
			Profiles:    inst.Profiles,
			Description: inst.Description,
		}, etag, waitOperation); err != nil {
			return models.VM{}, err
		}
	}
	if req.Privileged != nil || req.Nesting != nil || req.RawIDMap != nil || req.Autostart != nil || req.Profiles != nil || req.GPU != nil {
		inst, etag, err := b.client.GetInstance(id)
		if err != nil {
			return models.VM{}, err
		}
		cfg := inst.Config
		if cfg == nil {
			cfg = make(map[string]string)
		}
		effectivePrivileged := cfg["security.privileged"] == "true"
		if req.Privileged != nil {
			if inst.StatusCode == api.Running {
				return models.VM{}, fmt.Errorf("cannot change security.privileged while the container is running — stop it first")
			}
			effectivePrivileged = *req.Privileged
			cfg["security.privileged"] = strconv.FormatBool(*req.Privileged)
		}
		if req.RawIDMap != nil {
			rawIDMap, err := compute.ValidateRawIDMap(*req.RawIDMap)
			if err != nil {
				return models.VM{}, err
			}
			if rawIDMap != "" {
				if inst.Type == string(api.InstanceTypeVM) {
					return models.VM{}, fmt.Errorf("%w: raw.idmap is only supported on unprivileged containers", compute.ErrInvalidInput)
				}
				if effectivePrivileged {
					return models.VM{}, fmt.Errorf("%w: raw.idmap cannot be used on privileged containers (disable security.privileged first)", compute.ErrInvalidInput)
				}
				cfg["raw.idmap"] = rawIDMap
			} else {
				delete(cfg, "raw.idmap")
			}
		} else if effectivePrivileged && cfg["raw.idmap"] != "" {
			return models.VM{}, fmt.Errorf("%w: cannot enable security.privileged while raw.idmap is configured (clear raw.idmap first)", compute.ErrInvalidInput)
		}
		if req.Nesting != nil {
			cfg["security.nesting"] = strconv.FormatBool(*req.Nesting)
		}
		if req.Autostart != nil {
			cfg["boot.autostart"] = strconv.FormatBool(*req.Autostart)
		}
		profiles := inst.Profiles
		if req.Profiles != nil {
			if err := validateProfiles(req.Profiles); err != nil {
				return models.VM{}, err
			}
			profiles = req.Profiles
		}
		devices := inst.Devices
		if devices == nil {
			devices = make(map[string]map[string]string)
		}
		if req.GPU != nil {
			if *req.GPU {
				devices["gpu0"] = map[string]string{"type": "gpu"}
			} else {
				delete(devices, "gpu0")
				for devName, dev := range devices {
					if dev["type"] == "gpu" && dev["pci"] == "" && dev["id"] == "" {
						delete(devices, devName)
					}
				}
			}
		}
		if err := b.updateInstance(id, api.InstancePut{
			Config:      cfg,
			Devices:     devices,
			Profiles:    profiles,
			Description: inst.Description,
		}, etag, waitOperation); err != nil {
			return models.VM{}, err
		}
	}
	return b.GetDomain(id)
}

func (b *IncusBackend) setState(id, action string, timeout int, force bool) error {
	op, err := b.client.UpdateInstanceState(id, api.InstanceStatePut{
		Action:  action,
		Timeout: timeout,
		Force:   force,
	}, "")
	if err != nil {
		return mapLXErr(err)
	}
	return waitOperation(op)
}
