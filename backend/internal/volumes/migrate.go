package volumes

import (
	"errors"
	"maps"
	"slices"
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

// Migrate brings the registry up to date with the volumes that exist: it drops
// those that are gone, and gives an owner to the ones without it if the VMs that
// use them leave no doubt. known is the registry from before listing the volumes:
// what was registered since then is not in poolVols and stays.
func (s *Store) Migrate(known map[string]Owner, poolVols map[string][]models.StorageVolume, attachments func(string, string) ([]models.VolumeAttachment, error), vms func(string) (VMInfo, error)) (Report, error) {
	report := Report{}
	inventory := make(map[string]models.StorageVolume)
	// The hypervisor is asked before taking the lock: it may take its time.
	found := make(map[string]Owner)
	for pool, vols := range poolVols {
		if !valid(pool) {
			return report, errors.New("invalid pool")
		}
		for _, vol := range vols {
			// Incus lists the snapshots of an instance as "name/snapshot".
			// They are not volumes to own, and one of them must not stop
			// the rest from getting their owner.
			if !valid(vol.Name) {
				continue
			}
			key := pool + "/" + vol.Name
			inventory[key] = vol
			if _, ok := known[key]; ok {
				continue
			}
			owner, conflict := ownerOf(pool, vol.Name, attachments, vms)
			if conflict {
				report.Conflict++
			}
			if owner.Owner == "" && len(owner.Groups) == 0 {
				report.Unassigned++
				report.UnassignedList = append(report.UnassignedList, key)
				continue
			}
			found[key] = owner
		}
	}
	sort.Strings(report.UnassignedList)

	s.mu.Lock()
	defer s.mu.Unlock()
	previous := maps.Clone(s.vols)
	for key, owner := range s.vols {
		vol, exists := inventory[key]
		if exists {
			if owner.Capacity <= 0 && vol.Capacity > 0 {
				owner.Capacity = vol.Capacity
				s.vols[key] = owner
				report.Backfilled++
			}
			continue
		}
		// Only drop entries for pools this process can see. In an HA
		// cluster the registry is shared, but each node may see a
		// different subset of pools; deleting the other node's entries
		// would silently lose their ownership. A nil inventory is unverified. A non-nil
		// empty inventory confirms that the last volume was removed.
		pool, _, _ := strings.Cut(key, "/")
		if _, before := known[key]; before && poolVols[pool] != nil {
			delete(s.vols, key)
			report.Removed++
		}
	}
	for key, owner := range found {
		if _, ok := s.vols[key]; ok {
			continue
		}
		owner.Capacity = max(0, inventory[key].Capacity)
		owner.CreatedAt = time.Now().UTC()
		s.vols[key] = owner
		report.Assigned++
	}
	if report.Assigned > 0 || report.Removed > 0 || report.Backfilled > 0 {
		if err := s.save(); err != nil {
			s.vols = previous
			return report, err
		}
	}
	return report, nil
}

// ownerOf says whose a volume is by the VMs that use it. If they belong to
// several users it is of the group that all of them share.
func ownerOf(pool, name string, attachments func(string, string) ([]models.VolumeAttachment, error), vms func(string) (VMInfo, error)) (owner Owner, conflict bool) {
	links, err := attachments(pool, name)
	if err != nil || len(links) == 0 {
		return owner, false
	}
	infos := make([]VMInfo, 0, len(links))
	for _, link := range links {
		info, err := vms(link.VMID)
		if err != nil {
			return owner, false
		}
		infos = append(infos, info)
	}
	if len(infos) == 1 {
		if infos[0].Owner != "" {
			owner.Owner, owner.Groups = infos[0].Owner, slices.Clone(infos[0].Groups)
		}
		return owner, false
	}
	same := infos[0].Owner != ""
	common := slices.DeleteFunc(slices.Clone(infos[0].Groups), func(g string) bool { return g == "" })
	for _, info := range infos[1:] {
		same = same && info.Owner == infos[0].Owner
		common = slices.DeleteFunc(common, func(g string) bool { return !slices.Contains(info.Groups, g) })
	}
	switch {
	case same:
		owner.Owner = infos[0].Owner
	case len(common) > 0:
		owner.Groups = []string{slices.Min(common)}
	default:
		conflict = true
	}
	return owner, conflict
}
