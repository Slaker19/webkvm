package incus

import (
	"net"
	"testing"
)

func TestRandomMACIsLocalAndUnicast(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		m := randomMAC()
		hw, err := net.ParseMAC(m)
		if err != nil || len(hw) != 6 {
			t.Fatalf("invalid MAC %q: %v", m, err)
		}
		if hw[0]&0x01 != 0 {
			t.Fatalf("multicast bit set: %s", m)
		}
		if hw[0]&0x02 == 0 {
			t.Fatalf("not locally administered: %s", m)
		}
		if seen[m] {
			t.Fatalf("duplicate MAC %s", m)
		}
		seen[m] = true
	}
}
