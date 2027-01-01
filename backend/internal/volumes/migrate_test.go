package volumes

import (
	"errors"
	"reflect"
	"testing"
	"time"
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
	inventory := map[string][]models.StorageVolume{"p": {
		{Name: "old"}, {Name: "single", Capacity: 8 << 30}, {Name: "same"}, {Name: "group"},
		{Name: "ct/snapshot"}, {Name: "conflict"}, {Name: "noowner"}, {Name: "empty"}, {Name: "error"},
	}}
	r, err := s.Migrate(s.List(), inventory, att, vm)
	if err != nil || r.Assigned != 3 || r.Conflict != 1 || r.Unassigned != 4 || r.Removed != 1 {
		t.Fatalf("report: %+v %v", r, err)
	}
	if o, _ := s.Get("p", "single"); o.Capacity != 8<<30 {
		t.Fatalf("new migrated capacity: %+v", o)
	}
	if o, _ := s.Get("p", "same"); o.Owner != "alice" || len(o.Groups) != 0 {
		t.Fatalf("same: %+v", o)
	}
	if o, _ := s.Get("p", "group"); o.Owner != "" || !reflect.DeepEqual(o.Groups, []string{"dev"}) {
		t.Fatalf("group: %+v", o)
	}
	before := s.List()
	r, err = s.Migrate(s.List(), inventory, att, vm)
	if err != nil || r.Assigned != 0 || r.Removed != 0 || !reflect.DeepEqual(before, s.List()) {
		t.Fatalf("second: %+v %v", r, err)
	}
}

func TestMigrateBackfillsCapacityWithoutChangingOwnership(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	owner := Owner{Owner: "alice", Groups: []string{"team"}, CreatedAt: time.Now().UTC()}
	if err := s.Set("p", "detached", owner); err != nil {
		t.Fatal(err)
	}
	inventory := map[string][]models.StorageVolume{"p": {{Name: "detached", Capacity: 8 << 30}}}
	// Existing ownership needs no attachment evidence.
	r, err := s.Migrate(s.List(), inventory, nil, nil)
	if err != nil || r.Backfilled != 1 || r.Assigned != 0 {
		t.Fatalf("backfill: %+v %v", r, err)
	}
	reopened, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	owner.Capacity = 8 << 30
	if got, ok := reopened.Get("p", "detached"); !ok || !reflect.DeepEqual(got, owner) {
		t.Fatalf("persisted owner: %+v, want %+v", got, owner)
	}
	inventory["p"][0].Capacity = 1 << 30
	r, err = reopened.Migrate(reopened.List(), inventory, nil, nil)
	if got, _ := reopened.Get("p", "detached"); err != nil || r.Backfilled != 0 || !reflect.DeepEqual(got, owner) {
		t.Fatalf("known capacity changed: %+v, report %+v, error %v", got, r, err)
	}
}

func TestMigrateKeepsWhatItCannotKnow(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, pool := range []string{"down", "empty", "ok"} {
		if err := s.Set(pool, "a", Owner{Owner: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	known := s.List()
	// Created or moved while the volumes were being listed.
	if err := s.Set("ok", "new", Owner{Owner: "bob"}); err != nil {
		t.Fatal(err)
	}
	attached := func(string, string) ([]models.VolumeAttachment, error) {
		// Somebody else can read the registry meanwhile.
		if _, ok := s.Get("ok", "new"); !ok {
			t.Error("the registry is not readable")
		}
		return nil, nil
	}
	r, err := s.Migrate(known, map[string][]models.StorageVolume{"empty": nil, "ok": {{Name: "b"}}}, attached, nil)
	if err != nil || r.Removed != 1 || r.Unassigned != 1 {
		t.Fatalf("report %+v, %v", r, err)
	}
	for _, v := range []struct {
		pool, name string
		want       bool
	}{{"down", "a", true}, {"empty", "a", true}, {"ok", "a", false}, {"ok", "new", true}} {
		if _, ok := s.Get(v.pool, v.name); ok != v.want {
			t.Errorf("%s/%s registered = %v, want %v", v.pool, v.name, ok, v.want)
		}
	}
}
