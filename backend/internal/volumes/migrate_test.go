package volumes

import (
	"errors"
	"reflect"
	"testing"
	"webkvm/internal/models"
)

func TestMigrate(t *testing.T) {
	s, _ := New(t.TempDir())
	_ = s.Set("p", "old", Owner{Owner: "keep"})
	_ = s.Set("p", "gone", Owner{Owner: "gone"})
	links := map[string][]models.VolumeAttachment{
		"single": {{VMID: "a"}}, "same": {{VMID: "a"}, {VMID: "b"}},
		"group": {{VMID: "a"}, {VMID: "c"}}, "conflict": {{VMID: "a"}, {VMID: "d"}},
		"noowner": {{VMID: "d"}},
	}
	infos := map[string]VMInfo{"a": {Owner: "alice", Groups: []string{"dev"}}, "b": {Owner: "alice"}, "c": {Owner: "bob", Groups: []string{"dev"}}, "d": {}}
	att := func(_, n string) ([]models.VolumeAttachment, error) {
		if n == "error" {
			return nil, errors.New("offline")
		}
		return links[n], nil
	}
	vm := func(id string) (VMInfo, error) { return infos[id], nil }
	inventory := map[string][]string{"p": {"old", "single", "same", "group", "conflict", "noowner", "empty", "error"}}
	r, err := s.Migrate(inventory, att, vm)
	if err != nil || r.Assigned != 3 || r.Conflict != 1 || r.Unassigned != 4 || r.Removed != 1 {
		t.Fatalf("report: %+v %v", r, err)
	}
	if o, _ := s.Get("p", "same"); o.Owner != "alice" || len(o.Groups) != 0 {
		t.Fatalf("same: %+v", o)
	}
	if o, _ := s.Get("p", "group"); o.Owner != "" || !reflect.DeepEqual(o.Groups, []string{"dev"}) {
		t.Fatalf("group: %+v", o)
	}
	before := s.List()
	r, err = s.Migrate(inventory, att, vm)
	if err != nil || r.Assigned != 0 || r.Removed != 0 || !reflect.DeepEqual(before, s.List()) {
		t.Fatalf("second: %+v %v", r, err)
	}
}
