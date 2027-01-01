package api

import (
	"archive/tar"
	"bytes"
	"testing"
)

// An .ova goes to the same place as a copy of WebKVM: only its content tells.
func TestHasOVF(t *testing.T) {
	for want, names := range map[bool][][]string{
		true:  {{"domain.ovf", "disks/a.qcow2"}, {"a.vmdk", "Machine.OVF"}},
		false: {{"domain.xml", "disks/x.ovf"}, {"disks/a.qcow2"}, {}},
	} {
		for _, list := range names {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			for _, n := range list {
				if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: 3}); err != nil {
					t.Fatal(err)
				}
				_, _ = tw.Write([]byte("abc"))
			}
			_ = tw.Close()
			if got := hasOVF(bytes.NewReader(b.Bytes())); got != want {
				t.Errorf("%v = %v", list, got)
			}
		}
	}
	if hasOVF(bytes.NewReader([]byte("not a tar"))) {
		t.Error("not a tar")
	}
}
