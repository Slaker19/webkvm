package backupstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"webkvm/internal/diskstate"
	"webkvm/internal/sysutil"
)

// fakeShares replaces the shares that systemd mounts.
type fakeShares struct {
	table  string            // the mount table
	active map[string]string // path -> what is mounted
	broken string            // the server that does not answer
	busy   bool
	log    []string
}

func newFakeShares(t *testing.T) *fakeShares {
	t.Helper()
	f := &fakeShares{table: filepath.Join(t.TempDir(), "mountinfo"), active: map[string]string{}}
	mounts, mount, unmount := hostMounts, mountShare, unmountShare
	t.Cleanup(func() { hostMounts, mountShare, unmountShare = mounts, mount, unmount })
	hostMounts = &diskstate.Resolver{MountInfoPath: f.table}
	mountShare = func(t Target, password string) error {
		what := fmt.Sprintf("%s:%s %s:%s", t.Host, t.SourceDir, t.Username, password)
		if t.Host == f.broken {
			return errors.New("no route to host")
		}
		f.active[t.Path] = what
		f.log = append(f.log, "mount "+t.Host)
		return f.save()
	}
	unmountShare = func(t Target) error {
		if f.busy {
			return ErrTargetBusy
		}
		delete(f.active, t.Path)
		f.log = append(f.log, "unmount "+t.Host)
		return f.save()
	}
	if err := f.save(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fakeShares) save() error {
	var table string
	for path := range f.active {
		table += "95 30 0:41 / " + path + " rw - nfs4 x rw\n"
	}
	return os.WriteFile(f.table, []byte(table), 0o600)
}

func shareStore(t *testing.T) (*fakeShares, *Store, Target, string) {
	t.Helper()
	f := newFakeShares(t)
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "nas")
	tgt, err := s.CreateTargetOpts("nas", path, TargetSMB, "", nil, TargetOptions{Host: "old", SourceDir: "copies", Username: "u", Password: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	return f, s, tgt, path
}

// A second target with the name or the path of the first one replaced its unit
// and then unmounted it.
func TestCreateTargetKeepsTheShareOfAnother(t *testing.T) {
	f, s, _, path := shareStore(t)
	log := slices.Clone(f.log)
	for name, dir := range map[string]string{"nas": filepath.Join(t.TempDir(), "x"), "other": path} {
		_, err := s.CreateTargetOpts(name, dir, TargetNFS, "", nil, TargetOptions{Host: "new", SourceDir: "/x"})
		if err == nil || (name == "other" && !errors.Is(err, diskstate.ErrMountExists)) {
			t.Fatalf("%s at %s: %v", name, dir, err)
		}
	}
	if !slices.Equal(f.log, log) || f.active[path] != "old:copies u:p1" {
		t.Fatalf("the share was touched: %v %v", f.log, f.active)
	}
}

func TestUpdateTargetMountsTheNewShare(t *testing.T) {
	f, s, tgt, path := shareStore(t)
	update := func(opts TargetOptions) error {
		_, err := s.UpdateTarget(tgt.ID, nil, &path, nil, nil, nil, nil, &opts)
		return err
	}
	if err := update(TargetOptions{Host: "old", SourceDir: "copies", Username: "u", Password: "p1"}); err != nil || len(f.log) != 1 {
		t.Fatalf("nothing changed and the share moved: %v %v", err, f.log)
	}
	if err := update(TargetOptions{Password: "p2"}); err != nil || f.active[path] != "old:copies u:p2" {
		t.Fatalf("password: %v %v", err, f.active)
	}
	if err := update(TargetOptions{Host: "new", SourceDir: "folder"}); err != nil || f.active[path] != "new:folder u:p2" {
		t.Fatalf("server: %v %v", err, f.active)
	}
	if got, _ := s.GetTarget(tgt.ID); got.Host != "new" || got.SourceDir != "folder" || got.Secret.Password != "p2" {
		t.Fatalf("stored: %+v", got)
	}

	f.broken = "dead"
	if err := update(TargetOptions{Host: "dead"}); err == nil || f.active[path] != "new:folder u:p2" {
		t.Fatalf("a server that does not answer must leave the previous one: %v %v", err, f.active)
	}
	f.busy = true
	if err := update(TargetOptions{Host: "third"}); !errors.Is(err, ErrTargetBusy) || f.active[path] != "new:folder u:p2" {
		t.Fatalf("files open: %v %v", err, f.active)
	}
	f.busy = false
	unlock := s.LockTarget(tgt.ID) // a backup is running
	if err := update(TargetOptions{Host: "third"}); !errors.Is(err, ErrTargetBusy) {
		t.Fatalf("during a backup: %v", err)
	}
	if err := s.DeleteTarget(tgt.ID); !errors.Is(err, ErrTargetBusy) {
		t.Fatalf("deleted during a backup: %v", err)
	}
	unlock()
	if got, _ := s.GetTarget(tgt.ID); got.Host != "new" {
		t.Fatalf("a refused change was stored: %+v", got)
	}

	include := "include"
	if _, err := s.UpdateTarget(tgt.ID, nil, nil, nil, &include, nil, nil, &TargetOptions{Host: "third"}); err == nil || f.active[path] != "new:folder u:p2" {
		t.Fatalf("a change that is refused later must be undone: %v %v", err, f.active)
	}
	if got, _ := s.GetTarget(tgt.ID); got.Host != "new" {
		t.Fatalf("a refused change was kept: %+v", got)
	}
}

// Leaving the path or going to another type of target moves the mount too.
func TestUpdateTargetMovesOrDropsTheShare(t *testing.T) {
	f, s, tgt, path := shareStore(t)
	moved := filepath.Join(t.TempDir(), "moved")
	if _, err := s.UpdateTarget(tgt.ID, nil, &moved, nil, nil, nil, nil, nil); err != nil || f.active[path] != "" || f.active[moved] == "" {
		t.Fatalf("%v %v", err, f.active)
	}
	local := TargetLocal
	if _, err := s.UpdateTarget(tgt.ID, nil, nil, &local, nil, nil, nil, nil); err != nil || len(f.active) != 0 {
		t.Fatalf("%v %v", err, f.active)
	}
}

func TestDeleteTargetTakesItsShareWithIt(t *testing.T) {
	f, s, tgt, _ := shareStore(t)
	f.busy = true
	if err := s.DeleteTarget(tgt.ID); !errors.Is(err, ErrTargetBusy) {
		t.Fatalf("the share is still mounted: %v", err)
	}
	if _, ok := s.GetTarget(tgt.ID); !ok || len(f.active) != 1 {
		t.Fatalf("a refused deletion removed something: %v %v", ok, f.active)
	}
	f.busy = false
	if err := s.DeleteTarget(tgt.ID); err != nil || len(f.active) != 0 {
		t.Fatalf("%v %v", err, f.active)
	}
	if _, ok := s.GetTarget(tgt.ID); ok {
		t.Error("the target is still there")
	}
}

func TestUnmountTarget(t *testing.T) {
	if _, err := mountUnitName("/mnt/nas"); err != nil {
		t.Skip(err)
	}
	const ours, theirs = "[Unit]\nDescription=WebKVM NFS backup target mount\n", "[Unit]\nDescription=NAS of the house\n"
	for name, c := range map[string]struct {
		unit, mounted string
		undetachable  bool
		want          []string
		keep          bool
	}{
		"mounted":     {unit: ours, mounted: "/mnt/nas", want: []string{"systemd-run umount", "systemctl stop", "systemctl disable", "systemctl daemon-reload"}},
		"not mounted": {unit: ours, want: []string{"systemctl stop", "systemctl disable", "systemctl daemon-reload"}},
		"not ours":    {unit: theirs, mounted: "/mnt/nas", keep: true},
		// It must come back after a restart: the target is still there.
		"in use without systemd-run": {unit: ours, mounted: "/mnt/nas", undetachable: true, want: []string{"systemd-run umount", "systemctl stop"}, keep: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeShares(t)
			units, runner := unitDir, sysutil.DefaultRunner
			t.Cleanup(func() { unitDir, sysutil.DefaultRunner = units, runner })
			unitDir = t.TempDir()
			unit := filepath.Join(unitDir, "mnt-nas.mount")
			if err := os.WriteFile(unit, []byte(c.unit), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.mounted != "" {
				f.active[c.mounted] = "nas"
			}
			if err := f.save(); err != nil {
				t.Fatal(err)
			}
			var ran []string
			sysutil.DefaultRunner = &sysutil.MockCommandRunner{Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
				if name == "systemd-run" {
					ran = append(ran, name+" umount")
					if c.undetachable {
						return nil, errors.New("not found")
					}
					if !slices.Contains(args, "-l") || args[len(args)-1] != "/mnt/nas" {
						t.Errorf("umount: %v", args)
					}
					clear(f.active)
					return nil, f.save()
				}
				ran = append(ran, name+" "+args[0])
				if c.undetachable {
					return []byte("target is busy"), errors.New("exit status 1")
				}
				return nil, nil
			}}
			err := unmountTarget("t_1", "/mnt/nas")
			if errors.Is(err, ErrTargetBusy) != c.undetachable || (err != nil) != c.undetachable {
				t.Errorf("got %v", err)
			}
			if !slices.Equal(ran, c.want) {
				t.Errorf("ran %s\nwant %s", strings.Join(ran, ", "), strings.Join(c.want, ", "))
			}
			if _, err := os.Stat(unit); (err == nil) != c.keep {
				t.Errorf("unit kept: %v", err == nil)
			}
		})
	}
}

// The unit of a target made the host wait for its server before starting VMs.
func TestShareUnitsDoNotHoldTheHostBack(t *testing.T) {
	_, s, tgt, path := shareStore(t)
	units, runner := unitDir, sysutil.DefaultRunner
	t.Cleanup(func() { unitDir, sysutil.DefaultRunner = units, runner })
	unitDir, sysutil.DefaultRunner = t.TempDir(), sysutil.NewMockRunner()
	name, err := mountUnitName(path)
	if err != nil {
		t.Skip(err)
	}
	file := filepath.Join(unitDir, name)
	for old, want := range map[string]string{
		"[Unit]\nDescription=WebKVM SMB backup target mount\n\n[Mount]\nOptions=guest,uid=0\n": "\nOptions=nofail,guest,uid=0\n",
		"[Unit]\nDescription=mine\n\n[Mount]\nOptions=guest\n":                                 "\nOptions=guest\n",
	} {
		if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		for range 2 { // the second time changes nothing
			s.updateShareUnits()
		}
		if got, _ := os.ReadFile(file); !strings.Contains(string(got), want) {
			t.Errorf("%s: %s", tgt.ID, got)
		}
	}
}

func TestShareOfAServerThatIsOff(t *testing.T) {
	runner := sysutil.DefaultRunner
	t.Cleanup(func() { sysutil.DefaultRunner = runner })
	sysutil.DefaultRunner = &sysutil.MockCommandRunner{Handler: func(_ context.Context, name string, _ ...string) ([]byte, error) {
		t.Errorf("%s was run", name)
		return nil, nil
	}}
	// Nothing listens there on the ports of NFS and SMB.
	for _, kind := range []TargetType{TargetNFS, TargetSMB} {
		share := Target{Type: kind, Host: "127.255.255.254", SourceDir: "/copias", Path: "/mnt/copias"}
		if err := mountShare(share, ""); !errors.Is(err, ErrShareDown) {
			t.Errorf("%s: mount = %v, want ErrShareDown", kind, err)
		}
		if _, err := TestShare(share); !errors.Is(err, ErrShareDown) {
			t.Errorf("%s: test = %v, want ErrShareDown", kind, err)
		}
	}
}
