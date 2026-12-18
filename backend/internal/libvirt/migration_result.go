package libvirt

import (
	"context"
	"errors"
	"fmt"
	"libvirt.org/go/libvirt"
	"webkvm/internal/nodes"
)

// MigrationAttemptError is only returned after libvirt received a migration
// request. Preflight errors must never be treated as a lost acknowledgement.
type MigrationAttemptError struct {
	UUID  string
	Cause error
}

func (e *MigrationAttemptError) Error() string { return e.Cause.Error() }
func (e *MigrationAttemptError) Unwrap() error { return e.Cause }

var ErrMigrationUncertain = errors.New("migration location unknown")

// ResidualDefinitionError describes observations only. Never undefine either domain.
type ResidualDefinitionError struct{ RunningNode, ResidualNode string }

func (e *ResidualDefinitionError) Error() string {
	return fmt.Sprintf("migration location unknown: running on %s, shutoff definition on %s", e.RunningNode, e.ResidualNode)
}
func (e *ResidualDefinitionError) Unwrap() error { return ErrMigrationUncertain }

type stoppedDefinition struct{ node string }

func (e stoppedDefinition) Error() string { return "shutoff definition on " + e.node }

// A missing definition is authoritative only on a reachable node. An incoming
// transient domain is not evidence that the handover committed.
func (p *Pool) migrationPresence(ctx context.Context, n nodes.Node, uuid string, live bool) (bool, error) {
	c, err := p.Connector(ctx, n)
	if err != nil {
		return false, err
	}
	conn := c.Get()
	if conn == nil {
		return false, ErrNodeUnreachable
	}
	dom, err := conn.LookupDomainByUUIDString(uuid)
	if err != nil {
		if isNoDomainErr(err) {
			return false, nil
		}
		return false, err
	}
	defer dom.Free()
	persistent, err := dom.IsPersistent()
	if err != nil {
		return false, err
	}
	state, _, err := dom.GetState()
	if err != nil {
		return false, err
	}
	if persistent && live && state == libvirt.DOMAIN_SHUTOFF {
		return false, stoppedDefinition{n.Name}
	}
	if !persistent || (live && state != libvirt.DOMAIN_RUNNING) || (!live && state != libvirt.DOMAIN_SHUTOFF) {
		return false, fmt.Errorf("unstable domain on %s", n.Name)
	}
	return true, nil
}

func (p *Pool) MigrationAtDestination(ctx context.Context, src, dst nodes.Node, uuid string, live bool) (bool, error) {
	from, e := p.migrationPresence(ctx, src, uuid, live)
	var stopped stoppedDefinition
	if e != nil && !errors.As(e, &stopped) {
		return false, errors.Join(ErrMigrationUncertain, e)
	}
	to, other := p.migrationPresence(ctx, dst, uuid, live)
	if to && errors.As(e, &stopped) {
		return false, &ResidualDefinitionError{dst.Name, src.Name}
	}
	if from && errors.As(other, &stopped) {
		return false, &ResidualDefinitionError{src.Name, dst.Name}
	}
	e = errors.Join(e, other)
	if e != nil {
		return false, errors.Join(ErrMigrationUncertain, e)
	}
	if from == to {
		return false, ErrMigrationUncertain
	}
	return to, nil
}
