package incus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/backupstore"
	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/netfile"
	"webkvm/internal/netstore"
)

// --- Snapshots ---

func (b *IncusBackend) ListSnapshots(domainID string) ([]models.Snapshot, error) {
	if b.client == nil {
		return nil, compute.ErrNotImplemented
	}
	snaps, err := b.client.GetInstanceSnapshots(domainID)
	if err != nil {
		return nil, mapLXErr(err)
	}
	out := make([]models.Snapshot, 0, len(snaps))
	for i := range snaps {
		out = append(out, snapshotToModel(&snaps[i]))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreationTime < out[j].CreationTime })
	return out, nil
}

var snapshotNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// shortSnapshotName strips the "<instance>/" prefix some Incus versions keep.
func shortSnapshotName(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}

func snapshotToModel(s *api.InstanceSnapshot) models.Snapshot {
	name := shortSnapshotName(s.Name)
	return models.Snapshot{
		ID:              name,
		Name:            name,
		Description:     s.Description,
		CreatedAt:       s.CreatedAt.UTC().Format(time.RFC3339),
		CreationTime:    s.CreatedAt.Unix(),
		HasMemory:       s.Stateful,
		SizeAtSnapBytes: max(s.Size, 0), // -1 in a pool that does not measure it
	}
}

func (b *IncusBackend) CreateSnapshot(domainID string, req models.CreateSnapshotRequest) (models.Snapshot, error) {
	if b.client == nil {
		return models.Snapshot{}, compute.ErrNotImplemented
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = fmt.Sprintf("snap-%d", time.Now().Unix())
	}
	if !snapshotNameRe.MatchString(name) {
		return models.Snapshot{}, fmt.Errorf("%w: invalid snapshot name %q", compute.ErrInvalidInput, name)
	}
	inst, _, err := b.client.GetInstance(domainID)
	if err != nil {
		return models.Snapshot{}, mapLXErr(err)
	}
	if req.Memory && !strings.EqualFold(inst.Status, "Running") {
		return models.Snapshot{}, compute.ErrMemorySnapshotRequiresRunning
	}
	op, err := b.client.CreateInstanceSnapshot(domainID, api.InstanceSnapshotsPost{Name: name, Stateful: req.Memory})
	if err != nil {
		return models.Snapshot{}, mapLXErr(err)
	}
	if err := waitOperationLong(op); err != nil {
		return models.Snapshot{}, err
	}
	snap, _, err := b.client.GetInstanceSnapshot(domainID, name)
	if err != nil {
		return models.Snapshot{}, mapLXErr(err)
	}
	m := snapshotToModel(snap)
	if m.Description == "" {
		m.Description = req.Description
	}
	return m, nil
}

// DeleteSnapshot removes a snapshot and returns the size it occupied.
func (b *IncusBackend) SnapshotDiskVolumes(string) ([]models.DiskVolumeRef, error) {
	return nil, nil
}

func (b *IncusBackend) DeleteSnapshot(domainID, snapID string) (int64, error) {
	if b.client == nil {
		return 0, compute.ErrNotImplemented
	}
	// Incus leaves dot segments intact when escaping the name for the URL.
	// Require a single, unencoded segment before either request.
	if snapID == "" || snapID == "." || snapID == ".." || strings.ContainsAny(snapID, `/\%`) {
		return 0, fmt.Errorf("%w: invalid snapshot ID", compute.ErrInvalidInput)
	}
	snap, _, err := b.client.GetInstanceSnapshot(domainID, snapID)
	if err != nil {
		return 0, snapshotErr(err)
	}
	op, err := b.client.DeleteInstanceSnapshot(domainID, snapID)
	if err != nil {
		return 0, snapshotErr(err)
	}
	if err := waitOperationLong(op); err != nil {
		return 0, err
	}
	return max(snap.Size, 0), nil
}

// RevertSnapshot restores the instance to the snapshot (Incus restore is
// an instance update carrying the snapshot name).
func (b *IncusBackend) RevertSnapshot(domainID, snapID string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	snap, _, err := b.client.GetInstanceSnapshot(domainID, snapID)
	if err != nil {
		return snapshotErr(err)
	}
	inst, etag, err := b.client.GetInstance(domainID)
	if err != nil {
		return mapLXErr(err)
	}
	// Incus restores the snapshot's local config, including our access
	// metadata. Refuse before issuing the restore if the policy differs.
	if !lxdMetaToModel(snap.Config).SameAccessPolicy(lxdMetaToModel(inst.Config)) {
		return compute.ErrSnapshotAccessPolicy
	}
	// Use the name returned by the checked lookup. Incus also accepts a
	// qualified restore name, which can refer to another instance.
	name := shortSnapshotName(snap.Name)
	if name == "" {
		return errors.New("snapshot has no verifiable name")
	}
	op, err := b.client.UpdateInstance(domainID, api.InstancePut{Restore: name, Stateful: snap.Stateful}, etag)
	if err != nil {
		return mapLXErr(err)
	}
	return waitOperationLong(op)
}

func snapshotErr(err error) error {
	if isNotFound(err) {
		return errors.Join(compute.ErrNotFound, err)
	}
	return mapLXErr(err)
}
func (b *IncusBackend) ExportSnapshots(domainID string) (backupstore.SnapshotSet, error) {
	return backupstore.SnapshotSet{}, compute.ErrNotImplemented
}

// --- Networking ---

func (b *IncusBackend) ListNetworks() ([]models.Network, error) {
	if b.client == nil {
		return nil, compute.ErrNotImplemented
	}
	nets, err := b.client.GetNetworks()
	if err != nil {
		return nil, err
	}
	var result []models.Network
	for _, n := range nets {
		if n.Type != "bridge" && n.Type != "macvlan" {
			continue
		}
		if !isPhysicalBridgeName(n.Name) {
			continue
		}
		owned := incusNetworkOwned(n.Name) || n.Config["user.webkvm"] == "1"
		if n.Type == "macvlan" {
			parent := n.Config["parent"]
			result = append(result, models.Network{
				Name: n.Name, Kind: "direct", Forward: "direct", Bridge: parent,
				Backend: "incus", Type: "macvlan", Interface: parent,
				Active:    n.Status == "Created" || n.Status == "",
				Autostart: true, External: !owned, Protected: !owned,
			})
			continue
		}
		kind := "isolated"
		if n.Config["ipv4.nat"] == "true" {
			kind = "nat"
		}
		cidr := n.Config["ipv4.address"]
		if cidr == "none" {
			cidr = ""
		}
		dhcp := n.Config["ipv4.dhcp"] != "false" && cidr != ""
		view := models.Network{
			Name:      n.Name,
			Kind:      kind,
			Forward:   kind,
			Bridge:    n.Name,
			Backend:   "incus",
			Type:      "bridge",
			CIDR:      cidr,
			DHCP:      dhcp,
			Active:    n.Status == "Created" || n.Status == "",
			Autostart: true,
			External:  !owned,
			Protected: !owned,
		}
		if cidr != "" {
			if gw := n.Config["ipv4.gateway"]; gw != "" && gw != "auto" {
				view.Gateway = gw
			} else {
				view.Gateway = gatewayFromCIDRIncus(cidr)
			}
		}
		if ranges := n.Config["ipv4.dhcp.ranges"]; ranges != "" {
			if parts := strings.SplitN(ranges, "-", 2); len(parts) == 2 {
				view.DHCPStart, view.DHCPEnd = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			}
		}
		result = append(result, view)
	}
	return result, nil
}

func gatewayFromCIDRIncus(cidr string) string {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil || ipnet == nil {
		return ""
	}
	ip := ipnet.IP.To4()
	if ip == nil {
		return ""
	}
	next := make(net.IP, len(ip))
	copy(next, ip)
	next[len(next)-1]++
	return next.String()
}

func (b *IncusBackend) CreateNetwork(req models.CreateNetworkRequest) (models.Network, error) {
	if b.client == nil {
		return models.Network{}, compute.ErrNotImplemented
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return models.Network{}, errors.New("name is required")
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" || kind == "l2" || kind == "bridge" {
		kind = "isolated"
	}
	if kind == "direct" {
		parent := strings.TrimSpace(req.Interface)
		if parent == "" {
			return models.Network{}, fmt.Errorf("%w: kind=direct requires interface (the parent NIC for macvlan)", compute.ErrBadNetwork)
		}
		if _, _, err := b.client.GetNetwork(name); err == nil {
			return models.Network{}, fmt.Errorf("network %q: %w", name, compute.ErrNetworkExists)
		}
		if err := b.client.CreateNetwork(api.NetworksPost{
			Name: name, Type: "macvlan",
			NetworkPut: api.NetworkPut{Config: map[string]string{"parent": parent, "user.webkvm": "1"}, Description: "WebKVM"},
		}); err != nil {
			return models.Network{}, err
		}
		if netStoreVar != nil {
			_ = netStoreVar.Save(netstore.Record{Name: name, Kind: "direct", Backend: "incus", Bridge: parent, Interface: parent})
		}
		return models.Network{Name: name, Kind: "direct", Forward: "direct", Bridge: parent, Interface: parent, Backend: "incus", Type: "macvlan", Active: true}, nil
	}
	if kind != "nat" && kind != "isolated" {
		return models.Network{}, fmt.Errorf("%w: incus networks support kind nat, isolated or direct (got %q)", compute.ErrBadNetwork, req.Kind)
	}
	if _, _, err := b.client.GetNetwork(name); err == nil {
		return models.Network{}, fmt.Errorf("network %q: %w", name, compute.ErrNetworkExists)
	}
	cidr := strings.TrimSpace(req.CIDR)
	if cidr != "" {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return models.Network{}, fmt.Errorf("invalid CIDR %q", cidr)
		}
	}
	if kind == "nat" && cidr == "" {
		return models.Network{}, fmt.Errorf("%w: kind=nat requires cidr", compute.ErrBadNetwork)
	}
	if len(req.Reservations) > 0 {
		return models.Network{}, fmt.Errorf("%w: DHCP reservations are not supported on Incus networks", compute.ErrBadNetwork)
	}
	cfg := map[string]string{
		"user.webkvm":  "1",
		"ipv6.address": "none",
	}
	dhcp := req.DHCP != nil && *req.DHCP
	if cidr == "" {
		// Pure layer 2 bridge: no host address, no DHCP, no NAT.
		cfg["ipv4.address"] = "none"
		cfg["ipv4.nat"] = "false"
		cfg["ipv4.dhcp"] = "false"
	} else {
		ip, ipnet, _ := net.ParseCIDR(cidr)
		ones, _ := ipnet.Mask.Size()
		gw := strings.TrimSpace(req.Gateway)
		if gw == "" {
			gw = gatewayFromCIDRIncus(cidr)
		}
		_ = ip
		if gw != "" {
			cfg["ipv4.address"] = gw + "/" + strconv.Itoa(ones)
		}
		if kind == "nat" {
			cfg["ipv4.nat"] = "true"
		} else {
			cfg["ipv4.nat"] = "false"
		}
		if dhcp {
			cfg["ipv4.dhcp"] = "true"
			if req.DHCPStart != "" || req.DHCPEnd != "" {
				if req.DHCPStart == "" || req.DHCPEnd == "" {
					return models.Network{}, fmt.Errorf("%w: dhcp_start and dhcp_end must both be set", compute.ErrBadNetwork)
				}
				cfg["ipv4.dhcp.ranges"] = strings.TrimSpace(req.DHCPStart) + "-" + strings.TrimSpace(req.DHCPEnd)
			}
		} else {
			cfg["ipv4.dhcp"] = "false"
		}
	}
	if err := b.client.CreateNetwork(api.NetworksPost{
		Name: name, Type: "bridge",
		NetworkPut: api.NetworkPut{Config: cfg, Description: "WebKVM"},
	}); err != nil {
		return models.Network{}, err
	}
	if netStoreVar != nil {
		_ = netStoreVar.Save(netstore.Record{Name: name, Kind: kind, Backend: "incus", Bridge: name, CIDR: cidr, Gateway: cfg["ipv4.address"]})
	}
	nets, err := b.ListNetworks()
	if err != nil {
		return models.Network{}, err
	}
	for _, n := range nets {
		if n.Name == name {
			return n, nil
		}
	}
	return models.Network{Name: name, Kind: kind, Forward: kind, Bridge: name, Backend: "incus", Type: "bridge", CIDR: cidr, Active: true}, nil
}

func (b *IncusBackend) UpdateNetwork(name string, req models.UpdateNetworkRequest) (models.Network, error) {
	if b.client == nil {
		return models.Network{}, compute.ErrNotImplemented
	}
	cur, etag, err := b.client.GetNetwork(name)
	if err != nil {
		return models.Network{}, compute.ErrNetworkNotFound
	}
	if cur.Config["user.webkvm"] != "1" || !incusNetworkOwned(name) {
		return models.Network{}, fmt.Errorf("network %q is external (not created by WebKVM) and cannot be modified", name)
	}
	cfg := make(map[string]string, len(cur.Config))
	for k, v := range cur.Config {
		cfg[k] = v
	}
	if req.DHCP != nil {
		if *req.DHCP {
			cfg["ipv4.dhcp"] = "true"
		} else {
			cfg["ipv4.dhcp"] = "false"
		}
	}
	if req.DHCPStart != "" || req.DHCPEnd != "" {
		if req.DHCPStart == "" || req.DHCPEnd == "" {
			return models.Network{}, fmt.Errorf("%w: dhcp_start and dhcp_end must both be set", compute.ErrBadNetwork)
		}
		cfg["ipv4.dhcp.ranges"] = strings.TrimSpace(req.DHCPStart) + "-" + strings.TrimSpace(req.DHCPEnd)
	}
	if (req.Gateway != nil && strings.TrimSpace(*req.Gateway) != "") ||
		len(req.DNS) > 0 || len(req.Reservations) > 0 ||
		(req.MTU != nil && *req.MTU > 0) ||
		(req.VLanAware != nil && *req.VLanAware) ||
		len(req.AddSlaves) > 0 || len(req.RemoveSlaves) > 0 {
		return models.Network{}, fmt.Errorf("%w: incus networks only support DHCP settings from here; edit gateway/DNS in Incus", compute.ErrBadNetwork)
	}
	if err := b.client.UpdateNetwork(name, api.NetworkPut{Config: cfg, Description: cur.Description}, etag); err != nil {
		return models.Network{}, err
	}
	nets, lerr := b.ListNetworks()
	if lerr != nil {
		return models.Network{}, lerr
	}
	for _, n := range nets {
		if n.Name == name {
			return n, nil
		}
	}
	return models.Network{}, fmt.Errorf("network %q not found after update", name)
}

func (b *IncusBackend) DeleteNetwork(id string) error {
	if b.client == nil {
		return compute.ErrNotImplemented
	}
	cur, _, err := b.client.GetNetwork(id)
	if err != nil {
		return compute.ErrNetworkNotFound
	}
	if cur.Config["user.webkvm"] != "1" || !incusNetworkOwned(id) {
		return fmt.Errorf("network %q is external (not created by WebKVM) and cannot be deleted", id)
	}
	if err := b.client.DeleteNetwork(id); err != nil {
		return err
	}
	if netStoreVar != nil {
		_ = netStoreVar.Delete(id)
	}
	return nil
}

func (b *IncusBackend) StartNetwork(name string) (models.Network, error) {
	// Incus managed networks are started by the daemon; report its state.
	if b.client == nil {
		return models.Network{}, compute.ErrNotImplemented
	}
	nets, err := b.ListNetworks()
	if err != nil {
		return models.Network{}, err
	}
	for _, n := range nets {
		if n.Name == name {
			return n, nil
		}
	}
	return models.Network{}, compute.ErrNetworkNotFound
}

func (b *IncusBackend) StopNetwork(name string) (models.Network, error) {
	if b.client == nil {
		return models.Network{}, compute.ErrNotImplemented
	}
	cur, _, err := b.client.GetNetwork(name)
	if err != nil {
		return models.Network{}, compute.ErrNetworkNotFound
	}
	if cur.Config["user.webkvm"] != "1" || !incusNetworkOwned(name) {
		return models.Network{}, fmt.Errorf("network %q is external (not created by WebKVM) and cannot be stopped", name)
	}
	return models.Network{}, fmt.Errorf("%w: an Incus managed network is kept running by Incus; delete it instead", compute.ErrNetworkManagedByDaemon)
}

func (b *IncusBackend) CheckVLANSupport(networkName string) (models.VlanSupport, error) {
	return models.VlanSupport{}, compute.ErrNotImplemented
}

func (b *IncusBackend) NetworkLeases(name string) ([]models.DHCPLease, error) {
	if b.client == nil {
		return nil, compute.ErrNotImplemented
	}
	leases, err := b.client.GetNetworkLeases(name)
	if err != nil {
		return nil, err
	}
	var result []models.DHCPLease
	for _, l := range leases {
		result = append(result, models.DHCPLease{
			IP:       l.Address,
			MAC:      l.Hwaddr,
			Hostname: l.Hostname,
		})
	}
	return result, nil
}
func (b *IncusBackend) ReleaseNetworkLease(br, ip, mac string) error {
	return compute.ErrNotImplemented
}

// --- Console / Metadata ---

type lxdConsoleStream struct {
	op     incus.Operation
	stdin  *io.PipeWriter
	stdout *io.PipeReader
	done   chan bool
	ctrlMu sync.Mutex
	ctrl   *websocket.Conn // window-resize/signal channel
	size   []byte          // last window size, for a control channel still to open
	closed atomic.Bool
}

func (s *lxdConsoleStream) Recv(buf []byte) (int, error) { return s.stdout.Read(buf) }
func (s *lxdConsoleStream) Send(b []byte) (int, error)   { return s.stdin.Write(b) }

// Resize tells the shell its window size. Incus takes both sizes as text.
func (s *lxdConsoleStream) Resize(cols, rows int) error {
	payload, err := json.Marshal(api.InstanceExecControl{
		Command: "window-resize",
		Args:    map[string]string{"width": strconv.Itoa(cols), "height": strconv.Itoa(rows)},
	})
	if err != nil {
		return err
	}
	s.ctrlMu.Lock()
	defer s.ctrlMu.Unlock()
	s.size = payload
	if s.ctrl == nil {
		return nil
	}
	return s.ctrl.WriteMessage(websocket.TextMessage, payload)
}
func (s *lxdConsoleStream) setControl(conn *websocket.Conn) {
	s.ctrlMu.Lock()
	defer s.ctrlMu.Unlock()
	s.ctrl = conn
	if s.size != nil {
		_ = conn.WriteMessage(websocket.TextMessage, s.size)
	}
}
func (s *lxdConsoleStream) Finish() error {
	s.ctrlMu.Lock()
	if s.ctrl != nil {
		payload, _ := json.Marshal(api.InstanceExecControl{Command: "signal", Signal: 1})
		_ = s.ctrl.WriteMessage(websocket.TextMessage, payload)
	}
	s.ctrlMu.Unlock()
	_ = s.stdin.Close()
	return nil
}
func (s *lxdConsoleStream) Free() {
	s.closed.Store(true)
	_ = s.stdin.Close()
	_ = s.stdout.Close()
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
	}
}

func incusConsoleCommand() []string {
	return []string{"/bin/sh", "-c", "if [ -x /bin/bash ]; then exec /bin/bash -l; else exec /bin/sh; fi"}
}

func watchIncusConsoleDone(done <-chan bool, stdinW *io.PipeWriter, stdoutW *io.PipeWriter) {
	go func() {
		<-done
		_ = stdoutW.Close()
		_ = stdinW.Close()
	}()
}

func (b *IncusBackend) OpenSerialConsole(id string) (compute.ConsoleStream, error) {
	state, _, err := b.client.GetInstanceState(id)
	if err != nil {
		return nil, mapLXErr(err)
	}
	if state.Status != "Running" {
		return nil, compute.ErrDomainNotRunning
	}

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	done := make(chan bool)
	stream := &lxdConsoleStream{stdin: stdinW, stdout: stdoutR, done: done}
	// When exec finishes (e.g. the user types `exit` or the shell is missing)
	// Incus closes DataDone. Close the pipe writers too so Recv returns EOF
	// instead of blocking forever on an open pipe nobody will write to again.
	watchIncusConsoleDone(done, stdinW, stdoutW)

	post := api.InstanceExecPost{
		// BusyBox and minimal Alpine images do not ship bash; use bash where
		// executable and fall back to /bin/sh otherwise.
		Command:     incusConsoleCommand(),
		Interactive: true,
		WaitForWS:   true,
		Environment: map[string]string{"TERM": "xterm-256color"},
		Width:       120,
		Height:      30,
	}

	args := incus.InstanceExecArgs{
		Stdin:    stdinR,
		Stdout:   stdoutW,
		Stderr:   stdoutW,
		Control:  stream.setControl,
		DataDone: done,
	}

	op, err := b.client.ExecInstance(id, post, &args)
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutW.Close()
		_ = stdoutR.Close()
		return nil, mapLXErr(err)
	}
	stream.op = op
	return stream, nil
}

func (b *IncusBackend) SetUserPassword(id, user, password string) error {
	if b == nil || b.client == nil {
		return compute.ErrNotImplemented
	}
	if user == "" || strings.ContainsAny(user, ":\r\n\x00") {
		return fmt.Errorf("invalid username")
	}
	if password == "" || strings.ContainsAny(password, "\r\n\x00") {
		return fmt.Errorf("invalid password")
	}
	state, _, err := b.client.GetInstanceState(id)
	if err != nil {
		return mapLXErr(err)
	}
	if !strings.EqualFold(state.Status, "Running") {
		return compute.ErrDomainNotRunning
	}

	done := make(chan bool)
	stdin := io.NopCloser(strings.NewReader(user + ":" + password + "\n"))
	post := api.InstanceExecPost{
		Command:   []string{"chpasswd"},
		WaitForWS: true,
	}
	args := incus.InstanceExecArgs{
		Stdin:    stdin,
		Stdout:   io.Discard,
		Stderr:   io.Discard,
		DataDone: done,
	}
	op, err := b.client.ExecInstance(id, post, &args)
	if err != nil {
		return mapLXErr(err)
	}
	if err := waitOperation(op); err != nil {
		return err
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	if rc, ok := op.Get().Metadata["return"].(float64); ok && int(rc) != 0 {
		return fmt.Errorf("chpasswd exited with status %d", int(rc))
	}
	return nil
}

const (
	metaTagsKey = "user.webkvm.tags"
	metaDescKey = "user.webkvm.desc"
)

type lxdWebKVMMeta struct {
	Alias     string   `json:"alias,omitempty"`
	Notes     string   `json:"notes,omitempty"`
	Cover     string   `json:"cover,omitempty"`
	Groups    []string `json:"groups,omitempty"`
	OwnerID   string   `json:"owner_id,omitempty"`
	Template  bool     `json:"template"`
	Shared    bool     `json:"shared,omitempty"`
	Protected bool     `json:"protected,omitempty"`
	ExpiresAt int64    `json:"expires_at,omitempty"`
	CiUser    string   `json:"ci_user,omitempty"`
	AppInfo   string   `json:"app_info,omitempty"`
	UpdatedAt int64    `json:"updated_at,omitempty"`
}

func (b *IncusBackend) GetVMMeta(uuid string) (models.VMMeta, error) {
	inst, _, err := b.client.GetInstance(uuid)
	if err != nil {
		return models.VMMeta{}, err
	}
	return lxdMetaToModel(inst.Config), nil
}

func lxdMetaToModel(config map[string]string) models.VMMeta {
	meta := models.VMMeta{}
	if raw, ok := config[metaTagsKey]; ok && raw != "" {
		meta.Tags = strings.Split(raw, ",")
	}
	if raw, ok := config[metaDescKey]; ok && raw != "" {
		var d lxdWebKVMMeta
		if err := json.Unmarshal([]byte(raw), &d); err == nil {
			meta.Alias, meta.Notes, meta.Cover = d.Alias, d.Notes, d.Cover
			meta.Groups, meta.OwnerID = d.Groups, d.OwnerID
			meta.Template, meta.CiUser = d.Template, d.CiUser
			meta.Shared = d.Shared
			meta.Protected, meta.ExpiresAt = d.Protected, d.ExpiresAt
			meta.AppInfo, meta.UpdatedAt = d.AppInfo, d.UpdatedAt
		}
	}
	return meta
}

func applyMetaToConfig(config map[string]string, meta models.VMMeta) {
	if len(meta.Tags) == 0 {
		delete(config, metaTagsKey)
	} else {
		config[metaTagsKey] = strings.Join(meta.Tags, ",")
	}
	d := lxdWebKVMMeta{
		Alias: meta.Alias, Notes: meta.Notes, Cover: meta.Cover,
		Groups: meta.Groups, OwnerID: meta.OwnerID, Template: meta.Template,
		Shared: meta.Shared, Protected: meta.Protected, ExpiresAt: meta.ExpiresAt, CiUser: meta.CiUser, AppInfo: meta.AppInfo, UpdatedAt: meta.UpdatedAt,
	}
	if d.Alias == "" && d.Notes == "" && d.Cover == "" && len(d.Groups) == 0 &&
		d.OwnerID == "" && !d.Template && !d.Shared && !d.Protected && d.ExpiresAt == 0 && d.CiUser == "" && d.AppInfo == "" && d.UpdatedAt == 0 {
		delete(config, metaDescKey)
		return
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return
	}
	config[metaDescKey] = string(raw)
}

func (b *IncusBackend) SetVMMeta(uuid string, meta models.VMMeta) error {
	return b.setMetaConfig(uuid, func(cfg map[string]string) { applyMetaToConfig(cfg, meta) })
}

func (b *IncusBackend) UpdateVMMeta(uuid string, upd models.VMMetaUpdate) (models.VMMeta, error) {
	inst, etag, err := b.client.GetInstance(uuid)
	if err != nil {
		return models.VMMeta{}, err
	}
	current := lxdMetaToModel(inst.Config)
	if upd.Alias != nil {
		current.Alias = *upd.Alias
	}
	if upd.Notes != nil {
		current.Notes = *upd.Notes
	}
	if upd.Cover != nil {
		current.Cover = *upd.Cover
	}
	if upd.Groups != nil {
		if *upd.Groups == nil {
			current.Groups = nil
		} else {
			current.Groups = *upd.Groups
		}
	}
	if upd.Tags != nil {
		if *upd.Tags == nil {
			current.Tags = nil
		} else {
			current.Tags = *upd.Tags
		}
	}
	if upd.OwnerID != nil {
		current.OwnerID = *upd.OwnerID
	}
	if upd.Template != nil {
		current.Template = *upd.Template
	}
	if upd.Shared != nil {
		current.Shared = *upd.Shared
	}
	if upd.Protected != nil {
		current.Protected = *upd.Protected
	}
	if upd.ExpiresAt != nil {
		current.ExpiresAt = *upd.ExpiresAt
	}
	if upd.CiUser != nil {
		current.CiUser = *upd.CiUser
	}
	if upd.AppInfo != nil {
		current.AppInfo = *upd.AppInfo
	}
	current.UpdatedAt = time.Now().Unix()
	if err := b.setMetaConfig(uuid, func(cfg map[string]string) { applyMetaToConfig(cfg, current) }, etag); err != nil {
		return models.VMMeta{}, err
	}
	return current, nil
}

func (b *IncusBackend) setMetaConfig(uuid string, fn func(map[string]string), etag ...string) error {
	inst, curETag, err := b.client.GetInstance(uuid)
	if err != nil {
		return err
	}
	cfg := inst.Config
	if cfg == nil {
		cfg = map[string]string{}
	}
	fn(cfg)
	if len(etag) > 0 {
		curETag = etag[0]
	}
	return b.updateInstance(uuid, api.InstancePut{
		Config:      cfg,
		Devices:     inst.Devices,
		Profiles:    inst.Profiles,
		Description: inst.Description,
	}, curETag, waitOperation)
}

func (b *IncusBackend) GetVNCInfo(id string) (compute.GraphicsInfo, error) {
	return compute.GraphicsInfo{}, compute.ErrNotImplemented
}
func (b *IncusBackend) GetSPICEInfo(id string) (compute.GraphicsInfo, error) {
	return compute.GraphicsInfo{}, compute.ErrNotImplemented
}
func (b *IncusBackend) GetDomainIP(id string) string { return "" }
func (b *IncusBackend) GetDomainXML(id string) (string, error) {
	return "", compute.ErrNotImplemented
}
func (b *IncusBackend) GuestGetClipboard(id string) (string, error) {
	return "", compute.ErrNotImplemented
}
func (b *IncusBackend) GuestSetClipboard(id, text string) error { return compute.ErrNotImplemented }

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len() < l.max {
		rem := l.max - l.buf.Len()
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *IncusBackend) GuestExec(id, path string, args []string, timeoutSec int) (compute.GuestExecResult, error) {
	if b == nil || b.client == nil {
		return compute.GuestExecResult{}, compute.ErrNotImplemented
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return compute.GuestExecResult{}, fmt.Errorf("command path is required")
	}
	state, _, err := b.client.GetInstanceState(id)
	if err != nil {
		return compute.GuestExecResult{}, mapLXErr(err)
	}
	if !strings.EqualFold(state.Status, "Running") {
		return compute.GuestExecResult{}, compute.ErrDomainNotRunning
	}

	if timeoutSec <= 0 {
		timeoutSec = 15
	}
	if timeoutSec > 120 {
		timeoutSec = 120
	}

	const maxOut = 256 * 1024
	var stdoutBuf, stderrBuf limitedBuffer
	stdoutBuf.max = maxOut
	stderrBuf.max = maxOut
	done := make(chan bool)

	cmd := make([]string, 0, 1+len(args))
	cmd = append(cmd, path)
	cmd = append(cmd, args...)

	post := api.InstanceExecPost{
		Command:   cmd,
		WaitForWS: true,
	}
	execArgs := incus.InstanceExecArgs{
		Stdin:    io.NopCloser(strings.NewReader("")),
		Stdout:   &stdoutBuf,
		Stderr:   &stderrBuf,
		DataDone: done,
	}
	op, err := b.client.ExecInstance(id, post, &execArgs)
	if err != nil {
		return compute.GuestExecResult{}, mapLXErr(err)
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- op.Wait()
	}()

	select {
	case err := <-waitCh:
		if err != nil {
			return compute.GuestExecResult{}, err
		}
	case <-time.After(time.Duration(timeoutSec) * time.Second):
		return compute.GuestExecResult{
			Stdout: stdoutBuf.buf.String(),
			Stderr: stderrBuf.buf.String(),
			Exited: false,
		}, nil
	}

	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}

	exitCode := 0
	if rc, ok := op.Get().Metadata["return"].(float64); ok {
		exitCode = int(rc)
	}
	return compute.GuestExecResult{
		ExitCode: exitCode,
		Stdout:   stdoutBuf.buf.String(),
		Stderr:   stderrBuf.buf.String(),
		Exited:   true,
	}, nil
}

func (b *IncusBackend) GetGuestInfo(id string) (compute.GuestInfo, error) {
	if b == nil || b.client == nil {
		return compute.GuestInfo{}, compute.ErrNotImplemented
	}
	inst, _, err := b.client.GetInstance(id)
	if err != nil {
		return compute.GuestInfo{}, mapLXErr(err)
	}
	state, _, err := b.client.GetInstanceState(id)
	if err != nil {
		return compute.GuestInfo{}, mapLXErr(err)
	}
	if !strings.EqualFold(state.Status, "Running") {
		return compute.GuestInfo{
			Available: false,
			Error:     "the VM is not running",
		}, nil
	}

	info := compute.GuestInfo{
		Available: true,
		Hostname:  inst.Name,
	}
	if inst.Architecture != "" {
		info.OS = &compute.GuestOSInfo{Machine: inst.Architecture}
	}

	if len(state.Network) > 0 {
		ifNames := make([]string, 0, len(state.Network))
		for name := range state.Network {
			if name == "lo" {
				continue
			}
			ifNames = append(ifNames, name)
		}
		sort.Strings(ifNames)
		for _, name := range ifNames {
			netState := state.Network[name]
			iface := compute.GuestNetworkInterface{
				Name: name,
				MAC:  netState.Hwaddr,
			}
			for _, addr := range netState.Addresses {
				if addr.Scope == "link" && addr.Family == "inet6" {
					continue
				}
				switch addr.Family {
				case "inet":
					iface.IPv4 = append(iface.IPv4, addr.Address)
				case "inet6":
					iface.IPv6 = append(iface.IPv6, addr.Address)
				}
			}
			info.Interfaces = append(info.Interfaces, iface)
		}
	}

	// Best-effort OS release, kernel, and root filesystem telemetry via ExecInstance.
	// Works on both Debian/Ubuntu and Alpine/BusyBox containers.
	res, execErr := b.GuestExec(id, "sh", []string{
		"-c",
		"uname -r; uname -m; cat /etc/os-release 2>/dev/null; echo '---DF---'; df -P -k / 2>/dev/null | tail -n +2",
	}, 5)
	if execErr == nil && res.Exited && res.ExitCode == 0 {
		parseIncusGuestTelemetry(res.Stdout, &info)
	}

	return info, nil
}

func (b *IncusBackend) FSTrim(id string) (compute.GuestFSTrimResult, error) {
	return compute.GuestFSTrimResult{}, compute.ErrNotImplemented
}

func parseIncusGuestTelemetry(out string, info *compute.GuestInfo) {
	parts := strings.SplitN(out, "---DF---", 2)
	osPart := strings.Split(strings.TrimSpace(parts[0]), "\n")
	if info.OS == nil {
		info.OS = &compute.GuestOSInfo{}
	}
	for i, line := range osPart {
		line = strings.TrimSpace(line)
		if i == 0 && line != "" {
			info.OS.KernelRelease = line
			continue
		}
		if i == 1 && line != "" {
			info.OS.Machine = line
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			info.OS.ID = v
		case "NAME":
			info.OS.Name = v
		case "PRETTY_NAME":
			info.OS.PrettyName = v
		case "VERSION":
			info.OS.Version = v
		case "VERSION_ID":
			info.OS.VersionID = v
		}
	}

	if len(parts) == 2 {
		for _, line := range strings.Split(strings.TrimSpace(parts[1]), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 6 {
				continue
			}
			totalKB, err1 := strconv.ParseInt(fields[1], 10, 64)
			usedKB, err2 := strconv.ParseInt(fields[2], 10, 64)
			if err1 != nil || err2 != nil || totalKB <= 0 || usedKB < 0 {
				continue
			}
			usedPct := int((usedKB * 100) / totalKB)
			info.Filesystems = append(info.Filesystems, compute.GuestFilesystem{
				Name:       fields[0],
				Mountpoint: fields[5],
				TotalBytes: totalKB * 1024,
				UsedBytes:  usedKB * 1024,
				UsedPct:    usedPct,
			})
		}
	}
}
func (b *IncusBackend) FSFreeze(id string, freeze bool) (int, error) {
	return 0, compute.ErrNotImplemented
}
func (b *IncusBackend) FSFreezeStatus(id string) (string, error) {
	return "", compute.ErrNotImplemented
}
func (b *IncusBackend) GuestSyncTime(id string) error {
	return compute.ErrNotImplemented
}

// --- Backup / Export / Import ---

func (b *IncusBackend) ExportDomain(ctx context.Context, id string, opts compute.ExportBackupOptions, w io.Writer) (backupstore.ProducerResult, error) {
	backupName := fmt.Sprintf("webkvm-export-%d", time.Now().UnixNano())
	op, err := b.client.CreateInstanceBackup(id, api.InstanceBackupsPost{Name: backupName})
	if err != nil {
		return backupstore.ProducerResult{}, err
	}
	if err := waitOperationLong(op); err != nil {
		if dop, derr := b.client.DeleteInstanceBackup(id, backupName); derr == nil {
			_ = waitOperation(dop)
		}
		return backupstore.ProducerResult{}, err
	}
	defer func() {
		if dop, derr := b.client.DeleteInstanceBackup(id, backupName); derr == nil {
			_ = waitOperation(dop)
		}
	}()

	body, err := b.exportStream(ctx, id, backupName)
	if err != nil {
		return backupstore.ProducerResult{}, err
	}
	defer body.Close()

	var out io.Writer = w
	var zw io.Closer
	if opts.Compress == "zstd" {
		level := opts.ZstdLevel
		if level < 1 || level > 22 {
			level = 19
		}
		enc, zerr := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(level)))
		if zerr != nil {
			return backupstore.ProducerResult{}, zerr
		}
		zw = enc
		out = enc
	}
	n, err := io.Copy(out, body)
	if err != nil {
		return backupstore.ProducerResult{}, err
	}
	if zw != nil {
		if cerr := zw.Close(); cerr != nil {
			return backupstore.ProducerResult{}, cerr
		}
	}
	return backupstore.ProducerResult{DisksIncluded: 1, TotalBytes: n}, nil
}

func (b *IncusBackend) exportStream(ctx context.Context, id, backup string) (io.ReadCloser, error) {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", b.socketPath)
		},
	}
	client := &http.Client{Transport: transport}
	u := fmt.Sprintf("http://unix.socket/1.0/instances/%s/backups/%s/export", url.PathEscape(id), url.PathEscape(backup))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("LXD export HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return resp.Body, nil
}

func (b *IncusBackend) ExportDomainOVA(ctx context.Context, id string, opts compute.OVAOptions, w io.Writer) error {
	return compute.ErrNotImplemented
}

func (b *IncusBackend) EstimateExportSize(ctx context.Context, id string, compress bool) (int64, error) {
	inst, _, err := b.client.GetInstance(id)
	if err != nil {
		return 0, err
	}
	if root, ok := inst.Devices["root"]; ok {
		if gb := parseDiskSizeGB(root["size"]); gb > 0 {
			return gb * int64(1<<30), nil
		}
	}
	return 0, nil
}

func (b *IncusBackend) EstimateOVASize(ctx context.Context, id string, target compute.OVATarget) (int64, error) {
	return 0, compute.ErrNotImplemented
}

// incusRestorePath returns a file Incus can restore. WebKVM exports wrap the
// Incus backup tarball (already gzip) in zstd, and Incus only unwraps gzip, so
// the outer layer is expanded into a temporary file beside the source.
func incusRestorePath(path string) (string, func(), error) {
	if err := netfile.Answers(path, poolWait); err != nil {
		return "", nil, fmt.Errorf("%w: %s", compute.ErrPoolDown, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	var magic [4]byte
	n, _ := io.ReadFull(f, magic[:])
	f.Close()
	if n < 4 || magic != [4]byte{0x28, 0xb5, 0x2f, 0xfd} {
		return path, func() {}, nil
	}

	in, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer in.Close()
	zr, err := zstd.NewReader(in)
	if err != nil {
		return "", nil, err
	}
	defer zr.Close()

	tmp, err := os.CreateTemp(filepath.Dir(path), "webkvm-restore-*.tar.gz")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = netfile.Remove(tmp.Name()) }
	if _, err := netfile.Save(tmp, zr); err != nil { // the source may be on a share
		cleanup()
		return "", nil, err
	}
	return tmp.Name(), cleanup, nil
}

func restoreNIC(dev map[string]string, opts compute.ImportOpts) (map[string]string, bool) {
	if dev != nil && dev["type"] != "nic" {
		return dev, false
	}
	if opts.Network != "" {
		if dev == nil {
			dev = incusBridgedNIC("eth0", opts.Network, nil)
		}
		delete(dev, "network")
		dev["nictype"] = "bridged"
		dev["parent"] = opts.Network
	}
	if dev == nil {
		return nil, false
	}
	if !opts.KeepMAC {
		dev["hwaddr"] = randomMAC()
	}
	return dev, opts.Network != "" || !opts.KeepMAC
}

func (b *IncusBackend) ImportDomain(tarPath, newName, poolName string, opts compute.ImportOpts) (string, string, []string, error) {
	if b.client == nil {
		return "", "", nil, errors.New("incus client not initialized")
	}
	if newName != "" {
		exists, err := b.DomainExists(newName)
		if err != nil {
			return "", "", nil, fmt.Errorf("check instance name: %w", err)
		}
		if exists {
			return "", "", nil, fmt.Errorf("%w: %q", compute.ErrInstanceExists, newName)
		}
	}
	restorePath, cleanup, err := incusRestorePath(tarPath)
	if err != nil {
		return "", "", nil, fmt.Errorf("prepare backup file: %w", err)
	}
	defer cleanup()

	f, err := os.Open(restorePath)
	if err != nil {
		return "", "", nil, fmt.Errorf("open backup file: %w", err)
	}
	defer f.Close()

	if opts.OnProgress != nil {
		opts.OnProgress(10, "restore_copying", map[string]any{"file": filepath.Base(tarPath)})
	}

	args := incus.InstanceBackupArgs{
		BackupFile: f,
		Name:       newName,
		PoolName:   poolName,
	}
	if poolName == "" || poolName == "webkvm-disks" {
		args.PoolName = ""
	}

	finish := b.trackInstanceMutation(newName, api.EventLifecycleInstanceCreated)
	op, err := b.client.CreateInstanceFromBackup(args)
	defer finish(err == nil)
	if err != nil {
		// shortcut: Incus exposes this collision as text; replace with backup.yaml name lookup before restore.
		if newName == "" && strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return "", "", nil, fmt.Errorf("%w: import again with a different name", compute.ErrInstanceExists)
		}
		return "", "", nil, fmt.Errorf("create instance from backup: %w", err)
	}
	if err := waitOperationLong(op); err != nil {
		if newName == "" && strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return "", "", nil, fmt.Errorf("%w: import again with a different name", compute.ErrInstanceExists)
		}
		return "", "", nil, fmt.Errorf("import backup: %w", err)
	}

	resolvedName := newName
	if resolvedName == "" {
		// Importing without a name used to return "" as both id and name,
		// which left the new instance unreachable for later metadata and
		// delete calls. The operation knows what it created.
		for _, u := range op.Get().Resources["instances"] {
			u = strings.TrimSuffix(u, "/")
			if i := strings.LastIndex(u, "/"); i >= 0 && i+1 < len(u) {
				resolvedName = u[i+1:]
			}
		}
	}
	var warnings []string
	if resolvedName != "" {
		inst, curETag, gerr := b.client.GetInstance(resolvedName)
		if gerr == nil {
			changed := false
			for k := range inst.Config {
				if strings.HasPrefix(k, "volatile.eth") || strings.HasPrefix(k, "volatile.last_state") {
					delete(inst.Config, k)
					changed = true
				}
			}
			if opts.Autostart != nil {
				if *opts.Autostart {
					inst.Config["boot.autostart"] = "true"
				} else {
					inst.Config["boot.autostart"] = "false"
				}
				changed = true
			}
			if nic, update := restoreNIC(inst.Devices["eth0"], opts); update {
				if opts.Network != "" {
					// Honour managed Incus networks and macvlan targets instead of
					// forcing them as a bridged parent.
					if nd, nerr := b.incusNICForNetwork(opts.Network, "eth0", nil); nerr == nil && (nd["network"] != "" || nd["nictype"] == "macvlan") {
						clean := map[string]string{"type": "nic"}
						for k, v := range nd {
							if k != "name" {
								clean[k] = v
							}
						}
						if hw := nic["hwaddr"]; hw != "" {
							clean["hwaddr"] = hw
						}
						nic = clean
					}
				}
				if inst.Devices == nil {
					inst.Devices = map[string]map[string]string{}
				}
				inst.Devices["eth0"] = nic
				changed = true
			}
			if changed {
				put := inst.Writable()
				// A PUT replaces config wholesale; Incus refuses to delete its
				// own volatile.idmap keys, so carry the existing ones over
				// unchanged instead of omitting them.
				if put.Config == nil {
					put.Config = map[string]string{}
				}
				for k, v := range inst.ExpandedConfig {
					if strings.HasPrefix(k, "volatile.") {
						put.Config[k] = v
					}
				}
				put.Devices = inst.Devices
				if uerr := b.updateInstance(resolvedName, put, curETag, waitOperation); uerr != nil {
					warnings = append(warnings, "Could not apply restored network or autostart settings: "+uerr.Error())
					slog.Warn("import: failed to update instance network", "name", resolvedName, "err", uerr)
				}
			}
		}
	}

	if opts.OnProgress != nil {
		opts.OnProgress(100, "done", nil)
	}

	return resolvedName, resolvedName, warnings, nil
}

func (b *IncusBackend) ImportOVA(ovaPath, newName, poolName string, _ compute.ImportOpts) (string, string, error) {
	return "", "", compute.ErrNotImplemented
}

func (b *IncusBackend) Capabilities() compute.Capabilities {
	return compute.Capabilities{
		SupportsSnapshots:     b.client != nil,
		SupportsSerialConsole: true,
	}
}
