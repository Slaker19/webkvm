package libvirt

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"webkvm/internal/sysutil"
)

func TestOnlySMBUnitsGoWithTheirPool(t *testing.T) {
	smb := "[Unit]\nDescription=WebKVM SMB mount for pool nas\n\n[Mount]\nWhat=//nas/vms\nWhere=/mnt/nas\nType=cifs\n"
	disk := "[Unit]\nDescription=WebKVM Mount for data (/mnt/data)\n\n[Mount]\nWhat=/dev/sdb1\nWhere=/mnt/data\nType=ext4\n"
	if !isSMBUnit(smb) || isSMBUnit(disk) {
		t.Fatal("deleting a pool must unmount its SMB share and never a disk")
	}
}

// A password that the server does not accept must not leave the pool without the
// one that works.
func TestChangeSMBLogin(t *testing.T) {
	dir := t.TempDir()
	oldRunner, oldDial, oldUnits, oldLogins := sysutil.DefaultRunner, dialServer, unitDir, smbCredentialsDir
	defer func() {
		sysutil.DefaultRunner, dialServer, unitDir, smbCredentialsDir = oldRunner, oldDial, oldUnits, oldLogins
	}()
	unitDir, smbCredentialsDir = dir, dir
	ref := poolRef{name: "nas", path: filepath.Join(dir, "mnt")}
	login := filepath.Join(dir, "smb-creds-nas")
	for file, content := range map[string]string{
		login:                             smbLogin("ana", "good"),
		filepath.Join(dir, "x-nas.mount"): "[Mount]\nWhat=//nas/vms\nType=cifs\n",
	} {
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dialServer = func(context.Context, string, string) (net.Conn, error) { return nil, syscall.ECONNREFUSED }
	mounted := ""
	sysutil.DefaultRunner = &sysutil.MockCommandRunner{Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemd-escape" {
			return []byte("x-nas.mount\n"), nil
		}
		if strings.Join(args, " ") != "start x-nas.mount" {
			t.Errorf("ran %s %v", name, args)
		}
		content, _ := os.ReadFile(login)
		if mounted = string(content); strings.Contains(mounted, "bad") {
			return []byte("Permission denied"), errors.New("exit status 1")
		}
		return nil, nil
	}}

	if err := changeSMBLogin(context.Background(), ref, "ana", "bad"); !errors.Is(err, ErrShareLogin) {
		t.Errorf("wrong password: %v, want ErrShareLogin", err)
	}
	if mounted != smbLogin("ana", "good") {
		t.Errorf("after a wrong password the share has %q", mounted)
	}
	if err := changeSMBLogin(context.Background(), ref, "eva", "new"); err != nil || mounted != smbLogin("eva", "new") {
		t.Errorf("new password: %v, the share has %q", err, mounted)
	}
	if err := changeSMBLogin(context.Background(), ref, "eva", "x\npassword=y"); err == nil {
		t.Error("a line break in the password was accepted")
	}
	dialServer = func(context.Context, string, string) (net.Conn, error) { return nil, os.ErrDeadlineExceeded }
	if err := changeSMBLogin(context.Background(), ref, "ana", "good"); !errors.Is(err, ErrPoolDown) || mounted != smbLogin("eva", "new") {
		t.Errorf("server off: %v, the share has %q", err, mounted)
	}
}
