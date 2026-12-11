package volumes

import (
	"errors"
	"sort"
	"strings"
	"time"
	"webkvm/internal/models"
)

type VMInfo struct {
	ID     string
	Owner  string
	Groups []string
}
type Report struct {
	Assigned       int
	Conflict       int
	Unassigned     int
	UnassignedList []string
	Removed        int
	Backfilled     int
}

func (s *Store) Migrate(poolVols map[string][]models.StorageVolume, attachments func(string, string) ([]models.VolumeAttachment, error), vms func(string) (VMInfo, error)) (Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	report := Report{}
	inventory := make(map[string]bool)
	knownPools := make(map[string]bool)
	for pool, vols := range poolVols {
		if !valid(pool) {
			return report, errors.New("invalid pool")
		}
		knownPools[pool] = true
		for _, vol := range vols {
			name := vol.Name
			if !valid(name) {
				return report, errors.New("invalid volume name")
			}
			inventory[pool+"/"+name] = true
		}
	}
	previous := make(map[string]Owner, len(s.vols))
	for k, v := range s.vols {
		previous[k] = v
	}
	for key := range s.vols {
		if inventory[key] {
			continue
		}
		// Only drop entries for pools this process can see. In an HA
		// cluster the registry is shared, but each node may see a
		// different subset of pools; deleting the other node's entries
		// would silently lose their ownership.
		pool := key
		if i := strings.Index(key, "/"); i >= 0 {
			pool = key[:i]
		}
		if !knownPools[pool] {
			continue
		}
		delete(s.vols, key)
		report.Removed++
	}
	for pool, vols := range poolVols {
		for _, vol := range vols {
			name := vol.Name
			key := pool + "/" + name
			if owner, ok := s.vols[key]; ok {
				if owner.Capacity <= 0 && vol.Capacity > 0 {
					owner.Capacity = vol.Capacity
					s.vols[key] = owner
					report.Backfilled++
				}
				continue
			}
			links, err := attachments(pool, name)
			infos := make([]VMInfo, 0, len(links))
			if err == nil {
				for _, link := range links {
					info, e := vms(link.VMID)
					if e != nil {
						err = e
						break
					}
					infos = append(infos, info)
				}
			}
			var owner Owner
			if err == nil && len(infos) == 1 && infos[0].Owner != "" {
				owner.Owner = infos[0].Owner
				owner.Groups = append([]string(nil), infos[0].Groups...)
			} else if err == nil && len(infos) > 1 {
				same := infos[0].Owner != ""
				common := make(map[string]bool)
				for _, g := range infos[0].Groups {
					if g != "" {
						common[g] = true
					}
				}
				for _, info := range infos[1:] {
					if info.Owner != infos[0].Owner {
						same = false
					}
					found := make(map[string]bool)
					for _, g := range info.Groups {
						found[g] = true
					}
					for g := range common {
						if !found[g] {
							delete(common, g)
						}
					}
				}
				if same {
					owner.Owner = infos[0].Owner
				} else {
					groups := make([]string, 0, len(common))
					for g := range common {
						groups = append(groups, g)
					}
					sort.Strings(groups)
					if len(groups) > 0 {
						owner.Groups = []string{groups[0]}
					} else {
						report.Conflict++
					}
				}
			}
			if owner.Owner == "" && len(owner.Groups) == 0 {
				report.Unassigned++
				report.UnassignedList = append(report.UnassignedList, key)
				continue
			}
			owner.Capacity = max(0, vol.Capacity)
			owner.CreatedAt = time.Now().UTC()
			s.vols[key] = owner
			report.Assigned++
		}
	}
	sort.Strings(report.UnassignedList)
	if report.Assigned > 0 || report.Removed > 0 || report.Backfilled > 0 {
		if err := s.save(); err != nil {
			s.vols = previous
			return report, err
		}
	}
	return report, nil
}
