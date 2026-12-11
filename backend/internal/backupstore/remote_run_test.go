package backupstore

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const remoteTestSuffix = "20260625T120000.000000000Z-deadbe"

func TestRemoteUploadCleansPartialRun(t *testing.T) {
	vm1, vm2, config := remoteTestFiles()
	dir := t.TempDir()
	var files []JobFile
	for _, name := range []string{vm1, vm2, config} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, JobFile{Filename: name})
	}
	for _, cleanupFails := range []bool{false, true} {
		other := "another-run"
		remote := map[string]string{other: "keep me"}
		putErr := errors.New("connection dropped after partial upload")
		deleteErr := errors.New("permission denied")
		_, err := uploadRemoteRun(dir, files, func(name string, src *os.File) (int64, error) {
			body, err := io.ReadAll(src)
			if err != nil {
				return 0, err
			}
			if name == vm2 {
				remote[name] = string(body[:1])
				return 1, putErr
			}
			remote[name] = string(body)
			return int64(len(body)), nil
		}, func(name string) error {
			if cleanupFails && name == vm1 {
				return deleteErr
			}
			delete(remote, name)
			return nil
		}, nil)
		if !errors.Is(err, putErr) || errors.Is(err, deleteErr) != cleanupFails {
			t.Fatalf("unexpected upload error: %v", err)
		}
		want := map[string]string{other: "keep me"}
		if cleanupFails {
			want[vm1] = vm1
		}
		if !maps.Equal(remote, want) {
			t.Fatalf("cleanup failed=%t: remote=%v, want %v", cleanupFails, remote, want)
		}
	}
}

func TestRemoteRestoreRequiresEveryIndexedFile(t *testing.T) {
	vm1, vm2, config := remoteTestFiles()
	want := []string{vm1, vm2, config}
	remote := map[string]string{vm1: "disk archive"}
	if picks, err := selectRemoteRestoreFiles(remoteTestSuffix, want, slices.Collect(maps.Keys(remote))); err == nil ||
		!strings.Contains(err.Error(), vm2) || !strings.Contains(err.Error(), config) || len(picks) != 0 {
		t.Fatalf("partial run accepted: %v, %v", picks, err)
	}
	remote[vm2], remote[config] = "disk archive", "config archive"
	remote[strings.Replace(vm1, "-vm1.", "-extra.", 1)] = "unexpected archive with same suffix"
	picks, err := selectRemoteRestoreFiles(remoteTestSuffix, want, slices.Collect(maps.Keys(remote)))
	slices.Sort(want)
	if err != nil || !slices.Equal(picks, want) {
		t.Fatalf("complete run with additional remote file: %v, %v, want %v", picks, err, want)
	}
}

func TestRemoteRunIndexSurvivesReloadWithoutJobHistory(t *testing.T) {
	dir := t.TempDir()
	store := newRetentionTestStore(t, dir)
	target := Target{ID: "remote", Type: TargetS3}
	vm1, vm2, config := remoteTestFiles()
	files := []JobFile{{Filename: vm1}, {Filename: vm2}, {Filename: config}}
	for _, complete := range []bool{false, true} {
		if err := store.recordRemoteRun(target.ID, remoteTestSuffix, files, complete); err != nil {
			t.Fatal(err)
		}
		reopened := newRetentionTestStore(t, dir)
		index, err := reopened.expectedRestoreFiles(target, remoteTestSuffix)
		if err != nil || index.Complete != complete || !slices.Equal(index.Files, []string{vm1, vm2, config}) {
			t.Fatalf("after reopening: index=%+v, err=%v, complete=%t", index, err, complete)
		}
	}
}

func TestRestoreIndexedRunChecksLegacyJobFiles(t *testing.T) {
	dir := t.TempDir()
	store := newRetentionTestStore(t, dir)
	target := Target{ID: "local", Type: TargetLocal, Path: t.TempDir()}
	vm1, vm2, config := remoteTestFiles()
	if err := os.WriteFile(filepath.Join(target.Path, vm1), []byte("not extracted"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := store.RecordJob(Job{TargetID: target.ID, Status: "success",
		Files: []JobFile{{Filename: vm1}, {Filename: vm2}}, Filenames: []string{config}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.RestoreIndexedRun(context.Background(), target, remoteTestSuffix, dir, nil)
	if err == nil || !strings.Contains(err.Error(), vm2) || !strings.Contains(err.Error(), config) || result.Destination != "" {
		t.Fatalf("partial run accepted: %+v, %v", result, err)
	}
}

func remoteTestFiles() (vm1, vm2, config string) {
	prefix := "webkvm-node-" + remoteTestSuffix + "-"
	return prefix + "vm1.tar.zst", prefix + "vm2.tar.zst", prefix + "config.tar.zst"
}
