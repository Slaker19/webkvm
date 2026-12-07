package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

// volumeAuthBackend answers the storage-volume handlers: pool purposes for the
// move checks, the attachment and backing-dependant maps that decide who may
// touch a volume, and the two mutations, which only record that they ran.
type volumeAuthBackend struct {
	compute.Backend
	pools       []models.StoragePool
	attachments map[string][]models.VolumeAttachment
	dependents  map[string][]string
	owners      map[string]string
	capacity    int64
	resized     []string
	moved       []string
	movedCh     chan struct{}
}

func (b *volumeAuthBackend) ListStoragePools() ([]models.StoragePool, error) { return b.pools, nil }

func (b *volumeAuthBackend) FindVolumeAttachments(pool, name string) ([]models.VolumeAttachment, error) {
	return b.attachments[pool+"/"+name], nil
}

func (b *volumeAuthBackend) BackingDependents(pool, name string) ([]string, error) {
	return b.dependents[pool+"/"+name], nil
}

func (b *volumeAuthBackend) GetStorageVolume(pool, name string) (models.StorageVolume, error) {
	return models.StorageVolume{Name: name, Pool: pool, Capacity: b.capacity}, nil
}

func (b *volumeAuthBackend) ResizeStorageVolume(pool, name string, _ int64) error {
	b.resized = append(b.resized, pool+"/"+name)
	return nil
}

func (b *volumeAuthBackend) MoveVolume(srcPool, volName, destPool string, _ compute.MoveVolumeOpts) error {
	b.moved = append(b.moved, srcPool+"/"+volName+"->"+destPool)
	if b.movedCh != nil {
		select {
		case b.movedCh <- struct{}{}:
		default:
		}
	}
	return nil
}

func (b *volumeAuthBackend) GetVMMeta(id string) (models.VMMeta, error) {
	return models.VMMeta{OwnerID: b.owners[id]}, nil
}

// newVolumeAuthHandler builds a handler with two operators ("op", "other") and
// a VM each, so ownership is the only variable under test.
func newVolumeAuthHandler(t *testing.T, b *volumeAuthBackend) *Handler {
	t.Helper()
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	us, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("user store: %v", err)
	}
	for _, name := range []string{"op", "other"} {
		if _, err := us.Create(models.CreateUserRequest{
			Username: name,
			Password: "Str0ng-Pass#2026",
			Role:     models.RoleOperator,
		}); err != nil {
			t.Fatalf("create operator %s: %v", name, err)
		}
	}
	return &Handler{userStore: us, compute: b}
}

func volumeRequest(h *Handler, method, path, pool, name, as, role, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-User", as)
	req.Header.Set("X-Role", role)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("pool", pool)
	rctx.URLParams.Add("name", name)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	if method == http.MethodPatch {
		h.ResizeVolume(rec, req)
	} else {
		h.MoveVolume(rec, req)
	}
	return rec
}

// TestResizeVolumeRequiresVerifiableOwnership: a volume carries no owner
// metadata, so a non-admin may only resize one that is attached to a VM they
// can already access. Anything else would let an operator grow another user's
// disk — or the base image every clone backs onto.
func TestResizeVolumeRequiresVerifiableOwnership(t *testing.T) {
	const pool, name = "webkvm-disks", "data.qcow2"
	cases := []struct {
		name        string
		user, role  string
		attachments []models.VolumeAttachment
		dependents  []string
		want        int
		wantCall    bool
	}{
		{
			name: "operator cannot resize an unattached volume",
			user: "op", role: string(models.RoleOperator),
			want: http.StatusForbidden,
		},
		{
			name: "operator cannot resize another user's disk",
			user: "op", role: string(models.RoleOperator),
			attachments: []models.VolumeAttachment{{VMID: "vm-other"}},
			want:        http.StatusForbidden,
		},
		{
			name: "operator can resize a disk attached to their own VM",
			user: "op", role: string(models.RoleOperator),
			attachments: []models.VolumeAttachment{{VMID: "vm-op"}},
			want:        http.StatusOK, wantCall: true,
		},
		{
			name: "admin can resize an unattached volume",
			user: "admin", role: string(models.RoleAdmin),
			want: http.StatusOK, wantCall: true,
		},
		{
			name: "base image with clones cannot be resized",
			user: "admin", role: string(models.RoleAdmin),
			dependents: []string{"clone-a.qcow2", "clone-b.qcow2"},
			want:       http.StatusConflict,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &volumeAuthBackend{
				pools: []models.StoragePool{
					{Name: "webkvm-disks", Purpose: compute.PoolPurposeDisk},
					{Name: "Lexar-Discos", Purpose: compute.PoolPurposeDisk},
				},
				attachments: map[string][]models.VolumeAttachment{pool + "/" + name: c.attachments},
				dependents:  map[string][]string{pool + "/" + name: c.dependents},
				owners:      map[string]string{"vm-op": "op", "vm-other": "other"},
				capacity:    1 << 30,
			}
			h := newVolumeAuthHandler(t, b)
			rec := volumeRequest(h, http.MethodPatch,
				"/api/storage/volumes/"+pool+"/"+name, pool, name, c.user, c.role,
				`{"capacity":4}`)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, c.want, rec.Body.String())
			}
			if c.wantCall != (len(b.resized) == 1) {
				t.Errorf("backend resize called = %v, want %v", len(b.resized) == 1, c.wantCall)
			}
		})
	}
}

// TestMoveVolumeRequiresVerifiableOwnership mirrors the resize rules: same
// missing check, same consequence (a disk or base image can be taken out from
// under another user).
func TestMoveVolumeRequiresVerifiableOwnership(t *testing.T) {
	const pool, name = "webkvm-disks", "data.qcow2"
	cases := []struct {
		name        string
		user, role  string
		attachments []models.VolumeAttachment
		dependents  []string
		want        int
		wantCall    bool
	}{
		{
			name: "operator cannot move an unattached volume",
			user: "op", role: string(models.RoleOperator),
			want: http.StatusForbidden,
		},
		{
			name: "operator cannot move another user's disk",
			user: "op", role: string(models.RoleOperator),
			attachments: []models.VolumeAttachment{{VMID: "vm-other"}},
			want:        http.StatusForbidden,
		},
		{
			name: "operator can move a disk attached to their own VM",
			user: "op", role: string(models.RoleOperator),
			attachments: []models.VolumeAttachment{{VMID: "vm-op"}},
			want:        http.StatusAccepted, wantCall: true,
		},
		{
			name: "admin can move an unattached volume",
			user: "admin", role: string(models.RoleAdmin),
			want: http.StatusAccepted, wantCall: true,
		},
		{
			name: "base image with clones cannot be moved",
			user: "admin", role: string(models.RoleAdmin),
			dependents: []string{"clone-a.qcow2"},
			want:       http.StatusConflict,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &volumeAuthBackend{
				pools: []models.StoragePool{
					{Name: "webkvm-disks", Purpose: compute.PoolPurposeDisk},
					{Name: "Lexar-Discos", Purpose: compute.PoolPurposeDisk},
				},
				attachments: map[string][]models.VolumeAttachment{pool + "/" + name: c.attachments},
				dependents:  map[string][]string{pool + "/" + name: c.dependents},
				owners:      map[string]string{"vm-op": "op", "vm-other": "other"},
				movedCh:     make(chan struct{}, 1),
			}
			h := newVolumeAuthHandler(t, b)
			rec := volumeRequest(h, http.MethodPost,
				"/api/storage/volumes/"+pool+"/"+name+"/move", pool, name, c.user, c.role,
				`{"pool":"Lexar-Discos"}`)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, c.want, rec.Body.String())
			}
			if !c.wantCall {
				if len(b.moved) != 0 {
					t.Errorf("rejected request still reached the backend: %v", b.moved)
				}
				return
			}
			select {
			case <-b.movedCh:
			case <-time.After(2 * time.Second):
				t.Fatal("move job never reached the backend")
			}
		})
	}
}
