package libvirt

import (
	"encoding/xml"
	"strings"
	"testing"
)

// The Shared flag is written as <shared>true</shared> inside
// <webkvm:meta> and read back by both GetVMMeta's xmlMetaRoot and the
// inline parser ListDomains uses.
func TestXMLMetaRoot_SharedRoundTrip(t *testing.T) {
	out, err := xml.Marshal(xmlMetaRoot{XMLNS: webkvmNamespace, Template: true, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "<shared>true</shared>") {
		t.Fatalf("falta <shared> en el XML: %s", out)
	}
	var back xmlMetaRoot
	if err := xml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Template || !back.Shared {
		t.Fatalf("shared/template perdidos en el round-trip: %+v", back)
	}

	// Omitted when false, so existing domains' XML is unchanged.
	out, _ = xml.Marshal(xmlMetaRoot{XMLNS: webkvmNamespace, Template: true})
	if strings.Contains(string(out), "shared") {
		t.Fatalf("<shared> no debería escribirse si es false: %s", out)
	}
}

func TestXMLMetaRoot_ProtectionAndExpiryRoundTrip(t *testing.T) {
	out, err := xml.Marshal(xmlMetaRoot{XMLNS: webkvmNamespace, Protected: true, ExpiresAt: 1800000000})
	if err != nil {
		t.Fatal(err)
	}
	var back xmlMetaRoot
	if err := xml.Unmarshal(out, &back); err != nil || !back.Protected || back.ExpiresAt != 1800000000 {
		t.Fatalf("round trip lost data: %+v err=%v xml=%s", back, err, out)
	}
	out, _ = xml.Marshal(xmlMetaRoot{XMLNS: webkvmNamespace})
	if strings.Contains(string(out), "protected") || strings.Contains(string(out), "expires_at") {
		t.Fatalf("unset fields must be omitted: %s", out)
	}
}
