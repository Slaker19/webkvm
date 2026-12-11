package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/user"
	"webkvm/internal/volumes"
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
	vms         []models.VM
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

func (b *volumeAuthBackend) ListDomains() ([]models.VM, error) { return b.vms, nil }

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
	return models.VMMeta{OwnerID: b.owners[id], Groups: []string{"team"}}, nil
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
				vms: []models.VM{{ID: "vm-op", OwnerID: "op", Disks: []models.DiskInfo{
					{Pool: pool, Source: "/disks/" + name, SizeGB: 1},
				}}},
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

func TestResizeVolumeEnforcesAccountingOwnerQuota(t *testing.T) {
	const pool, name = "webkvm-disks", "data.qcow2"
	global := models.Quota{MaxDiskGB: 3}
	perPool := models.Quota{PoolQuotas: map[string]int{pool: 3}}

	for _, tc := range []struct {
		name, registeredOwner   string
		attached                bool
		ownerQuota, callerQuota models.Quota
		want                    int
	}{
		{"standalone global cap", "other", false, global, models.Quota{}, http.StatusConflict},
		{"standalone pool cap", "other", false, perPool, models.Quota{}, http.StatusConflict},
		{"attached unregistered pool cap", "", true, perPool, models.Quota{}, http.StatusConflict},
		{"attached registry owner differs", "op", true, global, models.Quota{}, http.StatusConflict},
		{"caller cap does not apply", "other", false, models.Quota{}, global, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &volumeAuthBackend{capacity: 2 << 30}
			if tc.attached {
				b.attachments = map[string][]models.VolumeAttachment{pool + "/" + name: {{VMID: "vm-other"}}}
				b.owners = map[string]string{"vm-other": "other"}
				b.vms = []models.VM{{ID: "vm-other", OwnerID: "other", Disks: []models.DiskInfo{
					{Pool: pool, Source: "/disks/" + name, SizeGB: 2},
				}}}
			}
			h := newVolumeAuthHandler(t, b)
			for account, quota := range map[string]models.Quota{"op": tc.callerQuota, "other": tc.ownerQuota} {
				groups := []string{"team"}
				if _, err := h.userStore.Update(account, models.UpdateUserRequest{Quota: &quota, AllowedGroups: &groups}); err != nil {
					t.Fatal(err)
				}
			}
			entries := map[string]volumes.Owner{}
			if tc.registeredOwner != "" {
				entries[pool+"/"+name] = volumes.Owner{Owner: tc.registeredOwner, Groups: []string{"team"}, Capacity: b.capacity}
			}
			h.volumeOwners = volumeStore(t, entries)
			rec := volumeRequest(h, http.MethodPatch, "/", pool, name, "op", models.RoleOperator, `{"capacity":4}`)
			if rec.Code != tc.want || (len(b.resized) == 1) != (tc.want == http.StatusOK) {
				t.Fatalf("status=%d, want %d; resize calls=%v; body=%s", rec.Code, tc.want, b.resized, rec.Body.String())
			}
			if entry, ok := h.volumeOwners.Get(pool, name); ok {
				wantCapacity := b.capacity
				if tc.want == http.StatusOK {
					wantCapacity = 4 << 30
				}
				if entry.Owner != tc.registeredOwner || entry.Capacity != wantCapacity {
					t.Fatalf("unexpected ownership record after resize: %+v", entry)
				}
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

// Media moves use the same source ACL as disk moves, including when the
// source is in a legacy mixed-purpose pool or has a boot media filename.
// waitVolumeOwnership blocks until the async move/copy job has persisted the
// destination record (and, for a move, removed the source one). The store
// writes under its lock, so observing both means the file write that
// t.TempDir cleans up has already finished.
func waitVolumeOwnership(t *testing.T, st *volumes.Store, destPool, name, srcPool string, copy bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, atDest := st.Get(destPool, name)
		_, atSrc := st.Get(srcPool, name)
		if atDest && (copy || !atSrc) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("async move job did not persist ownership (dest=%v source=%v)", atDest, atSrc)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestMoveVolumeMediaSourceAccess(t *testing.T) {
	const src, dest = "source", "destination"
	users := newVolumeAuthHandler(t, nil).userStore
	for _, tc := range []struct {
		name, volume, purpose, owner string
		copy                         bool
		want                         int
	}{
		{"foreign disk", "disk.qcow2", "disk,iso", "other", true, http.StatusForbidden},
		{"foreign raw image", "boot.img", "disk,iso", "other", false, http.StatusForbidden},
		{"unassigned ISO", "boot.iso", "iso", "", true, http.StatusForbidden},
		{"owned ISO", "boot.iso", "iso", "op", true, http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &volumeAuthBackend{
				pools: []models.StoragePool{
					{Name: src, Purpose: tc.purpose},
					{Name: dest, Purpose: compute.PoolPurposeISO},
				},
				movedCh: make(chan struct{}, 1),
			}
			entries := map[string]volumes.Owner{}
			if tc.owner != "" {
				entries[src+"/"+tc.volume] = volumes.Owner{Owner: tc.owner}
			}
			owners := volumeStore(t, entries)
			handler := &Handler{userStore: users, compute: b, volumeOwners: owners}
			body := `{"pool":"destination","kind":"iso","copy":` + strconv.FormatBool(tc.copy) + `}`
			rec := volumeRequest(handler, http.MethodPost,
				"/api/storage/volumes/"+src+"/"+tc.volume+"/move", src, tc.volume,
				"op", string(models.RoleOperator), body)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusAccepted {
				select {
				case <-b.movedCh:
				case <-time.After(2 * time.Second):
					t.Fatal("authorized move job never reached the backend")
				}
				// The job goroutine records ownership after the backend
				// returns, inside this subtest's temp dir. Waiting for the
				// record keeps t.TempDir cleanup from racing that write.
				waitVolumeOwnership(t, owners, dest, tc.volume, src, tc.copy)
			} else {
				select {
				case <-b.movedCh:
					t.Fatal("denied move reached the backend")
				default:
				}
			}
		})
	}
}
