package api

import (
	"html"
	"net/url"
	"strings"
	"testing"
)

func TestConsolePage_VMIdentifierIsData(t *testing.T) {
	id := `vm-example<&"'\n`
	path := (&url.URL{Path: "/console/" + id}).EscapedPath()
	rr, body := renderConsolePageAt(t, path)
	if !strings.Contains(body, `<body data-vm-id="`+html.EscapeString(id)+`">`) {
		t.Fatal("expected the VM identifier in an escaped HTML attribute")
	}
	_, script, found := strings.Cut(body, `<script type="module"`)
	if !found || strings.Contains(script, "vm-example") {
		t.Fatal("the VM identifier must stay out of the console script")
	}
	if got := directive(rr.Header().Get("Content-Security-Policy"), "form-action"); got != "form-action 'none'" {
		t.Fatalf("console form policy = %q", got)
	}
}
