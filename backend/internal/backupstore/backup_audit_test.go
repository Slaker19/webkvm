package backupstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"webkvm/internal/models"
)

func TestRunningVMBackupQuiesce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		freezeErr error
		writeErr  error
		thawErr   error
		calls     []string
	}{
		{name: "agent", calls: []string{"freeze", "write", "thaw"}},
		{name: "no agent", freezeErr: errors.New("agent unavailable"), calls: []string{"freeze", "write"}},
		{name: "write fails", writeErr: io.ErrShortWrite, calls: []string{"freeze", "write", "thaw"}},
		{name: "thaw fails", thawErr: errors.New("guest still frozen"), calls: []string{"freeze", "write", "thaw"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var log bytes.Buffer
			r := Runner{logger: slog.New(slog.NewTextHandler(&log, nil))}
			r.SetGuestFSFreeze(func(id string, freeze bool) (int, error) {
				if id != "guest" {
					t.Fatalf("unexpected VM %q", id)
				}
				if freeze {
					calls = append(calls, "freeze")
					return 1, tc.freezeErr
				}
				calls = append(calls, "thaw")
				return 0, tc.thawErr
			})
			err := r.withGuestQuiesced(models.VM{ID: "guest", State: models.VMStateRunning}, func() error {
				calls = append(calls, "write")
				return tc.writeErr
			})
			if !reflect.DeepEqual(calls, tc.calls) {
				t.Fatalf("calls = %v, want %v", calls, tc.calls)
			}
			if (err != nil) != (tc.writeErr != nil || tc.thawErr != nil) {
				t.Fatalf("unexpected error: %v", err)
			}
			for _, want := range []error{tc.writeErr, tc.thawErr} {
				if want != nil && !errors.Is(err, want) {
					t.Fatalf("error %v does not wrap %v", err, want)
				}
			}
			if tc.freezeErr != nil && !strings.Contains(log.String(), "agent unavailable") {
				t.Fatalf("missing guest-agent warning: %s", log.String())
			}
		})
	}
}

func TestReverifyBackupRejectsChangedBytes(t *testing.T) {
	dir := t.TempDir()
	store, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "local", Path: dir}
	const filename = "backup.tar.gz"
	file := filepath.Join(dir, filename)
	write := func(bytes string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(bytes), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("original bytes")
	if err := store.VerifyAndRecordBackup(tgt, filename); err != nil {
		t.Fatal(err)
	}
	write("original byte!")
	for range 2 {
		err := store.VerifyAndRecordBackup(tgt, filename)
		if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("changed file must fail verification: %v", err)
		}
	}
	write("original")
	if err := store.CheckRestoreChecksum(tgt.ID, filename, file); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("truncated file must fail restore checksum: %v", err)
	}
	write("original bytes")
	if err := store.CheckRestoreChecksum(tgt.ID, filename, file); err != nil {
		t.Fatal(err)
	}
}

// A small zstd payload is buffered until the compressor is closed.
func TestProduceVMArchiveReportsFinalWriteError(t *testing.T) {
	_, err := ProduceVMArchive(context.Background(), VMBackup{
		ID: "guest", DomainXML: "<domain><name>guest</name></domain>",
	}, ProducerOpts{Compression: "zstd", ZstdLevel: 1}, rejectArchiveWrites{})
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("final write must fail the backup, got %v", err)
	}
}

type rejectArchiveWrites struct{}

func (rejectArchiveWrites) Write([]byte) (int, error) { return 0, io.ErrShortWrite }
