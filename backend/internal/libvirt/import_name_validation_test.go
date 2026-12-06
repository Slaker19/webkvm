package libvirt

import (
	"strings"
	"testing"
)

func TestResolveUniqueDomainNameRejectsUnsafeNames(t *testing.T) {
	c := &Connector{}
	for _, name := range []string{"bad/name", `bad"name`, "bad\nname", "bad&amp;name"} {
		_, err := c.resolveUniqueDomainName(name)
		if err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Errorf("%q: expected invalid-name error, got %v", name, err)
		}
	}
}
