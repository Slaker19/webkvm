package libvirt

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"libvirt.org/go/libvirt"
	"webkvm/internal/events"
	"webkvm/internal/safego"
)

// StartEventLoop broadcasts to the hub the changes of state of the VMs until ctx
// ends or stop is called. libvirt tells them to each connection that asks for
// them, so it has to be asked again after every reconnection. What changed in
// between, or everything if libvirt does not tell, is found by comparing the
// list of the VMs with the last one.
func (c *Connector) StartEventLoop(ctx context.Context, hub *events.Hub, pollInterval time.Duration) (stop func()) {
	if pollInterval <= 0 {
		pollInterval = 4 * time.Second
	}
	ctx, stop = context.WithCancel(ctx)
	w := &stateWatch{c: c, hub: hub, last: make(map[string]string)}
	go func() {
		defer safego.Recover("libvirt_events")
		defer w.unregister()
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			w.check()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return stop
}

type stateWatch struct {
	c   *Connector
	hub *events.Hub

	conn     *libvirt.Connect // the one that was asked for events
	callback int
	native   bool // and it does tell them
	behind   bool // something may have changed without being told
	polls    safego.Group[struct{}]

	mu   sync.Mutex
	last map[string]string // vm uuid -> state
}

// pollWait is how long the list of the VMs is waited for.
const pollWait = 30 * time.Second

func (w *stateWatch) check() {
	if err := w.c.ensureConnected(); err != nil {
		return
	}
	if conn := w.c.Get(); conn != nil && conn != w.conn {
		w.unregister()
		id, err := conn.DomainEventLifecycleRegister(nil, w.event)
		if err != nil {
			slog.Warn("event_loop_libvirt_register_failed_polling", "err", err)
		} else {
			slog.Info("event_loop_active", "callback_id", id)
		}
		w.conn, w.callback, w.native, w.behind = conn, id, err == nil, true
	}
	if w.native && !w.behind {
		return
	}
	if _, err := w.polls.Ask("", pollWait, func() (struct{}, error) { return struct{}{}, w.poll() }); err == nil {
		w.behind = false
	}
}

// unregister does not wait: the connection may be one that no longer answers.
func (w *stateWatch) unregister() {
	if !w.native {
		return
	}
	w.native = false
	conn, id := w.conn, w.callback
	go func() {
		defer safego.Recover("libvirt_events_unregister")
		_ = conn.DomainEventDeregister(id)
	}()
}

func (w *stateWatch) event(_ *libvirt.Connect, d *libvirt.Domain, event *libvirt.DomainEventLifecycle) {
	if d == nil || event == nil {
		return
	}
	name, _ := d.GetName()
	uuid, _ := d.GetUUIDString()
	state := stateToString(event.Event)
	w.mu.Lock()
	w.last[uuid] = state
	w.mu.Unlock()
	w.tell(uuid, name, state)
}

func (w *stateWatch) tell(uuid, name, state string) {
	w.hub.Broadcast(events.Event{
		Type:      "vm.state",
		VmID:      uuid,
		State:     state,
		Name:      name,
		Timestamp: time.Now().Unix(),
	})
}

func (w *stateWatch) poll() error {
	conn := w.c.Get()
	if conn == nil {
		return errNoConnection
	}
	doms, err := conn.ListAllDomains(libvirt.CONNECT_LIST_DOMAINS_ACTIVE | libvirt.CONNECT_LIST_DOMAINS_INACTIVE)
	if err != nil {
		return err
	}
	current := make(map[string]bool, len(doms))
	for i := range doms {
		dom := &doms[i]
		uuid, _ := dom.GetUUIDString()
		name, _ := dom.GetName()
		state, _, err := dom.GetState()
		_ = dom.Free()
		current[uuid] = true
		if err != nil {
			continue
		}
		s := stateToStringFromState(state)
		w.mu.Lock()
		prev, ok := w.last[uuid]
		w.last[uuid] = s
		w.mu.Unlock()
		if !ok || prev != s {
			w.tell(uuid, name, s)
		}
	}
	var gone []string
	w.mu.Lock()
	for uuid := range w.last {
		if !current[uuid] {
			delete(w.last, uuid)
			gone = append(gone, uuid)
		}
	}
	w.mu.Unlock()
	for _, uuid := range gone {
		w.hub.Broadcast(events.Event{Type: "vm.removed", VmID: uuid, Timestamp: time.Now().Unix()})
	}
	return nil
}

// stateToString maps a libvirt DomainEventType to the canonical state
// string the frontend uses ("running" | "shutoff" | "paused" | "crashed").
func stateToString(t libvirt.DomainEventType) string {
	switch t {
	case libvirt.DOMAIN_EVENT_STARTED:
		return "running"
	case libvirt.DOMAIN_EVENT_STOPPED, libvirt.DOMAIN_EVENT_SHUTDOWN:
		return "shutoff"
	case libvirt.DOMAIN_EVENT_SUSPENDED, libvirt.DOMAIN_EVENT_PMSUSPENDED:
		return "paused"
	case libvirt.DOMAIN_EVENT_RESUMED:
		return "running"
	default:
		return "unknown"
	}
}

func stateToStringFromState(s libvirt.DomainState) string {
	switch s {
	case libvirt.DOMAIN_RUNNING, libvirt.DOMAIN_BLOCKED:
		return "running"
	case libvirt.DOMAIN_SHUTOFF, libvirt.DOMAIN_SHUTDOWN:
		return "shutoff"
	case libvirt.DOMAIN_PAUSED:
		return "paused"
	case libvirt.DOMAIN_CRASHED:
		return "crashed"
	default:
		return "unknown"
	}
}
