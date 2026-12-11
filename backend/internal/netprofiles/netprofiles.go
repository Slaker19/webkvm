// Package netprofiles stores network requirements and compares them with local observations.
package netprofiles

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"webkvm/internal/netstore"
	"webkvm/internal/sysutil"
)

type Profile struct {
	Name   string `json:"name"`
	Bridge string `json:"bridge"`
	VLAN   int    `json:"vlan,omitempty"` // zero means no VLAN requirement
	MTU    int    `json:"mtu"`
	Mode   string `json:"mode"`
}

var profileName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,63}$`)
var interfaceName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,15}$`)

func (p Profile) Validate() error {
	if !profileName.MatchString(p.Name) || p.Name == "." || p.Name == ".." {
		return fmt.Errorf("invalid profile name %q", p.Name)
	}
	if !interfaceName.MatchString(p.Bridge) || p.Bridge == "." || p.Bridge == ".." {
		return fmt.Errorf("invalid interface name %q", p.Bridge)
	}
	if p.VLAN < 0 || p.VLAN > 4094 {
		return fmt.Errorf("VLAN must be between 1 and 4094, or zero when absent")
	}
	if p.MTU < 576 || p.MTU > 9216 {
		return fmt.Errorf("MTU must be between 576 and 9216")
	}
	if p.Mode != "bridge" && p.Mode != "bond" {
		return fmt.Errorf("mode must be bridge or bond")
	}
	return nil
}

type Store struct {
	mu       sync.Mutex
	path     string
	profiles map[string]Profile
}

func Open(dataDir string) (*Store, error) {
	s := &Store{path: filepath.Join(dataDir, "netprofiles.json"), profiles: map[string]Profile{}}
	b, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &s.profiles); err != nil {
		return nil, err
	}
	if s.profiles == nil {
		s.profiles = map[string]Profile{}
	}
	for k, p := range s.profiles {
		if err = p.Validate(); err != nil {
			return nil, fmt.Errorf("invalid stored profile %q: %w", k, err)
		}
		if k != p.Name {
			return nil, fmt.Errorf("profile key %q does not match name", k)
		}
	}
	return s, nil
}
func (s *Store) save(profiles map[string]Profile) error {
	data, err := json.MarshalIndent(profiles, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(s.path), 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".netprofiles-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}
func (s *Store) Save(p Profile) error {
	if err := p.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make(map[string]Profile, len(s.profiles)+1)
	for k, v := range s.profiles {
		next[k] = v
	}
	next[p.Name] = p
	if err := s.save(next); err != nil {
		return err
	}
	s.profiles = next
	return nil
}
func (s *Store) Get(name string) (Profile, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.profiles[name]
	return p, ok
}
func (s *Store) All() []Profile {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Profile, 0, len(s.profiles))
	for _, p := range s.profiles {
		out = append(out, p)
	}
	return out
}
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.profiles[name]; !ok {
		return nil
	}
	next := make(map[string]Profile, len(s.profiles)-1)
	for k, v := range s.profiles {
		if k != name {
			next[k] = v
		}
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.profiles = next
	return nil
}

type Link struct {
	Mode          string           `json:"mode"`
	MTU           int              `json:"mtu"`
	Managed       bool             `json:"managed"`
	VLANFiltering bool             `json:"vlan_filtering"`
	VLANs         map[int][]string `json:"vlans"`
}
type Observed struct {
	Node  string          `json:"node"`
	Links map[string]Link `json:"links"`
}
type DifferenceType string

const (
	BridgeMissing DifferenceType = "bridge_missing"
	VLANMissing   DifferenceType = "vlan_missing"
	MTUMismatch   DifferenceType = "mtu_mismatch"
	ModeMismatch  DifferenceType = "mode_mismatch"
)

type Difference struct {
	Type    DifferenceType `json:"type"`
	Message string         `json:"message"`
}

// Probe requires bridge's JSON output; if unsupported, upgrade iproute2 before probing.
func Probe(ctx context.Context, runner sysutil.CommandRunner, node string, managed *netstore.Store) (Observed, error) {
	out := Observed{Node: node, Links: map[string]Link{}}
	if runner == nil || managed == nil || strings.TrimSpace(node) == "" {
		return out, fmt.Errorf("runner, node and network store are required")
	}
	raw, err := runner.Run(ctx, "ip", "-d", "link", "show")
	if err != nil {
		return out, fmt.Errorf("ip link probe: %w", err)
	}
	type item struct {
		name, master string
		mtu          int
		mode         string
		filter       bool
	}
	var items []item
	var current *item
	scan := bufio.NewScanner(strings.NewReader(string(raw)))
	scan.Buffer(make([]byte, 4096), 1024*1024)
	for scan.Scan() {
		line := scan.Text()
		if len(line) > 0 && line[0] >= '0' && line[0] <= '9' {
			parts := strings.SplitN(line, ":", 3)
			if len(parts) != 3 {
				return out, fmt.Errorf("invalid ip link header")
			}
			name := strings.Split(strings.TrimSpace(parts[1]), "@")[0]
			fields := strings.Fields(parts[2])
			it := item{name: name}
			for i := 0; i+1 < len(fields); i++ {
				switch fields[i] {
				case "mtu":
					it.mtu, err = strconv.Atoi(fields[i+1])
					if err != nil {
						return out, fmt.Errorf("invalid MTU for %s", name)
					}
				case "master":
					it.master = fields[i+1]
				}
			}
			if it.mtu <= 0 {
				return out, fmt.Errorf("missing MTU for %s", name)
			}
			items = append(items, it)
			current = &items[len(items)-1]
			continue
		}
		if current != nil {
			fields := strings.Fields(line)
			if len(fields) > 0 && (fields[0] == "bridge" || fields[0] == "bond") {
				current.mode = fields[0]
				for i := 0; i+1 < len(fields); i++ {
					if fields[i] == "vlan_filtering" {
						current.filter = fields[i+1] == "1"
					}
				}
			}
		}
	}
	if err = scan.Err(); err != nil {
		return out, err
	}
	if len(items) == 0 {
		return out, fmt.Errorf("empty ip link output")
	}
	masters := map[string]string{}
	for _, it := range items {
		masters[it.name] = it.master
		if it.mode != "" {
			_, ok := managed.Get(it.name)
			out.Links[it.name] = Link{Mode: it.mode, MTU: it.mtu, Managed: ok, VLANFiltering: it.filter, VLANs: map[int][]string{}}
		}
	}
	raw, err = runner.Run(ctx, "bridge", "-j", "vlan", "show")
	if err != nil {
		return Observed{}, fmt.Errorf("bridge VLAN JSON probe (iproute2 with -j required): %w", err)
	}
	var entries []struct {
		IfName string `json:"ifname"`
		VLANs  []struct {
			VLAN    int `json:"vlan"`
			VLANEnd int `json:"vlanEnd"`
		} `json:"vlans"`
	}
	if err = json.Unmarshal(raw, &entries); err != nil || entries == nil {
		return Observed{}, fmt.Errorf("invalid bridge VLAN JSON: %v", err)
	}
	for _, entry := range entries {
		owner := entry.IfName
		if _, ok := out.Links[owner]; !ok {
			owner = masters[entry.IfName]
		}
		link, ok := out.Links[owner]
		if !ok {
			continue
		}
		for _, v := range entry.VLANs {
			end := v.VLANEnd
			if end == 0 {
				end = v.VLAN
			}
			if v.VLAN < 1 || end > 4094 || end < v.VLAN {
				return Observed{}, fmt.Errorf("invalid VLAN range on %s", entry.IfName)
			}
			for id := v.VLAN; id <= end; id++ {
				link.VLANs[id] = append(link.VLANs[id], entry.IfName)
			}
		}
		out.Links[owner] = link
	}
	return out, nil
}
func Diff(p Profile, o Observed) []Difference {
	l, ok := o.Links[p.Bridge]
	if !ok {
		return []Difference{{BridgeMissing, fmt.Sprintf("Create or select interface %q on node %q.", p.Bridge, o.Node)}}
	}
	var d []Difference
	if l.Mode != p.Mode {
		d = append(d, Difference{ModeMismatch, fmt.Sprintf("Interface %q on node %q is %s; configure the required %s mode.", p.Bridge, o.Node, l.Mode, p.Mode)})
	}
	if l.MTU != p.MTU {
		d = append(d, Difference{MTUMismatch, fmt.Sprintf("Set MTU %d on interface %q on node %q (currently %d).", p.MTU, p.Bridge, o.Node, l.MTU)})
	}
	if p.VLAN != 0 && (!l.VLANFiltering || len(l.VLANs[p.VLAN]) == 0) {
		d = append(d, Difference{VLANMissing, fmt.Sprintf("Verify VLAN %d and VLAN filtering on interface %q on node %q.", p.VLAN, p.Bridge, o.Node)})
	}
	return d
}
