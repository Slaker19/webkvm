package libvirtbackup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"webkvm/internal/sysutil"
)

const testVM = "d0794dff-6b62-49f3-8d4b-6b593d48b4b6"

// fakeHost answers like virsh 11 and qemu-img 10 do.
type fakeHost struct {
	calls     []string
	polls     int    // domjobinfo answers "running" this many times
	completed string // answer of domjobinfo --completed
	gone      bool   // the VM stopped: domjobinfo fails
	backing   string
	onBegin   func()
}

func (h *fakeHost) run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "env" {
		name, args = args[1], args[2:]
	}
	line := name + " " + strings.Join(args, " ")
	h.calls = append(h.calls, line)
	switch {
	case args[0] == "backup-begin":
		data, err := os.ReadFile(args[3])
		if err != nil {
			return nil, err
		}
		for _, m := range regexp.MustCompile(`target file='([^']+)'`).FindAllStringSubmatch(string(data), -1) {
			if err := os.WriteFile(m[1], []byte("copy"), 0o600); err != nil {
				return nil, err
			}
		}
		if h.onBegin != nil {
			h.onBegin()
		}
	case args[0] == "domjobinfo" && slices.Contains(args, "--completed"):
		return []byte(h.completed), nil
	case args[0] == "domjobinfo" && h.gone:
		return []byte("error: domain is not running"), errors.New("exit status 1")
	case args[0] == "domjobinfo":
		if h.polls > 0 {
			h.polls--
			return []byte("Job type:         Unbounded   \nOperation:        Backup      \n"), nil
		}
		return []byte("Job type:         None        \n"), nil
	case args[0] == "measure":
		return []byte(`{"required": 1048576, "fully-allocated": 2097152}`), nil
	case args[0] == "info":
		if h.backing == "" {
			return []byte(`{"snapshots":[{"name":"con-memoria"}]}`), nil
		}
		return []byte(`{"full-backing-filename":"` + h.backing + `","backing-filename-format":"qcow2"}`), nil
	}
	return nil, nil
}

func (h *fakeHost) called(part string) bool {
	return slices.ContainsFunc(h.calls, func(c string) bool { return strings.Contains(c, part) })
}

func testLive(h *fakeHost, free int64) *Live {
	return &Live{
		Runner: &sysutil.MockCommandRunner{Handler: h.run}, poll: time.Millisecond,
		free: func(string) (int64, uint64, error) { return free, 1, nil },
	}
}

func testDisk(t *testing.T) (string, LiveDisk) {
	dir := t.TempDir()
	src := filepath.Join(dir, "web.qcow2")
	if err := os.WriteFile(src, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, LiveDisk{Device: "vda", Source: src, Format: "qcow2"}
}

const completedOK = "Job type:         Completed   \nOperation:        Backup      \n"

func TestCopyFreezesOnlyTheStart(t *testing.T) {
	dir, d := testDisk(t)
	h := &fakeHost{polls: 3, completed: completedOK}
	var frozenCalls []string
	paths, remove, err := testLive(h, 1<<40).Copy(context.Background(), testVM, []LiveDisk{d}, dir, func(start func() error) error {
		before := len(h.calls)
		err := start()
		frozenCalls = slices.Clone(h.calls[before:])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(frozenCalls) != 1 || !strings.Contains(frozenCalls[0], "backup-begin") {
		t.Errorf("while the guest was frozen: %v", frozenCalls)
	}
	staged := paths[d.Source]
	if filepath.Dir(staged) != dir || !strings.HasPrefix(filepath.Base(staged), StagingPrefix) {
		t.Errorf("staged at %q", staged)
	}
	if h.called("rebase") {
		t.Error("a disk without snapshots must stand alone")
	}
	remove()
	if left, _ := filepath.Glob(filepath.Join(dir, StagingPrefix+"*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestCopyKeepsTheChain(t *testing.T) {
	dir, d := testDisk(t)
	d.KeepBacking = true
	h := &fakeHost{completed: completedOK, backing: "/pool/web.antes"}
	paths, remove, err := testLive(h, 1<<40).Copy(context.Background(), testVM, []LiveDisk{d}, dir, nil)
	defer remove()
	if err != nil {
		t.Fatal(err)
	}
	// "-u" would expose blocks of the backing file that the disk has cleared.
	if !h.called("qemu-img rebase -f qcow2 -F qcow2 -b /pool/web.antes " + paths[d.Source]) {
		t.Errorf("calls: %v", h.calls)
	}
}

func TestCopyFailsWhenTheJobDoes(t *testing.T) {
	for name, tc := range map[string]struct {
		host *fakeHost
		want string
	}{
		"no space":      {&fakeHost{completed: "Job type:         Failed      \nOperation:        Backup      \nError message:    No space left on device\n"}, "No space left on device"},
		"VM stopped":    {&fakeHost{gone: true, completed: "Job type:         Cancelled   \nOperation:        Backup      \n"}, "stopped"},
		"no record":     {&fakeHost{completed: "Job type:         None        \n"}, "does not say"},
		"other's stats": {&fakeHost{completed: "Job type:         Completed   \nOperation:        Snapshot    \n"}, "does not say"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, d := testDisk(t)
			_, remove, err := testLive(tc.host, 1<<40).Copy(context.Background(), testVM, []LiveDisk{d}, dir, nil)
			remove()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCopyNeedsRoom(t *testing.T) {
	dir, d := testDisk(t)
	// 1 MiB for the copy, as much for the archive, and the margin.
	need := int64(2<<20 + spaceMargin)
	h := &fakeHost{completed: completedOK}
	if _, _, err := testLive(h, need-1).Copy(context.Background(), testVM, []LiveDisk{d}, dir, nil); !errors.Is(err, ErrNoSpace) {
		t.Errorf("err = %v", err)
	}
	if h.called("backup-begin") {
		t.Error("started without room")
	}
	_, remove, err := testLive(h, need).Copy(context.Background(), testVM, []LiveDisk{d}, dir, nil)
	remove()
	if err != nil {
		t.Error(err)
	}
}

func TestCopyIsCancelled(t *testing.T) {
	dir, d := testDisk(t)
	ctx, cancel := context.WithCancel(context.Background())
	h := &fakeHost{polls: 1 << 30, onBegin: cancel}
	_, remove, err := testLive(h, 1<<40).Copy(ctx, testVM, []LiveDisk{d}, dir, nil)
	remove()
	if !errors.Is(err, context.Canceled) || !h.called("domjobabort "+testVM) {
		t.Errorf("err = %v, calls %v", err, h.calls)
	}

	// The guest did not thaw in time: what was started must not go on.
	h = &fakeHost{polls: 5}
	_, remove, err = testLive(h, 1<<40).Copy(context.Background(), testVM, []LiveDisk{d}, dir, func(start func() error) error {
		return errors.Join(start(), errors.New("thaw failed"))
	})
	remove()
	if err == nil || !h.called("domjobabort") {
		t.Errorf("err = %v, calls %v", err, h.calls)
	}
}

func TestCopyRefusesUnknownFormats(t *testing.T) {
	dir, d := testDisk(t)
	d.Format = "" // probing it could follow a header the guest wrote
	h := &fakeHost{}
	if _, _, err := testLive(h, 1<<40).Copy(context.Background(), testVM, []LiveDisk{d}, dir, nil); err == nil || len(h.calls) != 0 {
		t.Errorf("err = %v, calls %v", err, h.calls)
	}
}

func TestRemoveLeftovers(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, StagingPrefix+hostTag()+"-"+testVM+"-0011aabb-vda")
	others := filepath.Join(dir, StagingPrefix+"00000000-"+testVM+"-0011aabb-vda")
	disk := filepath.Join(dir, "web.qcow2")
	for _, p := range []string{mine, others, disk} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := &fakeHost{polls: 1}
	testLive(h, 0).RemoveLeftovers([]string{dir})
	if !h.called("domjobabort " + testVM) {
		t.Errorf("calls: %v", h.calls)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 2 || left[0].Name() != filepath.Base(others) {
		t.Errorf("left: %v", left)
	}
}

func TestFlattenLeavesRoomAndNothingBehind(t *testing.T) {
	dir, d := testDisk(t)
	h := &fakeHost{}
	if _, err := testLive(h, spaceMargin).Flatten(context.Background(), testVM, d.Source, "qcow2", dir, "", false); !errors.Is(err, ErrNoSpace) || h.called("convert") {
		t.Fatalf("no room: %v, %v", err, h.calls)
	}
	p, err := testLive(h, spaceMargin+1<<20).Flatten(context.Background(), testVM, d.Source, "qcow2", dir, "", false)
	if err != nil || filepath.Dir(p) != dir || !strings.HasPrefix(filepath.Base(p), StagingPrefix) {
		t.Fatalf("%q, %v", p, err)
	}
	if !h.called("qemu-img convert -U -f qcow2 -O qcow2 -- " + d.Source + " " + p) {
		t.Errorf("calls: %v", h.calls)
	}
}
