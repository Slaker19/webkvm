package api

import (
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"webkvm/internal/models"
)

func TestVMListingServesTheLastListWhileLibvirtHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l vmListing
		var calls, hang atomic.Int64
		list := func() ([]models.VM, error) {
			n := calls.Add(1)
			time.Sleep(time.Duration(hang.Load()))
			return []models.VM{{ID: string(rune('a' + n))}}, nil
		}
		get := func(wantID string, wantTook time.Duration) {
			t.Helper()
			start := time.Now()
			vms, err := l.get(list, 5*time.Second)
			if err != nil || len(vms) != 1 || vms[0].ID != wantID || time.Since(start) != wantTook {
				t.Fatalf("got %v, %v after %s; want %s after %s", vms, err, time.Since(start), wantID, wantTook)
			}
			vms[0].ID = "changed by the caller"
		}
		get("b", 0)
		hang.Store(int64(time.Minute))
		get("b", 5*time.Second) // the first page to notice waits
		get("b", 0)             // the others do not, and add no call
		if n := calls.Load(); n != 2 {
			t.Fatalf("%d calls to a hung libvirt", n)
		}
		time.Sleep(2 * time.Minute)
		hang.Store(0)
		get("d", 0)
	})
}

func TestVMListingWithoutAnEarlierListWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l vmListing
		want := errors.New("lost")
		slow := func() ([]models.VM, error) { time.Sleep(20 * time.Second); return nil, want }
		if _, err := l.get(slow, time.Second); !errors.Is(err, want) {
			t.Fatalf("got %v", err)
		}
		start := time.Now()
		hung := func() ([]models.VM, error) { time.Sleep(time.Hour); return nil, nil }
		for range 2 { // the second one does not wait
			if _, err := l.get(hung, time.Second); !errors.Is(err, errListStalled) || time.Since(start) != firstListWait {
				t.Fatalf("got %v after %s", err, time.Since(start))
			}
		}
		time.Sleep(time.Hour)
		if _, err := l.get(func() ([]models.VM, error) { panic("x") }, time.Second); err == nil {
			t.Fatal("a panic was swallowed")
		}
	})
}
