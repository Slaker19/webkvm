package backupstore

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"webkvm/internal/imgsafe"
	"webkvm/internal/models"
)

// TestStreamRepackedDiskWritesRealBytes covers the `?compress=1`
// export path. It used to declare a tar header with Size: 0 and pipe
// `qemu-img convert -O qcow2` to stdout, but qcow2 output needs a
// seekable destination: qemu-img wrote nothing and still exited 0. The
// disk became a 0-byte tar entry while the manifest listed it and
// DisksIncluded counted it — a backup that looked complete and
// restored an empty disk.
func TestStreamRepackedDiskWritesRealBytes(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "vm.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", src, "8M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v: %s", err, out)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	sources, err := parseRepackSources(fmt.Sprintf(`<domain><devices><disk device="disk">
	  <driver type="qcow2"/><source file="%s"/>
	</disk></devices></domain>`, src))
	if err != nil {
		t.Fatal(err)
	}
	input, err := sources[src].convertInput(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := streamRepackedDisk(context.Background(), tw, input, "disks/vm.qcow2"); err != nil {
		t.Fatalf("streamRepackedDisk: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	tr := tar.NewReader(&buf)
	hdr, err := tr.Next()
	if err != nil {
		t.Fatalf("reading tar: %v", err)
	}
	if hdr.Name != "disks/vm.qcow2" {
		t.Errorf("entry name = %q", hdr.Name)
	}
	if hdr.Size == 0 {
		t.Fatal("tar entry declares Size 0: the disk is missing from the archive")
	}

	extracted := filepath.Join(dir, "restored.qcow2")
	out, err := os.Create(extracted)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(out, tr)
	out.Close()
	if err != nil {
		t.Fatalf("extracting: %v", err)
	}
	if n != hdr.Size {
		t.Fatalf("extracted %d bytes, header declared %d", n, hdr.Size)
	}

	// The bytes must be a real qcow2 image, not a truncated prefix.
	if out, err := exec.Command("qemu-img", "check", extracted).CombinedOutput(); err != nil {
		t.Fatalf("extracted image fails qemu-img check: %v: %s", err, out)
	}

	// No temp file may survive a successful repack.
	leftovers, _ := filepath.Glob(filepath.Join(os.TempDir(), "webkvm-repack-*.qcow2"))
	for _, p := range leftovers {
		if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
			t.Errorf("leftover repack temp file: %s", p)
		}
	}
}

func TestRepackPreservesDeclaredRawBytes(t *testing.T) {
	src := filepath.Join(t.TempDir(), "vm.raw")
	// The input is opaque to a raw driver, even if its bytes look structured.
	want := []byte("QFI\xfbopaque disk data")
	if err := os.WriteFile(src, want, 0600); err != nil {
		t.Fatal(err)
	}
	xml := fmt.Sprintf(`<domain><devices><disk device="disk"><driver type="raw"/><source file="%s"/></disk></devices></domain>`, src)
	var archive bytes.Buffer
	vm := VMBackup{DomainXML: xml, Disks: []models.DiskInfo{{Source: src}}}
	if _, err := ProduceVMArchive(context.Background(), vm, ProducerOpts{RepackDisks: true, Compression: "gzip"}, &archive); err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(&archive)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	tr := tar.NewReader(z)
	if _, err := tr.Next(); err != nil { // domain.xml
		t.Fatal(err)
	}
	hdr, err := tr.Next()
	if err != nil || hdr.Name != "disks/vm.raw" {
		t.Fatalf("disk entry: %v, %v", hdr, err)
	}
	got, err := io.ReadAll(tr)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("raw disk bytes changed: %q, %v", got, err)
	}
}

func TestRepackRequiresDeclaredBackingChain(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available")
	}
	dir := t.TempDir()
	base, src := filepath.Join(dir, "base.raw"), filepath.Join(dir, "overlay.qcow2")
	contents := bytes.Repeat([]byte("base disk data.."), 32)
	if err := os.WriteFile(base, contents, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", "-F", "raw", "-b", base, src).CombinedOutput(); err != nil {
		t.Fatalf("create snapshot: %v: %s", err, out)
	}
	desc := fmt.Sprintf(`<domain><devices><disk device="disk"><driver type="qcow2"/><source file="%s"/>%%s</disk></devices></domain>`, src)
	sources, err := parseRepackSources(fmt.Sprintf(desc, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sources[src].convertInput(context.Background()); err == nil {
		t.Fatal("repack accepted a backing file absent from the domain XML")
	}
	chain := fmt.Sprintf(`<backingStore type="file"><format type="raw"/><source file="%s"/><backingStore/></backingStore>`, base)
	sources, err = parseRepackSources(fmt.Sprintf(desc, chain))
	if err != nil {
		t.Fatal(err)
	}
	input, err := sources[src].convertInput(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := streamRepackedDisk(context.Background(), tar.NewWriter(&buf), input, "disk"); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	if _, err := tr.Next(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(tr)
	if err != nil {
		t.Fatal(err)
	}
	flattened := filepath.Join(dir, "flattened.qcow2")
	if err := os.WriteFile(flattened, data, 0600); err != nil {
		t.Fatal(err)
	}
	if backing, err := imgsafe.QCOW2Backing(context.Background(), flattened); err != nil || backing != "" {
		t.Fatalf("repacked snapshot is not standalone: backing %q, error %v", backing, err)
	}
	if out, err := exec.Command("qemu-img", "compare", "-f", "qcow2", "-F", "raw", flattened, base).CombinedOutput(); err != nil {
		t.Fatalf("repacked snapshot lost backing data: %v: %s", err, out)
	}
}
