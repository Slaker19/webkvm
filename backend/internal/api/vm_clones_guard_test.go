package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

type cloneGuardBackend struct {
	compute.Backend
	src   models.VM
	exist bool
	meta  models.VMMeta
	pools []models.StoragePool
}

func (b *cloneGuardBackend) GetDomain(string) (models.VM, error) { return b.src, nil }
func (b *cloneGuardBackend) DomainExists(string) (bool, error)   { return b.exist, nil }
func (b *cloneGuardBackend) GetVMMeta(string) (models.VMMeta, error) {
	return b.meta, nil
}
func (b *cloneGuardBackend) ListStoragePools() ([]models.StoragePool, error) {
	return b.pools, nil
}
func (b *cloneGuardBackend) DiskPoolName() string { return "owner-pool" }
func (b *cloneGuardBackend) ListDomains() ([]models.VM, error) {
	return []models.VM{b.src}, nil
}
func (b *cloneGuardBackend) CloneDomain(string, models.CloneVMRequest) (models.VM, error) {
	return models.VM{ID: "copy"}, nil
}

func contextWithRoute(req *http.Request, ctx *chi.Context) context.Context {
	return context.WithValue(req.Context(), chi.RouteCtxKey, ctx)
}

func TestRemoteKVMCloneReturnsNotImplemented(t *testing.T) {
	h := &Handler{remote: &remoteTarget{}}
	for _, handler := range []http.HandlerFunc{h.CloneVM, h.BatchCloneVM} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("status = %d, want 501: %s", rec.Code, rec.Body.String())
		}
	}
}

func TestCloneVMRefusesTakenTargetName(t *testing.T) {
	h := &Handler{compute: &cloneGuardBackend{exist: true}}
	req := httptest.NewRequest(http.MethodPost, "/api/vms/source/clone", strings.NewReader(`{"name":"taken"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", models.RoleAdmin)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "source")
	req = req.WithContext(contextWithRoute(req, ctx))
	rec := httptest.NewRecorder()

	h.CloneVM(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
}

func TestCloneVMSeparatesPlacementPermissionsFromOwnerQuota(t *testing.T) {
	users, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []models.CreateUserRequest{
		{Username: "alice", Password: "TestPassword123!", AllowedPools: []string{"owner-pool"},
			AllowedNetworks: []string{"owner-network"}},
		{Username: "bob", Password: "TestPassword123!", AllowedPools: []string{"caller-pool"},
			AllowedNetworks: []string{"caller-network"}, AllowedTags: []string{"team"}},
	} {
		if _, err := users.Create(account); err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{userStore: users, compute: &cloneGuardBackend{
		src:  models.VM{ID: "source", OwnerID: "alice", VCPUs: 2},
		meta: models.VMMeta{OwnerID: "alice", Tags: []string{"team"}},
		pools: []models.StoragePool{
			{Name: "owner-pool", Purpose: compute.PoolPurposeDisk},
			{Name: "caller-pool", Purpose: compute.PoolPurposeDisk},
		},
	}}
	r := chi.NewRouter()
	r.With(h.requireVMOwnership).Post("/vms/{id}/clone", h.CloneVM)

	for _, tc := range []struct {
		name, body, message string
		want                int
	}{
		{"requested pool", `{"name":"copy","pool":"owner-pool"}`, `pool "owner-pool" is not available`, http.StatusForbidden},
		{"default pool", `{"name":"copy"}`, `pool "owner-pool" is not available`, http.StatusForbidden},
		{"requested network", `{"name":"copy","pool":"caller-pool","network":"owner-network"}`, `network "owner-network" is not available`, http.StatusForbidden},
		{"caller quota", `{"name":"copy","pool":"caller-pool","network":"caller-network"}`, "quota exceeded: bob", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.want == http.StatusConflict {
				if _, err := users.Update("bob", models.UpdateUserRequest{Quota: &models.Quota{MaxVCPUs: 1}}); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(http.MethodPost, "/vms/source/clone", strings.NewReader(tc.body))
			req.Header.Set("X-User", "bob")
			req.Header.Set("X-Role", models.RoleOperator)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if rec.Code != tc.want || !strings.Contains(body["error"], tc.message) {
				t.Fatalf("status = %d, want %d with %q: %s", rec.Code, tc.want, tc.message, rec.Body.String())
			}
		})
	}
}

func TestBatchCloneContainerRejectsLinked(t *testing.T) {
	be := &cloneGuardBackend{src: models.VM{ID: "c1", Type: "container", Hypervisor: "incus"}}
	h := &Handler{compute: be}
	req := httptest.NewRequest(http.MethodPost, "/api/vms/c1/batch-clone",
		strings.NewReader(`{"base_name":"copy","count":2,"linked":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", models.RoleAdmin)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "c1")
	req = req.WithContext(contextWithRoute(req, ctx))
	rec := httptest.NewRecorder()

	h.BatchCloneVM(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestBatchCloneRejectsTakenTargetBeforeCloning(t *testing.T) {
	be := &cloneGuardBackend{src: models.VM{ID: "src", Type: "vm"}, exist: true}
	h := &Handler{compute: be}
	req := httptest.NewRequest(http.MethodPost, "/api/vms/src/batch-clone",
		strings.NewReader(`{"base_name":"copy","count":2}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", models.RoleAdmin)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "src")
	req = req.WithContext(contextWithRoute(req, ctx))
	rec := httptest.NewRecorder()

	h.BatchCloneVM(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
}

// The job would fail a moment later, when the caller already has a 202.
func TestCloneRefusesARunningSource(t *testing.T) {
	h := &Handler{compute: &cloneGuardBackend{src: models.VM{Name: "source", State: models.VMStateRunning}}}
	for body, handler := range map[string]http.HandlerFunc{`{"name":"copy"}`: h.CloneVM, `{"count":2,"prefix":"copy"}`: h.BatchCloneVM} {
		req := httptest.NewRequest(http.MethodPost, "/api/vms/source/clone", strings.NewReader(body))
		req.Header.Set("X-User", "admin")
		req.Header.Set("X-Role", models.RoleAdmin)
		ctx := chi.NewRouteContext()
		ctx.URLParams.Add("id", "source")
		rec := httptest.NewRecorder()

		handler(rec, req.WithContext(contextWithRoute(req, ctx)))

		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "must be stopped") {
			t.Errorf("%s: status = %d: %s", body, rec.Code, rec.Body.String())
		}
	}
}
