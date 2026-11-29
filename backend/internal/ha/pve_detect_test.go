package ha

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"webkvm/internal/sysutil"
)

func ubuntuPVEEnv(t *testing.T, dir string, systemctlState string, systemctlErr error, lookPath func(string) (string, error)) PVEEnv {
	t.Helper()
	mountsPath := filepath.Join(dir, "proc-mounts")
	if err := os.WriteFile(mountsPath, []byte("sysfs /sys sysfs rw 0 0\n/dev/sda1 / ext4 rw 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lookPath == nil {
		lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	}
	return PVEEnv{
		Runner: &sysutil.MockCommandRunner{Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "systemctl" && len(args) == 2 && args[0] == "is-active" && args[1] == "pve-cluster" {
				if systemctlErr != nil {
					return []byte(systemctlState), systemctlErr
				}
				return []byte(systemctlState), nil
			}
			return nil, errors.New("unexpected command")
		}},
		ProcMounts:    mountsPath,
		PVEMountPoint: "/etc/pve",
		PVECorosync:   filepath.Join(dir, "etc", "pve", "corosync.conf"),
		CorosyncConf:  filepath.Join(dir, "etc", "corosync", "corosync.conf"),
		LookPath:      lookPath,
	}
}

func TestPVEManagedUbuntuFixturesReturnFalse(t *testing.T) {
	t.Run("clean ubuntu host", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), nil)
		got, err := pveManaged(context.Background(), env)
		if err != nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, nil)", got, err)
		}
	})

	t.Run("plain empty /etc/pve dir is not enough", func(t *testing.T) {
		dir := t.TempDir()
		pveDir := filepath.Join(dir, "etc", "pve")
		if err := os.MkdirAll(pveDir, 0o755); err != nil {
			t.Fatal(err)
		}
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), nil)
		got, err := pveManaged(context.Background(), env)
		if err != nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, nil)", got, err)
		}
	})

	t.Run("ubuntu cluster node with corosync.conf and no pveversion", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), nil)
		if err := os.MkdirAll(filepath.Dir(env.CorosyncConf), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(env.CorosyncConf, []byte("totem {}"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := pveManaged(context.Background(), env)
		if err != nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, nil)", got, err)
		}
	})

	t.Run("pveversion present without corosync.conf or mount or unit", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), func(file string) (string, error) {
			if file == "pveversion" {
				return "/usr/bin/pveversion", nil
			}
			return "", exec.ErrNotFound
		})
		got, err := pveManaged(context.Background(), env)
		if err != nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, nil)", got, err)
		}
	})
}

func TestPVEManagedFixturesReturnTrue(t *testing.T) {
	t.Run("mounted /etc/pve in proc mounts", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), nil)
		if err := os.WriteFile(env.ProcMounts, []byte("/dev/fuse /etc/pve fuse rw,nosuid 0 0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := pveManaged(context.Background(), env)
		if err != nil || !got {
			t.Fatalf("pveManaged = (%v, %v), want (true, nil)", got, err)
		}
	})

	t.Run("/etc/pve/corosync.conf exists", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), nil)
		if err := os.MkdirAll(filepath.Dir(env.PVECorosync), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(env.PVECorosync, []byte("totem {}"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := pveManaged(context.Background(), env)
		if err != nil || !got {
			t.Fatalf("pveManaged = (%v, %v), want (true, nil)", got, err)
		}
	})

	t.Run("pve-cluster systemd unit active", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "active\n", nil, nil)
		got, err := pveManaged(context.Background(), env)
		if err != nil || !got {
			t.Fatalf("pveManaged = (%v, %v), want (true, nil)", got, err)
		}
	})

	t.Run("pveversion in PATH with /etc/corosync/corosync.conf", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), func(file string) (string, error) {
			if file == "pveversion" {
				return "/usr/bin/pveversion", nil
			}
			return "", exec.ErrNotFound
		})
		if err := os.MkdirAll(filepath.Dir(env.CorosyncConf), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(env.CorosyncConf, []byte("totem {}"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := pveManaged(context.Background(), env)
		if err != nil || !got {
			t.Fatalf("pveManaged = (%v, %v), want (true, nil)", got, err)
		}
	})
}

func TestPVEManagedDetectionErrorsFailClosed(t *testing.T) {
	t.Run("unreadable proc mounts", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), nil)
		env.ProcMounts = filepath.Join(dir, "missing-mounts")
		got, err := pveManaged(context.Background(), env)
		if err == nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, non-nil err)", got, err)
		}
	})

	t.Run("stat error on pve corosync.conf", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), nil)
		if err := os.MkdirAll(filepath.Dir(filepath.Dir(env.PVECorosync)), 0o755); err != nil {
			t.Fatal(err)
		}
		// Regular file where directory is expected causes ENOTDIR.
		if err := os.WriteFile(filepath.Dir(env.PVECorosync), []byte("not a dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := pveManaged(context.Background(), env)
		if err == nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, non-nil err)", got, err)
		}
	})

	t.Run("systemctl execution failure", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "", errors.New("dbus unavailable"), nil)
		got, err := pveManaged(context.Background(), env)
		if err == nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, non-nil err)", got, err)
		}
	})

	t.Run("lookpath failure", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), func(string) (string, error) {
			return "", errors.New("permission denied")
		})
		got, err := pveManaged(context.Background(), env)
		if err == nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, non-nil err)", got, err)
		}
	})

	t.Run("stat error on corosync.conf when pveversion exists", func(t *testing.T) {
		dir := t.TempDir()
		env := ubuntuPVEEnv(t, dir, "inactive\n", errors.New("exit 4"), func(string) (string, error) {
			return "/usr/bin/pveversion", nil
		})
		if err := os.MkdirAll(filepath.Dir(filepath.Dir(env.CorosyncConf)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Dir(env.CorosyncConf), []byte("not a dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := pveManaged(context.Background(), env)
		if err == nil || got {
			t.Fatalf("pveManaged = (%v, %v), want (false, non-nil err)", got, err)
		}
	})
}
