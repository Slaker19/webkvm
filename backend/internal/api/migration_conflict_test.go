package api

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"
	"webkvm/internal/libvirt"
)

func TestMigrationConflictResidual(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		err := libvirt.ErrMigrationUncertain
		if mixed {
			err = errors.Join(&libvirt.ResidualDefinitionError{RunningNode: "a", ResidualNode: "b"}, errors.New("EOF"))
		}
		w := httptest.NewRecorder()
		writeMigrationConflict(w, err)
		var m map[string]string
		if json.Unmarshal(w.Body.Bytes(), &m) != nil || w.Code != 409 || m["code"] != "migration_location_unknown" || m["error"] == "" {
			t.Fatal(w)
		}
		if mixed {
			if m["warning"] != "residual_definition" || m["running_node"] != "a" || m["residual_node"] != "b" {
				t.Fatal(m)
			}
		} else if len(m) != 2 {
			t.Fatal(m)
		}
	}
}
