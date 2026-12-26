package backupstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"webkvm/internal/sysutil"
)

func pbsCommand(t Target, timeout time.Duration, args ...string) ([]byte, error) {
	if err := validatePBS(&t); err != nil {
		return nil, err
	}
	args = append(args, "--repository", t.Repository)
	if t.Namespace != "" {
		args = append(args, "--ns", t.Namespace)
	}
	if t.AuthID != "" {
		args = append(args, "--auth-id", t.AuthID)
	}
	c := pbsClient{repository: t.Repository, password: t.Secret.Password, fingerprint: t.Fingerprint, namespace: t.Namespace, authID: t.AuthID}
	return c.run(timeout, args...)
}

func pbsSnapshot(id string, epoch int64) string {
	return "host/" + id + "/" + time.Unix(epoch, 0).UTC().Format(time.RFC3339)
}

func pbsArchiveName(suffix string) string {
	return "webkvm-" + strings.ReplaceAll(suffix, ".", "-") + ".pxar"
}

func pbsKeyFile(parent, secret string) (string, func(), error) {
	key, err := os.CreateTemp(parent, ".pbs-key-")
	if err != nil {
		return "", nil, errors.New("cannot create PBS key file")
	}
	cleanup := func() { _ = os.Remove(key.Name()) }
	if _, err := key.WriteString(secret); err != nil {
		_ = key.Close()
		cleanup()
		return "", nil, errors.New("cannot write PBS key file")
	}
	if err := key.Close(); err != nil {
		cleanup()
		return "", nil, errors.New("cannot close PBS key file")
	}
	return key.Name(), cleanup, nil
}

func pbsUploadRun(t Target, stagingDir string, files []JobFile) (int64, error) {
	if err := validatePBS(&t); err != nil {
		return 0, err
	}
	var suffix string
	var size int64
	for _, file := range files {
		s := runSuffixFromFilename(file.Filename)
		if s == "" || (suffix != "" && s != suffix) || file.Size < 0 {
			return 0, errors.New("invalid PBS backup run files")
		}
		suffix = s
		size += file.Size
	}
	if suffix == "" {
		return 0, errors.New("empty PBS backup run")
	}
	epoch := time.Now().UTC().Unix()
	archive := pbsArchiveName(suffix)
	args := []string{"backup", archive + ":" + stagingDir, "--backup-type", "host", "--backup-id", t.BackupID, "--backup-time", strconv.FormatInt(epoch, 10)}
	if t.Secret.EncryptionKey == "" {
		args = append(args, "--crypt-mode", "none")
	} else {
		key, cleanup, err := pbsKeyFile(filepath.Dir(stagingDir), t.Secret.EncryptionKey)
		if err != nil {
			return 0, err
		}
		defer cleanup()
		args = append(args, "--keyfile", key)
	}
	if _, err := pbsCommand(t, sysutil.DiskTimeout, args...); err != nil {
		return 0, err
	}
	if _, err := pbsCommand(t, 60*time.Second, "snapshot", "notes", "update", pbsSnapshot(t.BackupID, epoch), "webkvm-run="+suffix); err != nil {
		return 0, err
	}
	return size, nil
}

func pbsRestoreRun(t Target, suffix, destDir string) ([]string, error) {
	if !isRunSuffix(suffix) {
		return nil, errors.New("invalid PBS run suffix")
	}
	entries, err := pbsEntries(t)
	if err != nil {
		return nil, err
	}
	var snapshot string
	for _, entry := range entries {
		if runSuffixFromFilename(entry.file.Filename) == suffix {
			if snapshot != "" {
				return nil, errors.New("multiple PBS snapshots match run")
			}
			if err := os.MkdirAll(destDir, 0700); err != nil {
				return nil, err
			}
			if err := checkSpace(destDir, entry.file.Size); err != nil {
				return nil, err
			}
			snapshot = entry.snapshot
		}
	}
	if snapshot == "" {
		return nil, errors.New("pbs run not found")
	}
	restore := func(secret string) error {
		args := []string{"restore", snapshot, pbsArchiveName(suffix), destDir}
		if secret != "" {
			key, cleanup, err := pbsKeyFile(filepath.Dir(destDir), secret)
			if err != nil {
				return err
			}
			defer cleanup()
			args = append(args, "--keyfile", key)
		}
		_, err := pbsCommand(t, sysutil.DiskTimeout, args...)
		return err
	}
	err = restore(t.Secret.EncryptionKey)
	for _, old := range t.Secret.PreviousKeys {
		if err == nil {
			break
		}
		if restore(old) == nil {
			err = nil
		}
	}
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(destDir)
	if err != nil {
		return nil, errors.New("cannot read PBS restore staging")
	}
	var picks []string
	for _, file := range files {
		if file.Type().IsRegular() && ValidBackupFilename(file.Name()) && runSuffixFromFilename(file.Name()) == suffix {
			picks = append(picks, file.Name())
		}
	}
	if len(picks) == 0 {
		return nil, errors.New("PBS restore contains no matching backup files")
	}
	return picks, nil
}

// pbsPicksForRestore maps the synthetic filenames the PBS listing exposes
// (one per snapshot: webkvm-pbs-<run>.pxar) back to the files actually
// extracted from that snapshot. Filtering by run suffix also keeps a
// restore from silently picking up files of another run.
func pbsPicksForRestore(picks, requested []string) ([]string, error) {
	if len(requested) == 0 {
		return picks, nil
	}
	want := make(map[string]bool, len(requested))
	for _, name := range requested {
		suffix := runSuffixFromFilename(name)
		if suffix == "" {
			return nil, fmt.Errorf("PBS restore file not found: %s", name)
		}
		want[suffix] = true
	}
	out := make([]string, 0, len(picks))
	for _, p := range picks {
		if want[runSuffixFromFilename(p)] {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("PBS restore file not found: %s", requested[0])
	}
	return out, nil
}

// StagePBSRun downloads a PBS snapshot into a private temporary directory.
func StagePBSRun(t Target, suffix, dataDir string) (string, []string, func(), error) {
	parent := filepath.Join(dataDir, stagingName)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", nil, nil, err
	}
	dir, err := os.MkdirTemp(parent, "pbs-")
	if err != nil {
		return "", nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	picks, err := pbsRestoreRun(t, suffix, dir)
	if err != nil {
		cleanup()
		return "", nil, nil, err
	}
	return dir, picks, cleanup, nil
}

// RunSuffixFromFilename extracts the run identifier from a backup filename.
func RunSuffixFromFilename(name string) string { return runSuffixFromFilename(name) }

type pbsSnapshotInfo struct {
	BackupTime int64  `json:"backup-time"`
	Time       int64  `json:"time"`
	Size       int64  `json:"size"`
	Comment    string `json:"comment"`
}

type pbsEntry struct {
	file     BackupFile
	snapshot string
}

func pbsEntries(t Target) ([]pbsEntry, error) {
	if err := validatePBS(&t); err != nil {
		return nil, err
	}
	out, err := pbsCommand(t, 60*time.Second, "snapshot", "list", "host/"+t.BackupID, "--output-format", "json")
	if err != nil {
		return nil, err
	}
	var snapshots []pbsSnapshotInfo
	if err := json.Unmarshal(out, &snapshots); err != nil {
		return nil, errors.New("invalid PBS snapshot list")
	}
	entries := make([]pbsEntry, 0, len(snapshots))
	for _, snapshot := range snapshots {
		epoch := snapshot.BackupTime
		if epoch == 0 {
			epoch = snapshot.Time
		}
		if epoch <= 0 || snapshot.Size < 0 {
			return nil, errors.New("invalid PBS snapshot metadata")
		}
		path := pbsSnapshot(t.BackupID, epoch)
		note := snapshot.Comment
		if note == "" {
			data, err := pbsCommand(t, 60*time.Second, "snapshot", "notes", "show", path)
			if err != nil {
				return nil, err
			}
			note = string(data)
		}
		name := "pbs-unknown-" + strconv.FormatInt(epoch, 10)
		for _, line := range strings.Split(note, "\n") {
			suffix, ok := strings.CutPrefix(strings.TrimSpace(line), "webkvm-run=")
			if ok && isRunSuffix(suffix) {
				name = "webkvm-pbs-" + suffix + ".pxar"
				break
			}
		}
		entries = append(entries, pbsEntry{file: BackupFile{TargetID: t.ID, Filename: name, Size: snapshot.Size, Modified: time.Unix(epoch, 0).UTC()}, snapshot: path})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].file.Modified.After(entries[j].file.Modified) })
	return entries, nil
}

func pbsList(t Target) ([]BackupFile, error) {
	entries, err := pbsEntries(t)
	if err != nil {
		return nil, err
	}
	files := make([]BackupFile, 0, len(entries))
	for _, entry := range entries {
		files = append(files, entry.file)
	}
	return files, nil
}

func pbsDelete(t Target, snapshot string) error {
	_, err := pbsCommand(t, 30*time.Minute, "snapshot", "forget", snapshot)
	return err
}

func pbsDeleteRun(t Target, suffix string) (int, error) {
	entries, err := pbsEntries(t)
	if err != nil {
		return 0, err
	}
	var match string
	for _, entry := range entries {
		if runSuffixFromFilename(entry.file.Filename) == suffix {
			if match != "" {
				return 0, fmt.Errorf("multiple PBS snapshots match run %s", suffix)
			}
			match = entry.snapshot
		}
	}
	if match == "" {
		slog.Warn("pbs_run_not_found", "target", t.ID, "run", suffix)
		return 0, nil
	}
	if err := pbsDelete(t, match); err != nil {
		return 0, err
	}
	return 1, nil
}
