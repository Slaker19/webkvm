package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/nodes"
)

// migrationOwner is the owner account captured on the source node before a
// VM definition moves. User accounts are node-local; without this the moved
// VM keeps owner_id in its XML but nobody can log in as that owner on the
// destination.
type migrationOwner struct {
	Username string
	Record   models.User
}

// captureMigrationOwner reads the source VM owner and its local account
// before the domain is undefined on the source. Best-effort: a failure must
// never block the migration itself.
func (h *Handler) captureMigrationOwner(ctx context.Context, src nodes.Node, vmID string) *migrationOwner {
	backend, err := h.backendForMigrationSource(ctx, src)
	if err != nil {
		slog.Warn("vm_owner_capture_skipped", "vm_id", vmID, "node", src.Name, "err", err)
		return nil
	}
	meta, err := backend.GetVMMeta(vmID)
	if err != nil {
		slog.Warn("vm_owner_capture_skipped", "vm_id", vmID, "node", src.Name, "err", err)
		return nil
	}
	owner := strings.TrimSpace(meta.OwnerID)
	if owner == "" {
		return nil
	}

	var rec *models.User
	if src.IsLocal() {
		if h.userStore != nil {
			rec, err = h.userStore.Get(owner)
		} else {
			err = errors.New("local user store unavailable")
		}
	} else {
		snap, rerr := h.pullRemoteNodeUsers(ctx, src)
		if rerr != nil {
			err = rerr
		} else {
			for i := range snap.Records {
				u := snap.Records[i]
				if u.Username == owner && !u.Deleted {
					cp := u
					rec = &cp
					break
				}
			}
			if rec == nil {
				err = fmt.Errorf("owner account %q not found on %s", owner, src.Name)
			}
		}
	}
	if err != nil || rec == nil {
		slog.Warn("vm_owner_sync_source_missing", "vm_id", vmID, "owner", owner, "node", src.Name, "err", err)
		return nil
	}
	return &migrationOwner{Username: owner, Record: *rec}
}

func (h *Handler) backendForMigrationSource(ctx context.Context, src nodes.Node) (compute.Backend, error) {
	if src.IsLocal() || (h.isRemote() && h.remote.node.ID == src.ID) {
		if h.compute == nil {
			return nil, errors.New("compute backend unavailable")
		}
		return h.compute, nil
	}
	if h.libvirtPool == nil {
		return nil, errors.New("libvirt pool unavailable")
	}
	conn, err := h.libvirtPool.Connector(ctx, src)
	if err != nil {
		return nil, err
	}
	return compute.NewKVMBackend(conn), nil
}

// restoreMigrationOwner ensures the owner account exists on the destination
// without overwriting local accounts, then refreshes the destination's local
// volume ownership registry from the moved VM metadata.
func (h *Handler) restoreMigrationOwner(ctx context.Context, dst nodes.Node, carried *migrationOwner) error {
	if carried == nil {
		return nil
	}
	if dst.IsLocal() {
		if h.userStore == nil {
			return errors.New("local user store unavailable")
		}
		if _, err := h.userStore.Import(carried.Record); err != nil {
			return fmt.Errorf("import local user %q: %w", carried.Username, err)
		}
		if h.compute != nil {
			go h.migrateVolumeOwnership()
		}
		h.scheduleClusterUserSync()
		return nil
	}
	payload, err := json.Marshal(carried.Record)
	if err != nil {
		return err
	}
	snap, err := h.pullRemoteNodeUsers(ctx, dst)
	if err != nil {
		return err
	}
	auth, err := h.readRemoteNodeAuth(ctx, dst, snap)
	if err != nil {
		return err
	}
	if _, err := h.postRemoteNodeAPI(ctx, dst, auth, "/api/users/import", payload); err != nil {
		return fmt.Errorf("import user %q on %s: %w", carried.Username, dst.Name, err)
	}
	return nil
}
