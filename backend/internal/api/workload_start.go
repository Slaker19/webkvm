package api

import (
	"fmt"
	"sync"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

// WorkloadStarter applies the local startup policy to both requests and cron.
type WorkloadStarter struct {
	mu    sync.Mutex
	be    compute.Backend
	users *user.Store
}

func NewWorkloadStarter(be compute.Backend, users *user.Store) *WorkloadStarter {
	return &WorkloadStarter{be: be, users: users}
}

func (s *WorkloadStarter) Start(id string) error {
	return s.activate(id, false)
}

func (s *WorkloadStarter) Resume(id string) error {
	return s.activate(id, true)
}

// startupPolicyError preserves the conflict response for rejected starts.
type startupPolicyError struct{ error }

func (s *WorkloadStarter) activate(id string, resume bool) error {
	// Cron may start multiple workloads at once. Hold the lock until the
	// backend returns so the next activation sees the updated running usage.
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.be == nil {
		return fmt.Errorf("compute backend not connected")
	}
	vm, err := s.be.GetDomain(id)
	if err != nil {
		return err
	}
	if err := s.checkPolicy(vm, id); err != nil {
		return &startupPolicyError{err}
	}
	if resume {
		return s.be.ResumeDomain(id)
	}
	return s.be.StartDomain(id)
}

func (s *WorkloadStarter) checkPolicy(vm models.VM, id string) error {
	if vm.Template {
		return fmt.Errorf("cannot start %q: it is marked as a template — unset the template flag or clone it first", id)
	}
	owner := vm.OwnerID
	if owner == "" {
		return nil
	}
	if s.users == nil {
		return fmt.Errorf("cannot verify quota for %q: user store unavailable", owner)
	}
	u, err := s.users.Get(owner)
	if err != nil {
		return fmt.Errorf("cannot verify quota for %q: %w", owner, err)
	}
	q := u.Quota
	if u.Role == models.RoleAdmin || !q.Enabled() {
		return nil
	}
	vms, err := s.be.ListDomains()
	if err != nil {
		return err
	}
	running := runningUsageOf(vms, owner, vm.ID)
	if err := enforceStartQuota(owner, q, running.VCPUs, running.RAMMB, vm.VCPUs, vm.RAMMB); err != nil {
		return err
	}
	// Disk usage includes powered-off workloads; startup adds no disk.
	return enforceDiskQuota(owner, q, diskUsageForDomains(vms, owner), nil)
}
