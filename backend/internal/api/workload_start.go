package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

const defaultWorkloadStartTimeout = 60 * time.Second

// WorkloadStarter applies the local startup policy to both requests and cron.
//
// No lock is held while the compute backend works: one domain whose start
// hangs must not stall every other activation on the host. Quota stays
// race-free because the activations of one owner check their quota one at a
// time (the owner's gate) and an admitted activation keeps counting as
// running (inflight) until the backend answers.
type WorkloadStarter struct {
	be      compute.Backend
	users   *user.Store
	timeout time.Duration

	mu       sync.Mutex
	inflight map[string]*activation   // by workload ID
	gates    map[string]chan struct{} // by owner; one slot each
	creating map[string]int           // by name; VMs without their cloud-init yet
}

// errVMBeingCreated refuses the start of a VM that has no cloud-init yet: the
// guest would boot without its user and its network, and never look for them again.
var errVMBeingCreated = errors.New("the VM is still being created: wait until it is ready")

var (
	errVMExpired    = errors.New("extend or remove the expiry date first")
	errVMIsTemplate = errors.New("unset the template flag or clone it first")
)

// activation is one start/resume from request to backend answer.
type activation struct {
	phase atomic.Int32
	// admitted: the quota check passed, so the workload counts as running.
	// Guarded by WorkloadStarter.mu.
	admitted bool
}

// An activation leaves activationPending exactly once: either the worker
// hands it to the backend or the caller's deadline cancels it. That is what
// makes "was not started" in the timeout error a guarantee.
const (
	activationPending int32 = iota
	activationSent
	activationCancelled
)

var errActivationCancelled = errors.New("activation cancelled before reaching the compute backend")

func NewWorkloadStarter(be compute.Backend, users *user.Store) *WorkloadStarter {
	return &WorkloadStarter{
		be:       be,
		users:    users,
		timeout:  defaultWorkloadStartTimeout,
		inflight: make(map[string]*activation),
		gates:    make(map[string]chan struct{}),
	}
}

// Creating refuses to start the VM with this name until release is called.
func (s *WorkloadStarter) Creating(name string) (release func()) {
	if s == nil {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.creating == nil {
		s.creating = make(map[string]int)
	}
	s.creating[name]++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.creating[name]--; s.creating[name] <= 0 {
			delete(s.creating, name)
		}
	})
}

func (s *WorkloadStarter) Start(id string) error {
	return s.activate(id, false)
}

func (s *WorkloadStarter) Resume(id string) error {
	return s.activate(id, true)
}

// startupPolicyError preserves the conflict response for rejected starts.
type startupPolicyError struct{ error }

func (e *startupPolicyError) Unwrap() error { return e.error }

func (s *WorkloadStarter) activate(id string, resume bool) error {
	if s.be == nil {
		return fmt.Errorf("compute backend not connected")
	}
	action := "start"
	if resume {
		action = "resume"
	}

	// One activation per workload: retrying against a hung backend must not
	// pile up blocked calls.
	act := &activation{}
	s.mu.Lock()
	if _, busy := s.inflight[id]; busy {
		s.mu.Unlock()
		return &startupPolicyError{fmt.Errorf("cannot %s %q: a previous start or resume is still waiting for the compute backend", action, id)}
	}
	s.inflight[id] = act
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := s.run(ctx, act, id, resume)
		// Release before answering so an immediate retry is accepted.
		s.mu.Lock()
		delete(s.inflight, id)
		s.mu.Unlock()
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, errActivationCancelled) {
			return err
		}
	case <-ctx.Done():
		if !act.phase.CompareAndSwap(activationPending, activationCancelled) &&
			act.phase.Load() == activationSent {
			return fmt.Errorf("timed out after %s waiting to %s %q: the compute backend accepted the request but did not answer, so it may still complete", s.timeout, action, id)
		}
	}
	return fmt.Errorf("timed out after %s waiting to %s %q: the compute backend did not respond and the request was not sent", s.timeout, action, id)
}

func (s *WorkloadStarter) run(ctx context.Context, act *activation, id string, resume bool) (err error) {
	// This runs outside the HTTP recoverer: a panic here would otherwise
	// take the whole server down.
	defer func() {
		if r := recover(); r != nil {
			slog.Error("workload_activation_panic", "workload", id, "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("internal error while activating %q", id)
		}
	}()

	vm, err := s.be.GetDomain(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	creating := s.creating[vm.Name] > 0
	s.mu.Unlock()
	if creating {
		return errVMBeingCreated
	}
	if err := s.admit(ctx, act, vm, id); err != nil {
		return err
	}
	if !act.phase.CompareAndSwap(activationPending, activationSent) {
		return errActivationCancelled
	}
	if resume {
		return s.be.ResumeDomain(id)
	}
	return s.be.StartDomain(id)
}

// admit applies the template, expiry and quota policy. Only owners with a quota pay
// for the gate and the listing.
func (s *WorkloadStarter) admit(ctx context.Context, act *activation, vm models.VM, id string) error {
	if vm.Template {
		return &startupPolicyError{fmt.Errorf("cannot start %q: it is marked as a template — %w", id, errVMIsTemplate)}
	}
	if vm.ExpiresAt > 0 && time.Now().Unix() >= vm.ExpiresAt {
		return &startupPolicyError{fmt.Errorf("cannot start %q: it expired on %s — %w",
			id, time.Unix(vm.ExpiresAt, 0).UTC().Format("2006-01-02 15:04 MST"), errVMExpired)}
	}
	owner := vm.OwnerID
	if owner == "" {
		return nil
	}
	if _, limited, err := s.quotaOf(owner); err != nil || !limited {
		return err
	}

	gate := s.gate(owner)
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return errActivationCancelled
	}

	// Read the quota again: waiting for the gate can take a while.
	q, limited, err := s.quotaOf(owner)
	if err != nil || !limited {
		return err
	}
	// Collect the admitted activations BEFORE listing. One that finishes in
	// between then shows up in both, instead of in neither.
	admitted := s.admittedIDs()
	vms, err := s.be.ListDomains()
	if err != nil {
		return &startupPolicyError{err}
	}
	vms = slices.Clone(vms)
	for i := range vms {
		if admitted[vms[i].ID] {
			vms[i].State = models.VMStateRunning
		}
	}
	running := runningUsageOf(vms, owner, vm.ID)
	if err := enforceStartQuota(owner, q, running.VCPUs, running.RAMMB, vm.VCPUs, vm.RAMMB); err != nil {
		return &startupPolicyError{err}
	}
	// Disk usage includes powered-off workloads; startup adds no disk.
	if err := enforceDiskQuota(owner, q, diskUsageForDomains(vms, owner), nil); err != nil {
		return &startupPolicyError{err}
	}
	s.mu.Lock()
	act.admitted = true
	s.mu.Unlock()
	return nil
}

// quotaOf returns the owner's current quota and whether it limits startup.
func (s *WorkloadStarter) quotaOf(owner string) (models.Quota, bool, error) {
	if s.users == nil {
		return models.Quota{}, false, &startupPolicyError{fmt.Errorf("cannot verify quota for %q: user store unavailable", owner)}
	}
	u, err := s.users.Get(owner)
	if err != nil {
		return models.Quota{}, false, &startupPolicyError{fmt.Errorf("cannot verify quota for %q: %w", owner, err)}
	}
	return u.Quota, u.Role != models.RoleAdmin && u.Quota.Enabled(), nil
}

func (s *WorkloadStarter) gate(owner string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.gates[owner]
	if !ok {
		g = make(chan struct{}, 1)
		s.gates[owner] = g
	}
	return g
}

func (s *WorkloadStarter) admittedIDs() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make(map[string]bool, len(s.inflight))
	for id, act := range s.inflight {
		if act.admitted {
			ids[id] = true
		}
	}
	return ids
}
