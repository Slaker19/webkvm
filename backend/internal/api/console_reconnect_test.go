package api

import (
	"strings"
	"testing"
)

// After a restart of the server, or an hour, the ticket in the address of the
// console is worth nothing: a retry has to be able to get another one.
func TestConsoleAsksForATicketToReconnect(t *testing.T) {
	_, page := renderConsolePage(t)
	for _, want := range []string{"setTimeout(reconnect, wait)", "vmAPIPath + '/vnc-ticket'", "useTicket(res.vnc_ticket)", "X-CSRF-Token"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, "if (autoRetry) connect(); }, wait)") {
		t.Error("a retry goes on with the old ticket")
	}
}
