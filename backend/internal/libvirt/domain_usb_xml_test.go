package libvirt

import (
	"strings"
	"testing"
)

func TestUSBHostdevXMLNormalizesHexIDs(t *testing.T) {
	for _, v := range []string{"0627", "0x0627", "0X0627"} {
		out := usbHostdevXML(v, "0001")
		if !strings.Contains(out, `<vendor id='0x0627'/>`) || !strings.Contains(out, `<product id='0x0001'/>`) {
			t.Fatalf("usbHostdevXML(%q) = %s, want 0x-prefixed vendor/product IDs", v, out)
		}
		if !usbHostdevAttached(out, "0627", "0X0001") {
			t.Fatalf("usbHostdevAttached failed to match equivalent IDs in %s", out)
		}
	}
}
