package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"webkvm/internal/auth"
	"webkvm/internal/models"
	"webkvm/internal/teams"
)

func TestTeamsMigrationAndVMAccess(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	var err error
	h.teams, err = teams.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.compute = &volOwnerBackend{createContainerBackend: base, meta: models.VMMeta{Groups: []string{"dev"}}}
	dev := []string{"dev"}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedGroups: &dev}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-User", "carol")
	r.Header.Set("X-Role", models.RoleOperator)
	if err := h.requireVMAccess(r, "vm"); err != nil {
		t.Fatal(err)
	}
	h.migrateTeams()
	h.migrateTeams()
	team, ok := h.teams.Get("dev")
	if !ok || len(team.Members) != 1 || team.Members[0] != "carol" {
		t.Fatal(team)
	}
	empty := []string{}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedGroups: &empty}); err != nil {
		t.Fatal(err)
	}
	if err := h.requireVMAccess(r, "vm"); err != nil {
		t.Fatal(err)
	}
}

func TestTeamRemovalRevokesLegacyAccess(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	var err error
	h.teams, err = teams.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.compute = &volOwnerBackend{createContainerBackend: base, meta: models.VMMeta{Groups: []string{"dev"}}}
	dev := []string{"dev"}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedGroups: &dev}); err != nil {
		t.Fatal(err)
	}
	h.migrateTeams()

	// The administrator removes carol from the team. Her user record still
	// carries the legacy name, which must not keep granting access.
	if err := h.teams.Set(teams.Team{Name: "dev"}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-User", "carol")
	r.Header.Set("X-Role", models.RoleOperator)
	if err := h.requireVMAccess(r, "vm"); err == nil {
		t.Fatal("a removed team member still has access through the legacy list")
	}

	// A restart must not re-add the removed member.
	h.migrateTeams()
	if err := h.requireVMAccess(r, "vm"); err == nil {
		t.Fatal("migration restored a removed team member")
	}
}

// Deleting a team must revoke the access its legacy group list still grants,
// and the startup migration must not bring the team back.
func TestTeamDeletionRevokesLegacyAccess(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	dir := t.TempDir()
	var err error
	h.teams, err = teams.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.compute = &volOwnerBackend{createContainerBackend: base, meta: models.VMMeta{Groups: []string{"dev"}}}
	dev := []string{"dev"}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedGroups: &dev}); err != nil {
		t.Fatal(err)
	}
	h.migrateTeams()

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-User", "carol")
	r.Header.Set("X-Role", models.RoleOperator)
	if err := h.requireVMAccess(r, "vm"); err != nil {
		t.Fatalf("team member lost access: %v", err)
	}

	if err := h.teams.Delete("dev"); err != nil {
		t.Fatal(err)
	}
	if err := h.requireVMAccess(r, "vm"); err == nil {
		t.Fatal("deleting the team left access open through the legacy group list")
	}

	// Restart: a fresh store over the same directory, then the migration
	// that rebuilds teams from the legacy lists.
	h.teams, err = teams.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.migrateTeams()
	if _, ok := h.teams.Get("dev"); ok {
		t.Fatal("the startup migration recreated a deleted team")
	}
	if err := h.requireVMAccess(r, "vm"); err == nil {
		t.Fatal("the startup migration restored access through the legacy list")
	}
}

// Recreating a deleted team hands the name back to the team store: the
// retirement is cleared and the legacy list stops counting.
func TestTeamRecreateClearsRetirement(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	h.teams, _ = teams.New(t.TempDir())
	h.compute = &volOwnerBackend{createContainerBackend: base, meta: models.VMMeta{Groups: []string{"dev"}}}
	dev := []string{"dev"}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedGroups: &dev}); err != nil {
		t.Fatal(err)
	}
	h.migrateTeams()

	if err := h.teams.Delete("dev"); err != nil {
		t.Fatal(err)
	}
	if !h.teams.IsRetired("dev") {
		t.Fatal("deleted team name was not retired")
	}
	if err := h.teams.Set(teams.Team{Name: "dev", Members: []string{"carol"}}); err != nil {
		t.Fatal(err)
	}
	if h.teams.IsRetired("dev") {
		t.Fatal("recreating the team did not clear the retirement")
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-User", "carol")
	r.Header.Set("X-Role", models.RoleOperator)
	if err := h.requireVMAccess(r, "vm"); err != nil {
		t.Fatalf("member of the recreated team has no access: %v", err)
	}

	// Removing the member again must not fall back to the legacy list.
	if err := h.teams.Set(teams.Team{Name: "dev"}); err != nil {
		t.Fatal(err)
	}
	if err := h.requireVMAccess(r, "vm"); err == nil {
		t.Fatal("legacy list granted access after the member was removed")
	}
}

func TestTeamEndpoints(t *testing.T) {
	h, _ := newCreateContainerHarness(t, models.Quota{})
	var err error
	h.teams, err = teams.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get("/api/teams", h.ListTeams)
	r.With(auth.RequireRole(models.RoleAdmin)).Put("/api/teams/{name}", h.PutTeam)
	r.With(auth.RequireRole(models.RoleAdmin)).Delete("/api/teams/{name}", h.DeleteTeam)
	request := func(method, path, body, role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Role", role)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if got := request(method, "/api/teams/dev", `{}`, models.RoleOperator).Code; got != 403 {
			t.Fatalf("%s: %d", method, got)
		}
	}
	if got := request("PUT", "/api/teams/dev", `{"members":["missing"]}`, models.RoleAdmin).Code; got != 400 {
		t.Fatal(got)
	}
	if got := request("PUT", "/api/teams/dev", `{"members":["carol"],"description":"private"}`, models.RoleAdmin).Code; got != 200 {
		t.Fatal(got)
	}
	rec := request("GET", "/api/teams", "", models.RoleOperator)
	var list []teams.Team
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].Name != "dev" || len(list[0].Members) != 1 || list[0].Description != "" {
		t.Fatal(rec.Body.String(), err)
	}
	if got := request("DELETE", "/api/teams/dev", "", models.RoleAdmin).Code; got != 200 {
		t.Fatal(got)
	}
	if _, ok := h.teams.Get("dev"); ok {
		t.Fatal("team still exists")
	}
}
