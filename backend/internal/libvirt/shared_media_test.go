package libvirt

import "testing"

func TestSharedMediaRequiresReadOnlyFileCDROM(t *testing.T) {
	for _, tc := range []struct {
		name, xml string
		want      bool
	}{
		{"raw CD-ROM", `<disk type="file" device="cdrom"><driver type="raw"/><readonly/></disk>`, true},
		{"writable disk", `<disk type="file" device="disk"><driver type="raw"/></disk>`, false},
		{"writable CD-ROM", `<disk type="file" device="cdrom"><driver type="raw"/></disk>`, false},
		{"image driver", `<disk type="file" device="cdrom"><driver type="qcow2"/><readonly/></disk>`, false},
		{"block CD-ROM", `<disk type="block" device="cdrom"><driver type="raw"/><readonly/></disk>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isReadOnlyFileCDROM(tc.xml); got != tc.want {
				t.Fatalf("read-only raw CD-ROM = %t, want %t", got, tc.want)
			}
		})
	}
}
