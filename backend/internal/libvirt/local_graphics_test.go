package libvirt

import (
	"errors"
	"testing"
)

func TestParseLocalGraphicsXML(t *testing.T) {
	const running = `<domain type="kvm" id="7"><devices>`
	const end = `</devices></domain>`
	const vnc = `<graphics type='vnc' port='5907' autoport='yes' listen='127.0.0.1'/>`
	const spice = `<graphics type='spice' port='6000'><listen type='address' address='192.0.2.5'/></graphics>`
	for _, want := range []GraphicsInfo{
		{Type: "vnc", Port: 5907, Host: "127.0.0.1"},
		{Type: "spice", Port: 6000, Host: "192.0.2.5"},
	} {
		got, err := parseLocalGraphicsXML(running+spice+vnc+end, want.Type)
		if err != nil || got != want {
			t.Errorf("%s: got %+v, %v; want %+v", want.Type, got, err, want)
		}
	}

	for _, tc := range []struct{ name, xml string }{
		{"inactive fixed port", `<domain type="kvm"><devices>` + vnc + end},
		{"unassigned", running + `<graphics type="vnc" port="-1" autoport="yes"/>` + end},
		{"missing port", running + `<graphics type="vnc" websocket="5700"/>` + end},
		{"invalid port", running + `<graphics type="vnc" port="abc"/>` + end},
		{"zero port", running + `<graphics type="vnc" port="0"/>` + end},
		{"out of range", running + `<graphics type="vnc" port="65536"/>` + end},
		{"socket", running + `<graphics type="vnc" port="5907" socket="/tmp/console.sock"/>` + end},
		{"no TCP listener", running + `<graphics type="vnc" port="5907"><listen type="none"/></graphics>` + end},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := parseLocalGraphicsXML(tc.xml, "vnc"); got != (GraphicsInfo{}) || !errors.Is(err, ErrGraphicsNotRunning) {
				t.Fatalf("got %+v, %v; want no endpoint", got, err)
			}
		})
	}

	if got, err := parseLocalGraphicsXML(running+spice+end, "vnc"); err == nil || got != (GraphicsInfo{}) {
		t.Fatalf("wrong graphics type: got %+v, %v; want no endpoint", got, err)
	}
}
