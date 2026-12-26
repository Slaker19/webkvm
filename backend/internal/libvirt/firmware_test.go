package libvirt

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webkvm/internal/backupstore"
	"webkvm/internal/sysutil"
)

func TestFirmwareOfHost(t *testing.T) {
	const fedora = `<os firmware='efi'>
    <type arch='x86_64' machine='q35'>hvm</type>
    <firmware>
      <feature enabled='no' name='secure-boot'/>
    </firmware>
    <loader readonly='yes' type='pflash' format='raw'>/usr/share/edk2/ovmf/OVMF_CODE.fd</loader>
    <nvram template='/usr/share/edk2/ovmf/OVMF_VARS.fd' templateFormat='raw' format='raw'/>
    <boot dev='hd'/>
  </os>`
	const old = `<os>
    <type arch='x86_64' machine='q35'>hvm</type>
    <loader readonly='yes' secure='yes' type='pflash'>/usr/share/OVMF/OVMF_CODE_4M.ms.fd</loader>
    <nvram template='/usr/share/OVMF/OVMF_VARS_4M.ms.fd'>/var/lib/libvirt/qemu/nvram/a_VARS.fd</nvram>
  </os>`
	const bios = `<os>
    <type arch='x86_64' machine='q35'>hvm</type>
    <loader type='rom'>/usr/share/seabios/bios.bin</loader>
  </os>`
	yes, no := func(string) bool { return true }, func(string) bool { return false }
	for _, in := range []string{fedora, old, bios} {
		if out := firmwareOfHost(in, yes); out != in {
			t.Errorf("changed with the firmware on this host:\n%s", out)
		}
	}
	if out := firmwareOfHost(bios, no); out != bios {
		t.Errorf("changed a VM without UEFI:\n%s", out)
	}
	noTemplate := func(p string) bool { return !strings.Contains(p, "VARS") }
	for name, out := range map[string]string{
		"fedora": firmwareOfHost(fedora, no), "old": firmwareOfHost(old, no), "no template": firmwareOfHost(fedora, noTemplate),
	} {
		if strings.Contains(out, "<loader") || strings.Contains(out, "<nvram") || strings.Count(out, "firmware='efi'") != 1 || strings.Count(out, "<firmware>") != 1 {
			t.Errorf("%s: libvirt does not choose the firmware:\n%s", name, out)
		}
	}
	if out := firmwareOfHost(old, no); !strings.Contains(out, "<feature enabled='yes' name='secure-boot'/>") {
		t.Errorf("secure boot is lost:\n%s", out)
	}
}

// What libvirt 12 gives for a VM, with the firmware it chose by itself.
const uefiVM = `<domain type='kvm'>
  <name>web</name>
  <os firmware='efi'>
    <type arch='x86_64' machine='pc-q35-10.2'>hvm</type>
    <firmware>
      <feature enabled='no' name='enrolled-keys'/>
      <feature enabled='no' name='secure-boot'/>
    </firmware>
    <loader readonly='yes' type='pflash' format='raw'>/usr/share/edk2/ovmf/OVMF_CODE.fd</loader>
    <nvram template='/usr/share/edk2/ovmf/OVMF_VARS.fd' templateFormat='raw' format='raw'>/var/lib/libvirt/qemu/nvram/web_VARS.fd</nvram>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
    <apic/>
  </features>
</domain>`

func TestSetFirmware(t *testing.T) {
	if !hasUEFI(uefiVM) || hasSecureBoot(uefiVM) {
		t.Fatal("the firmware of the VM is not recognised")
	}
	secure, err := setFirmware(uefiVM, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !hasUEFI(secure) || !hasSecureBoot(secure) {
		t.Errorf("no Secure Boot:\n%s", secure)
	}
	for _, want := range []string{"template='" + ovmfVarsSecboot + "'>" + nvramDir + "/web_VARS.fd<", "<smm state='on'/>", ">" + ovmfCodeSecboot + "<"} {
		if strings.Count(secure, want) != 1 {
			t.Errorf("%s is not once in:\n%s", want, secure)
		}
	}
	// libvirt refuses a choice of its own together with ours.
	if strings.Contains(secure, "firmware='efi'") || strings.Contains(secure, "enrolled-keys") || strings.Count(secure, "<loader") != 1 || strings.Count(secure, "<nvram") != 1 {
		t.Errorf("the firmware from before is still there:\n%s", secure)
	}

	plain, err := setFirmware(strings.Replace(secure, "<smm state='on'/>", "<smm state='on'>\n      <tseg unit='MiB'>16</tseg>\n    </smm>", 1), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !hasUEFI(plain) || hasSecureBoot(plain) || strings.Contains(plain, "smm") || strings.Contains(plain, "tseg") {
		t.Errorf("Secure Boot stays:\n%s", plain)
	}

	bios, err := setFirmware(secure, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if hasUEFI(bios) || strings.Contains(bios, "nvram") || strings.Contains(bios, "smm") || !strings.Contains(bios, "<boot dev='hd'/>") {
		t.Errorf("not a VM with BIOS:\n%s", bios)
	}
	if back, err := setFirmware(bios, true, false); err != nil || back != plain {
		t.Errorf("from BIOS to UEFI: %v\n%s\nwant\n%s", err, back, plain)
	}

	if _, err := setFirmware(uefiVM, false, true); !errors.Is(err, ErrSecureBootNeedsUEFI) {
		t.Errorf("Secure Boot with BIOS: %v", err)
	}
	if _, err := setFirmware(strings.Replace(uefiVM, "pc-q35-10.2", "pc-i440fx-10.2", 1), true, true); !errors.Is(err, ErrSecureBootNeedsUEFI) {
		t.Errorf("Secure Boot with i440fx: %v", err)
	}
}

func TestResolveOVMFFiles(t *testing.T) {
	const ubuntu, fedora, arch = "/usr/share/OVMF/", "/usr/share/OVMF/", "/usr/share/edk2-ovmf/x64/"
	for name, tc := range map[string]struct {
		files []string
		want  [4]string
	}{
		"ubuntu": {
			[]string{ubuntu + "OVMF_CODE_4M.fd", ubuntu + "OVMF_CODE_4M.ms.fd", ubuntu + "OVMF_VARS_4M.fd", ubuntu + "OVMF_VARS_4M.ms.fd"},
			[4]string{ubuntu + "OVMF_CODE_4M.fd", ubuntu + "OVMF_CODE_4M.ms.fd", ubuntu + "OVMF_VARS_4M.fd", ubuntu + "OVMF_VARS_4M.ms.fd"},
		},
		"fedora": {
			[]string{fedora + "OVMF_CODE.fd", fedora + "OVMF_CODE.secboot.fd", fedora + "OVMF_VARS.fd", fedora + "OVMF_VARS.secboot.fd", "/usr/share/edk2/ovmf/OVMF_CODE.fd", "/usr/share/edk2/ovmf/OVMF_VARS.fd"},
			[4]string{fedora + "OVMF_CODE.fd", fedora + "OVMF_CODE.secboot.fd", fedora + "OVMF_VARS.fd", fedora + "OVMF_VARS.secboot.fd"},
		},
		"arch has no keys": {
			[]string{arch + "OVMF_CODE.4m.fd", arch + "OVMF_CODE.secboot.4m.fd", arch + "OVMF_VARS.4m.fd"},
			[4]string{arch + "OVMF_CODE.4m.fd", arch + "OVMF_CODE.secboot.4m.fd", arch + "OVMF_VARS.4m.fd", arch + "OVMF_VARS.4m.fd"},
		},
		"one without variables is the last choice": {
			[]string{ubuntu + "OVMF_CODE_4M.fd", arch + "OVMF_CODE.4m.fd", arch + "OVMF_VARS.4m.fd"},
			[4]string{arch + "OVMF_CODE.4m.fd", arch + "OVMF_CODE.secboot.4m.fd", arch + "OVMF_VARS.4m.fd", arch + "OVMF_VARS.4m.fd"},
		},
		"only the program": {
			[]string{arch + "OVMF_CODE.4m.fd"},
			[4]string{arch + "OVMF_CODE.4m.fd", arch + "OVMF_CODE.secboot.4m.fd", arch + "OVMF_VARS.4m.fd", arch + "OVMF_VARS.4m.fd"},
		},
		"none": {nil, [4]string{ubuntu + "OVMF_CODE_4M.fd", ubuntu + "OVMF_CODE_4M.ms.fd", ubuntu + "OVMF_VARS_4M.fd", ubuntu + "OVMF_VARS_4M.fd"}},
	} {
		has := map[string]bool{}
		for _, f := range tc.files {
			has[f] = true
		}
		var got [4]string
		got[0], got[1], got[2], got[3] = resolveOVMFFiles(func(p string) bool { return has[p] })
		if got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestWithoutNVRAMFile(t *testing.T) {
	for in, want := range map[string]string{
		`<os><nvram>/n/a_VARS.fd</nvram></os>`:                                                                          `<os></os>`,
		`<os><nvram template='/t.fd'>/n/a_VARS.fd</nvram></os>`:                                                         `<os><nvram template='/t.fd'/></os>`,
		`<os><nvram template='/t.fd'/></os>`:                                                                            `<os><nvram template='/t.fd'/></os>`,
		`<os><nvram template='/t' templateFormat='raw' format='qcow2'>/n/a</nvram></os>`:                                `<os><nvram template='/t' templateFormat='raw' format='qcow2'/></os>`,
		"<os>\n  <nvram type='file' template='/t' format='raw'>\n    <source file='/n/a'/>\n  </nvram>\n  <boot/></os>": "<os>\n  <nvram template='/t' format='raw'/>\n  <boot/></os>",
	} {
		if got := withoutNVRAMFile(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestHasOwnNVRAM(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		want       bool
	}{
		{"web", "", true},
		{"web", nvramDir + "/web_VARS.fd", true},
		{"web", nvramDir + "/web_VARS.qcow2", true},
		{"web", nvramDir + "/web-old_VARS.fd", false},
		{"web-2", nvramDir + "/web_VARS.fd", false},
		{"web", "/srv/keep/other.fd", true},
	} {
		if got := hasOwnNVRAM(tc.name, tc.path); got != tc.want {
			t.Errorf("hasOwnNVRAM(%q, %q) = %v", tc.name, tc.path, got)
		}
	}
	if got := nvramPathOf("web", nvramDir+"/other_VARS.qcow2"); got != nvramDir+"/web_VARS.qcow2" {
		t.Errorf("path of another format: %s", got)
	}
}

func TestNVRAMLikeTheTemplate(t *testing.T) {
	dir := t.TempDir()
	// The header of a qcow2 image of 4096 bytes, as in the QEMU specification.
	qcow2 := make([]byte, 512)
	copy(qcow2, "QFI\xfb\x00\x00\x00\x03")
	qcow2[30] = 0x10
	raw := make([]byte, 4096)
	outside := append([]byte(nil), qcow2...)
	outside[15], outside[19] = 200, 9

	defer func(r sysutil.CommandRunner) { sysutil.DefaultRunner = r }(sysutil.DefaultRunner)
	var ran string
	sysutil.DefaultRunner = &sysutil.MockCommandRunner{Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
		ran = strings.Join(append([]string{name}, args[:6]...), " ")
		return nil, os.WriteFile(args[len(args)-1], []byte("converted"), 0o600)
	}}
	for name, tc := range map[string]struct {
		template, vars []byte
		want, command  string
	}{
		"raw":                           {raw, raw, string(raw), ""},
		"qcow2":                         {qcow2, qcow2, string(qcow2), ""},
		"raw to qcow2":                  {qcow2, raw, "converted", "qemu-img convert -q -f raw -O qcow2"},
		"qcow2 to raw":                  {raw, qcow2, "converted", "qemu-img convert -q -f qcow2 -O raw"},
		"another size":                  {raw, raw[:2048], "", ""},
		"another size, to qcow2":        {qcow2, raw[:2048], "", ""},
		"empty":                         {raw, nil, "", ""},
		"qcow2 that reads another file": {qcow2, outside, "", ""},
		"the same, to raw":              {raw, outside, "", ""},
		"cut":                           {raw, qcow2[:8], "", ""},
	} {
		template := filepath.Join(dir, "VARS")
		if err := os.WriteFile(template, tc.template, 0o600); err != nil {
			t.Fatal(err)
		}
		ran = ""
		got, err := nvramLike(template, tc.vars)
		if string(got) != tc.want || (err == nil) != (tc.want != "") || ran != tc.command {
			t.Errorf("%s: %d bytes, %v, ran %q", name, len(got), err, ran)
		}
	}
	if _, err := nvramLike(filepath.Join(dir, "none"), raw); err == nil {
		t.Error("no template, no error")
	}
}

func TestWriteNVRAM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a_VARS.fd")
	for _, content := range []string{"old", "new"} {
		if err := writeNVRAM(path, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := backupstore.ReadNVRAM("<nvram>" + path + "</nvram>")
	if err != nil || string(got) != "new" {
		t.Errorf("read %q, %v", got, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("files left: %v", entries)
	}
	if writeNVRAM("", nil) == nil {
		t.Error("no path, no error")
	}
}
