package incus

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lxc/incus/v7/shared/api"

	"webkvm/internal/models"
)

func lifecycleEvent(t *testing.T, at time.Time, action, source string, details map[string]any, requestor *api.EventLifecycleRequestor) api.Event {
	t.Helper()
	metadata, err := json.Marshal(api.EventLifecycle{Action: action, Source: source, Context: details, Requestor: requestor})
	if err != nil {
		t.Fatal(err)
	}
	return api.Event{Type: api.EventTypeLifecycle, Timestamp: at, Metadata: metadata}
}

func TestInstanceAuditRecordsExternalChanges(t *testing.T) {
	var got []InstanceAuditEvent
	b := newIncusBackend(nil, "", WithInstanceAudit(func(e InstanceAuditEvent) { got = append(got, e) }))
	create := api.EventLifecycleInstanceCreated
	update := api.EventLifecycleInstanceUpdated
	remove := api.EventLifecycleInstanceDeleted
	before := time.Now()
	finishCreate := b.trackInstanceMutation("ct", create)
	finishUpdate := b.trackInstanceMutation("ct", update)
	finishDelete := b.trackInstanceMutation("ct", remove)
	at := time.Now()
	finishFailed := b.trackInstanceMutation("other", update)
	finishFailed(false)
	finishExpired := b.trackInstanceMutation("late", update)
	finishExpired(true)
	late := time.Now().Add(2 * ownEventGrace)
	unix := &api.EventLifecycleRequestor{Protocol: "unix"}
	tls := &api.EventLifecycleRequestor{Protocol: "tls"}

	events := make(chan api.Event, 12)
	events <- lifecycleEvent(t, at, create, "/1.0/instances/ct?project=tools", map[string]any{"type": "virtual-machine"}, unix)
	events <- lifecycleEvent(t, before, update, "/1.0/instances/ct", nil, unix)
	events <- lifecycleEvent(t, at, create, "/1.0/instances/ct", map[string]any{"type": "container"}, unix)
	events <- lifecycleEvent(t, at, update, "/1.0/instances/ct", nil, tls)
	events <- lifecycleEvent(t, at, update, "/1.0/instances/ct", nil, unix)
	events <- lifecycleEvent(t, at, update, "/1.0/instances/ct", nil, unix)
	events <- lifecycleEvent(t, at, remove, "/1.0/instances/ct", nil, unix)
	events <- lifecycleEvent(t, at, api.EventLifecycleInstanceRenamed, "/1.0/instances/ct-renamed?project=tools", map[string]any{"old_name": "ct"}, nil)
	events <- lifecycleEvent(t, at, remove, "/1.0/instances/ct-renamed?project=tools", nil, nil)
	events <- lifecycleEvent(t, at, update, "/1.0/instances/other", nil, unix)
	events <- lifecycleEvent(t, late, update, "/1.0/instances/late", nil, unix)
	events <- lifecycleEvent(t, at, api.EventLifecycleInstanceStarted, "/1.0/instances/other", nil, unix)
	close(events)

	types := map[instanceKey]string{
		{"default", "ct"}:    "container",
		{"default", "other"}: "vm",
		{"default", "late"}:  "vm",
	}
	finishCreate(true)
	finishUpdate(true)
	finishDelete(true)
	for event := range events {
		b.instanceAudit.handle(event, types)
	}
	want := []InstanceAuditEvent{
		{at, create, "tools", "ct", "vm"},
		{before, update, "default", "ct", "container"},
		{at, update, "default", "ct", "container"},
		{at, update, "default", "ct", "container"},
		{at, remove, "tools", "ct-renamed", "vm"},
		{at, update, "default", "other", "vm"},
		{late, update, "default", "late", "vm"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audit entries = %+v, want %+v", got, want)
	}
}

func TestInstanceAuditReconnectsAndReadsDeleteTypeFromInventory(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "incus.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/1.0/instances", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("all-projects") != "true" {
			t.Error("inventory must include all projects")
		}
		fmt.Fprint(w, `{"type":"sync","metadata":[{"name":"existing","project":"tools","type":"virtual-machine"}]}`)
	})

	at := time.Now().UTC()
	event := lifecycleEvent(t, at, api.EventLifecycleInstanceDeleted, "/1.0/instances/existing?project=tools", nil, nil)
	connections := make(chan struct{}, 2)
	mux.HandleFunc("/1.0/events", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("all-projects") != "true" || r.URL.Query().Get("type") != "lifecycle" {
			t.Error("expected an all-projects lifecycle subscription")
		}
		upgrader := websocket.Upgrader{}
		socket, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer socket.Close()
		if len(connections) == 1 {
			if err := socket.WriteJSON(event); err != nil {
				t.Errorf("send delete: %v", err)
			}
			_, _, _ = socket.ReadMessage()
		} else {
			connections <- struct{}{}
		}
	})
	server := &http.Server{Handler: mux}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })

	sink := make(chan InstanceAuditEvent, 1)
	b := newIncusBackend(nil, socket, WithInstanceAudit(func(e InstanceAuditEvent) { sink <- e }))
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.RunInstanceAudit(ctx)
	}()
	select {
	case got := <-sink:
		want := InstanceAuditEvent{at, api.EventLifecycleInstanceDeleted, "tools", "existing", "vm"}
		if got != want {
			t.Errorf("audit event = %+v, want %+v", got, want)
		}
	case <-ctx.Done():
		t.Fatal("no delete after reconnect")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("audit listener did not stop on cancellation")
	}
}

func TestInstanceStateReportsEveryChange(t *testing.T) {
	var got, audited []string
	b := newIncusBackend(nil, "",
		WithInstanceAudit(func(e InstanceAuditEvent) { audited = append(audited, e.Action) }),
		WithInstanceState(func(name string, state models.VMState) { got = append(got, name+"="+string(state)) }))
	// The changes that WebKVM makes count too: the audit leaves them out.
	b.trackInstanceMutation("ct", api.EventLifecycleInstanceDeleted)(true)
	for _, e := range []struct{ action, source string }{
		{api.EventLifecycleInstanceStarted, "/1.0/instances/ct"},
		{api.EventLifecycleInstanceExec, "/1.0/instances/ct"},
		{api.EventLifecycleInstanceStopped, "/1.0/instances/ct?project=tools"},
		{api.EventLifecycleInstancePaused, "/1.0/instances/ct"},
		{api.EventLifecycleInstanceShutdown, "/1.0/instances/ct"},
		{api.EventLifecycleInstanceDeleted, "/1.0/instances/ct"},
	} {
		b.instanceAudit.handle(lifecycleEvent(t, time.Now(), e.action, e.source, nil, nil), map[instanceKey]string{})
	}
	if want := []string{"ct=running", "ct=paused", "ct=shutoff", "ct="}; !reflect.DeepEqual(got, want) {
		t.Errorf("states = %v, want %v", got, want)
	}
	if len(audited) != 0 {
		t.Errorf("audited: %v", audited)
	}
}
