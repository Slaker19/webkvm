package backupstore

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pbsTestSuffix = "20261210T123456.123456789Z-abcdef"

func fakePBS(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "client")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBKVM_PBS_CLIENT", path)
	log := filepath.Join(dir, "log")
	t.Setenv("PBS_TEST_LOG", log)
	// PBS_* is deliberately scrubbed by the client.
	t.Setenv("TEST_PBS_LOG", log)
	return log
}

func TestPBSUploadRun(t *testing.T) {
	log := fakePBS(t, `
printf '%s\n' "$@" >> "$TEST_PBS_LOG"
if [ "$1" = backup ]; then
  while [ "$#" -gt 0 ]; do
    if [ "$1" = --keyfile ]; then
      shift
      stat -c '%a' "$1" > "$TEST_PBS_LOG.mode"
      printf '%s' "$1" > "$TEST_PBS_LOG.keypath"
      [ "$(cat "$1")" = 'private-key' ] || exit 3
    fi
    shift
  done
fi
`)
	dir := filepath.Join(t.TempDir(), "staging")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := Target{Repository: "user@pbs@host:store", BackupID: "webkvm", Secret: TargetSecret{Password: "password-secret"}}
	files := []JobFile{{Filename: "webkvm-host-" + pbsTestSuffix + "-config.tar.zst", Size: 42}}
	for _, key := range []string{"", "private-key"} {
		target.Secret.EncryptionKey = key
		size, err := pbsUploadRun(target, dir, files)
		if err != nil || size != 42 {
			t.Fatalf("upload: %d %v", size, err)
		}
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"--backup-time", "--backup-id\nwebkvm", "--crypt-mode\nnone", "--keyfile", "snapshot\nnotes\nupdate", "webkvm-run=" + pbsTestSuffix} {
		if !strings.Contains(string(data), part) {
			t.Errorf("missing %q in argv", part)
		}
	}
	if strings.Contains(string(data), "password-secret") || strings.Contains(string(data), "private-key") {
		t.Fatal("secret leaked through argv")
	}
	mode, _ := os.ReadFile(log + ".mode")
	keypath, _ := os.ReadFile(log + ".keypath")
	if strings.TrimSpace(string(mode)) != "600" || len(keypath) == 0 {
		t.Fatal("key file permissions/path incorrect")
	}
	if _, err := os.Stat(string(keypath)); !os.IsNotExist(err) {
		t.Fatal("key file was not removed")
	}
}

func TestPBSListAndDelete(t *testing.T) {
	log := fakePBS(t, `
printf '%s\n' "$@" >> "$TEST_PBS_LOG"
if [ "$1 $2" = "snapshot list" ]; then
  printf '[{"backup-time":1700000000,"size":42,"comment":"webkvm-run=20261210T123456.123456789Z-abcdef"},{"backup-time":1700000001,"size":7}]'
fi
if [ "$1 $2 $3" = "snapshot notes show" ]; then printf 'foreign'; fi
`)
	target := Target{Type: TargetPBS, Repository: "user@pbs@host:store", BackupID: "webkvm"}
	files, err := ListBackupsOnTarget(target)
	if err != nil || len(files) != 2 {
		t.Fatalf("list: %+v %v", files, err)
	}
	if runSuffixFromFilename(files[0].Filename) != "" || runSuffixFromFilename(files[1].Filename) != pbsTestSuffix || files[1].Size != 42 {
		t.Fatalf("unexpected files: %+v", files)
	}
	n, err := DeleteBackupRun(target, pbsTestSuffix)
	if err != nil || n != 1 {
		t.Fatalf("delete: %d %v", n, err)
	}
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), "snapshot\nforget\nhost/webkvm/2023-11-14T22:13:20Z") {
		t.Fatal("incorrect snapshot deleted")
	}
}

func TestPBSJobFailurePreservesStaging(t *testing.T) {
	fakePBS(t, "printf '%s' \"$PBS_PASSWORD\" >&2\nexit 17\n")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	target, err := s.CreateTargetOpts("pbs", "", TargetPBS, "", nil, TargetOptions{Repository: "user@pbs@host:store", Password: "password-secret"})
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunnerWithConfig(s, dir, func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100} }, stubVMSource(nil), nil, nil, nil, discardLogger())
	job, err := r.RunOnce(context.Background(), target.ID, "")
	if err == nil || job.Status != "error" || strings.Contains(job.Error, "password-secret") || !strings.Contains(job.Error, "17") {
		t.Fatalf("unexpected job: %+v, %v", job, err)
	}
	staging, err := os.ReadDir(filepath.Join(dir, "backup-staging"))
	if err != nil || len(staging) != 1 {
		t.Fatalf("staging not preserved: %v %v", staging, err)
	}
}

func TestPBSUnsupportedOperationsDoNotUseLocalPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "webkvm-config-latest.tar.zst")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	target := Target{Type: TargetPBS, Path: dir}
	if err := DeleteBackupConfig(target); err == nil {
		t.Fatal("PBS config deletion should fail")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("local config was removed")
	}
	if _, err := VerifyBackup(target, "test"); err == nil {
		t.Fatal("PBS verification should fail closed")
	}
}

func TestPBSRestoreRunAndBackup(t *testing.T) {
	dir := t.TempDir()
	filename := "webkvm-host-" + pbsTestSuffix + "-config.tar.gz"
	fixture := filepath.Join(dir, "fixture")
	f, err := os.Create(fixture)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "example.txt", Mode: 0600, Size: 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	log := fakePBS(t, `
printf '%s\n' "$@" >> "$TEST_PBS_LOG"
if [ "$1 $2" = "snapshot list" ]; then
  printf '[{"backup-time":1700000000,"comment":"webkvm-run=20261210T123456.123456789Z-abcdef"}]'
fi
if [ "$1" = restore ]; then
  cp "$TEST_PBS_FIXTURE" "$4/$TEST_PBS_FILENAME"
  while [ "$#" -gt 0 ]; do
    if [ "$1" = --keyfile ]; then
      shift
      [ "$(cat "$1")" = 'private-key' ] || exit 3
      stat -c '%a' "$1" > "$TEST_PBS_LOG.mode"
      printf '%s' "$1" > "$TEST_PBS_LOG.keypath"
    fi
    shift
  done
fi
`)
	t.Setenv("TEST_PBS_FIXTURE", fixture)
	t.Setenv("TEST_PBS_FILENAME", filename)
	target := Target{Type: TargetPBS, Repository: "user@pbs@host:store", BackupID: "webkvm", Secret: TargetSecret{EncryptionKey: "private-key"}}
	stage, picks, cleanup, err := StagePBSRun(target, pbsTestSuffix, dir)
	if err != nil || len(picks) != 1 || picks[0] != filename {
		t.Fatalf("stage %s %v: %v", stage, picks, err)
	}
	cleanup()
	for _, single := range []bool{false, true} {
		var result RestoreResult
		if single {
			result, err = RestoreBackup(context.Background(), target, filename, dir)
		} else {
			result, err = RestoreRun(context.Background(), target, pbsTestSuffix, dir, nil)
		}
		if err != nil || len(result.Files) != 1 {
			t.Fatalf("restore: %+v %v", result, err)
		}
	}
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), "restore\nhost/webkvm/2023-11-14T22:13:20Z\n"+pbsArchiveName(pbsTestSuffix)) {
		t.Fatal("incorrect PBS restore command")
	}
	mode, _ := os.ReadFile(log + ".mode")
	keypath, _ := os.ReadFile(log + ".keypath")
	if strings.TrimSpace(string(mode)) != "600" || len(keypath) == 0 {
		t.Fatal("restore key file permissions/path incorrect")
	}
	if _, err := os.Stat(string(keypath)); !os.IsNotExist(err) {
		t.Fatal("restore key file was not removed")
	}
	if _, err := pbsRestoreRun(target, "20261210T123456.123456789Z-000000", t.TempDir()); err == nil || !strings.Contains(err.Error(), "pbs run not found") {
		t.Fatalf("missing run: %v", err)
	}
}

func TestPBSRetentionKeepsUnknownAndNewest(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	target, err := s.CreateTargetOpts("pbs", "", TargetPBS, "", nil, TargetOptions{Repository: "user@pbs@host:store", Retention: RetentionPolicy{KeepLast: 3}})
	if err != nil {
		t.Fatal(err)
	}
	var records []string
	for i := 1; i <= 5; i++ {
		suffix := fmt.Sprintf("20261210T123456.123456789Z-%06x", i)
		if err := s.recordRunScope(target.ID, suffix, ""); err != nil {
			t.Fatal(err)
		}
		records = append(records, fmt.Sprintf(`{"backup-time":%d,"comment":"webkvm-run=%s"}`, 1700000000+i, suffix))
	}
	records = append(records, `{"backup-time":1700000006,"comment":"foreign"}`)
	t.Setenv("TEST_PBS_LIST", "["+strings.Join(records, ",")+"]")
	log := fakePBS(t, `
printf '%s\n' "$@" >> "$TEST_PBS_LOG"
if [ "$1 $2" = "snapshot list" ]; then printf '%s' "$TEST_PBS_LIST"; fi
`)
	removed, err := ApplyRetention(s, target)
	if err != nil || removed != 2 {
		t.Fatalf("retention: %d %v", removed, err)
	}
	out, _ := os.ReadFile(log)
	if strings.Count(string(out), "forget\n") != 2 || strings.Contains(string(out), "prune") ||
		!strings.Contains(string(out), "host/webkvm/2023-11-14T22:13:21Z") ||
		!strings.Contains(string(out), "host/webkvm/2023-11-14T22:13:22Z") ||
		strings.Contains(string(out), "forget\nhost/webkvm/2023-11-14T22:13:26Z") {
		t.Fatalf("unexpected PBS deletions: %s", out)
	}
}

// The PBS listing exposes one synthetic name per snapshot
// (webkvm-pbs-<run>.pxar); a restore asks for that name but the extracted
// files carry the normal run names.
func TestPBSPicksForRestore(t *testing.T) {
	run := "20261211T014625.217769780Z-8bb412a9ebbd"
	other := "20261210T101010.000000001Z-aaaaaaaaaaaa"
	picks := []string{
		"webkvm-webkvm-" + run + "-au-pbs-ct.tar.zst",
		"webkvm-webkvm-" + run + "-config.tar.zst",
	}
	got, err := pbsPicksForRestore(picks, []string{"webkvm-pbs-" + run + ".pxar"})
	if err != nil {
		t.Fatalf("synthetic name rejected: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want both files of the run, got %v", got)
	}

	if got, err := pbsPicksForRestore(picks, nil); err != nil || len(got) != 2 {
		t.Fatalf("empty request must keep every pick: %v %v", got, err)
	}

	if _, err := pbsPicksForRestore(picks, []string{"webkvm-pbs-" + other + ".pxar"}); err == nil {
		t.Fatal("a run that was not extracted must be rejected")
	}

	if _, err := pbsPicksForRestore(picks, []string{"../etc/passwd"}); err == nil {
		t.Fatal("a name without a run suffix must be rejected")
	}
}
