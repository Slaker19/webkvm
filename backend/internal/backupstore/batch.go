package backupstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"

	"webkvm/internal/models"
)

// batchFailure is returned only after the config archive is complete.
// The caller can still transfer the finished files and verify them.
type batchFailure struct {
	cause error
	saved []string
}

func (b *batchFailure) Error() string { return b.cause.Error() }
func (b *batchFailure) Unwrap() error { return b.cause }
func (b *batchFailure) finish(fatal error) error {
	if fatal != nil {
		return errors.Join(fatal, b.cause)
	}
	if b.cause != nil {
		return b
	}
	return nil
}
func (b *batchFailure) record(ctx context.Context, t Target, vm models.VM, out vmBackup, err error) error {
	name := cmp.Or(vm.Name, vm.ID)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		for _, stop := range []error{ErrDiskFull, ErrTargetPathUnwritable, ErrShareDown, syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS} {
			if errors.Is(err, stop) {
				return err
			}
		}
		if down := t.shareReady(shareWaitRead); down != nil {
			return errors.Join(down, err)
		}
	} else if len(out.left) > 0 {
		err = fmt.Errorf("disks omitted: %s", strings.Join(out.left, "; "))
	} else {
		if len(out.files) > 0 {
			b.saved = append(b.saved, name)
		}
		return nil
	}
	b.cause = errors.Join(b.cause, fmt.Errorf("VM %s: %w", name, err))
	return nil
}

var errVMMissing = errors.New("not found on this server; if it was deleted, take it out of the target")

// recordMissing notes the chosen VMs that are not here. The others are copied.
func (b *batchFailure) recordMissing(t Target, scope []models.VM) {
	if t.VMFilter != "include" {
		return
	}
	for _, id := range t.VMIDs {
		if !slices.ContainsFunc(scope, func(vm models.VM) bool { return vm.ID == id }) {
			b.cause = errors.Join(b.cause, fmt.Errorf("VM %s: %w", id, errVMMissing))
		}
	}
}
