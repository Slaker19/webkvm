package incus

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	incusclient "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/models"
)

const ownEventGrace = 5 * time.Second

// InstanceAuditEvent describes an external Incus instance change.
type InstanceAuditEvent struct {
	At                          time.Time
	Action, Project, Name, Type string
}

// WithInstanceAudit enables lifecycle audit collection on the local backend.
func WithInstanceAudit(sink func(InstanceAuditEvent)) IncusBackendOption {
	return func(b *IncusBackend) {
		b.instanceAudit = &instanceAudit{sink: sink}
	}
}

// WithInstanceState reports every state change of an instance, also the ones
// from inside it or from another client. An empty state means that it is gone.
// It needs WithInstanceAudit, whose connection it shares.
func WithInstanceState(state func(name string, state models.VMState)) IncusBackendOption {
	return func(b *IncusBackend) { b.instanceAudit.state = state }
}

// instanceStates are the lifecycle events that change the state.
var instanceStates = map[string]models.VMState{
	api.EventLifecycleInstanceStarted:   models.VMStateRunning,
	api.EventLifecycleInstanceRestarted: models.VMStateRunning,
	api.EventLifecycleInstanceResumed:   models.VMStateRunning,
	api.EventLifecycleInstanceStopped:   models.VMStateShutoff,
	api.EventLifecycleInstanceShutdown:  models.VMStateShutoff,
	api.EventLifecycleInstancePaused:    models.VMStatePaused,
	api.EventLifecycleInstanceDeleted:   "",
}

type instanceKey struct{ project, name string }

type mutationKey struct {
	instanceKey
	action string
}

type ownMutation struct {
	started time.Time
	expires time.Time
}

type instanceAudit struct {
	sink  func(InstanceAuditEvent)
	state func(name string, state models.VMState)
	mu    sync.Mutex
	own   map[mutationKey][]*ownMutation
}

// trackInstanceMutation returns a function to call when the request finishes.
// Register before sending the request because the event can arrive before its
// operation completes. Consume one occurrence per mutation.
func (b *IncusBackend) trackInstanceMutation(name, action string) func(accepted bool) {
	a := b.instanceAudit
	if a == nil || name == "" {
		return func(bool) {}
	}

	key := mutationKey{instanceKey{api.ProjectDefaultName, name}, action}
	now := time.Now()
	mutation := &ownMutation{started: now}
	a.mu.Lock()
	if a.own == nil {
		a.own = make(map[mutationKey][]*ownMutation)
	}
	for pendingKey, mutations := range a.own {
		keep := mutations[:0]
		for _, m := range mutations {
			if m.expires.IsZero() || now.Before(m.expires.Add(ownEventGrace)) {
				keep = append(keep, m)
			}
		}
		clear(mutations[len(keep):])
		if len(keep) == 0 {
			delete(a.own, pendingKey)
		} else {
			a.own[pendingKey] = keep
		}
	}
	a.own[key] = append(a.own[key], mutation)
	a.mu.Unlock()

	return func(accepted bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if accepted {
			mutation.expires = time.Now().Add(ownEventGrace)
			return
		}
		for i, m := range a.own[key] {
			if m == mutation {
				a.removeMutation(key, i)
				break
			}
		}
	}
}

func (a *instanceAudit) removeMutation(key mutationKey, i int) {
	mutations := a.own[key]
	if len(mutations) == 1 {
		delete(a.own, key)
		return
	}
	copy(mutations[i:], mutations[i+1:])
	mutations[len(mutations)-1] = nil
	a.own[key] = mutations[:len(mutations)-1]
}

func (a *instanceAudit) consumeOwnMutation(key mutationKey, at time.Time, requestor *api.EventLifecycleRequestor) bool {
	// Network clients cannot be a request sent via this backend's Unix socket.
	if requestor != nil && requestor.Protocol != "" && requestor.Protocol != "unix" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, m := range a.own[key] {
		if !at.Before(m.started) && (m.expires.IsZero() || at.Before(m.expires)) {
			a.removeMutation(key, i)
			return true
		}
	}
	return false
}

func (b *IncusBackend) updateInstance(id string, put api.InstancePut, etag string, wait func(incusclient.Operation) error) error {
	finish := b.trackInstanceMutation(id, api.EventLifecycleInstanceUpdated)
	op, err := b.client.UpdateInstance(id, put, etag)
	defer finish(err == nil)
	if err != nil {
		return mapRequestErr(err)
	}
	return mapRequestErr(wait(op))
}

// RunInstanceAudit watches the local Incus socket until ctx is cancelled.
func (b *IncusBackend) RunInstanceAudit(ctx context.Context) {
	if b.instanceAudit == nil || b.socketPath == "" {
		return
	}
	types := make(map[instanceKey]string)
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := b.watchInstanceAudit(ctx, types)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= 30*time.Second {
			backoff = time.Second
		}
		slog.Warn("incus_audit_disconnected", "err", err, "retry_in", backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (b *IncusBackend) watchInstanceAudit(ctx context.Context, types map[instanceKey]string) error {
	dialer := websocket.Dialer{
		HandshakeTimeout: 5 * time.Second,
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", b.socketPath)
		},
	}
	//nolint:bodyclose // on success the response body is the upgraded WebSocket; conn.Close() closes it
	conn, resp, err := dialer.DialContext(ctx, "ws://localhost/1.0/events?all-projects=true&type=lifecycle", nil)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	conn.SetReadLimit(1 << 20)
	resetDeadline := func() { _ = conn.SetReadDeadline(time.Now().Add(30 * time.Second)) }
	ping := conn.PingHandler()
	conn.SetPingHandler(func(data string) error {
		resetDeadline()
		return ping(data)
	})
	resetDeadline()

	// Subscribe before reading inventory so concurrent lifecycle changes are
	// queued on the socket. Read sequentially to preserve create/rename/delete order.
	client, err := incusclient.ConnectIncusUnixWithContext(ctx, b.socketPath, &incusclient.ConnectionArgs{
		SkipGetServer: true,
		HTTPClient:    &http.Client{Timeout: 5 * time.Second},
	})
	if err != nil {
		return err
	}
	defer client.Disconnect()
	instances, err := client.GetInstancesAllProjects(api.InstanceTypeAny)
	if err != nil {
		slog.Warn("incus_audit_inventory_failed", "err", err)
	} else {
		// Keep prior types across reconnects for deletes queued during inventory.
		for _, inst := range instances {
			if kind := auditInstanceType(inst.Type); kind != "" {
				types[instanceKey{auditProject(inst.Project), inst.Name}] = kind
			}
		}
	}
	for {
		var event api.Event
		if err := conn.ReadJSON(&event); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		resetDeadline()
		b.instanceAudit.handle(event, types)
	}
}

func (a *instanceAudit) handle(event api.Event, types map[instanceKey]string) {
	if event.Type != api.EventTypeLifecycle {
		return
	}
	var lifecycle api.EventLifecycle
	if json.Unmarshal(event.Metadata, &lifecycle) != nil {
		return
	}
	state, stateChanged := instanceStates[lifecycle.Action]
	switch lifecycle.Action {
	case api.EventLifecycleInstanceCreated, api.EventLifecycleInstanceUpdated, api.EventLifecycleInstanceDeleted, api.EventLifecycleInstanceRenamed:
	default:
		if !stateChanged {
			return
		}
	}
	source, err := url.Parse(lifecycle.Source)
	if err != nil {
		return
	}
	if lifecycle.Name == "" {
		if prefix, ok := strings.CutPrefix(source.Path, "/1.0/instances/"); ok {
			lifecycle.Name = prefix
		} else {
			lifecycle.Name, _ = strings.CutPrefix(source.Path, "/1.0/containers/")
		}
	}
	if lifecycle.Name == "" || strings.Contains(lifecycle.Name, "/") {
		return
	}
	project := lifecycle.Project
	if project == "" {
		project = event.Project
	}
	if project == "" {
		project = source.Query().Get("project")
	}
	key := instanceKey{auditProject(project), lifecycle.Name}
	if stateChanged && a.state != nil && key.project == api.ProjectDefaultName {
		a.state(key.name, state)
	}
	if stateChanged && lifecycle.Action != api.EventLifecycleInstanceDeleted {
		return
	}
	reportedType, _ := lifecycle.Context["type"].(string)
	kind := auditInstanceType(reportedType)
	if kind == "" {
		kind = types[key]
	}
	switch lifecycle.Action {
	case api.EventLifecycleInstanceRenamed:
		if oldName, ok := lifecycle.Context["old_name"].(string); ok {
			old := instanceKey{key.project, oldName}
			if kind == "" {
				kind = types[old]
			}
			delete(types, old)
		}
		if kind != "" {
			types[key] = kind
		}
		return
	case api.EventLifecycleInstanceDeleted:
		delete(types, key)
	default:
		if kind != "" {
			types[key] = kind
		}
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}
	if a.consumeOwnMutation(mutationKey{key, lifecycle.Action}, event.Timestamp, lifecycle.Requestor) {
		return
	}
	if kind == "" {
		kind = "unknown"
	}
	a.sink(InstanceAuditEvent{
		At: event.Timestamp, Action: lifecycle.Action, Project: key.project, Name: key.name, Type: kind,
	})
}

func auditProject(project string) string {
	if project == "" {
		return api.ProjectDefaultName
	}
	return project
}

func auditInstanceType(kind string) string {
	switch kind {
	case string(api.InstanceTypeContainer):
		return "container"
	case string(api.InstanceTypeVM), "vm":
		return "vm"
	default:
		return ""
	}
}
