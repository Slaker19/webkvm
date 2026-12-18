package backupstore

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"syscall"

	"webkvm/internal/sysutil"
)

// Check the filesystem that will actually receive the bytes. This is not a reservation.

func checkSpace(dir string, need int64) error {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return fmt.Errorf("check free space on %s: %w", dir, err)
	}
	if need < 0 || s.Bsize <= 0 {
		return fmt.Errorf("invalid space estimate for %s", dir)
	}
	if (uint64(need)+uint64(s.Bsize)-1)/uint64(s.Bsize) > s.Bavail {
		return fmt.Errorf("%w (%s): need %d, have %d", ErrDiskFull, dir, need, s.Bavail*uint64(s.Bsize))
	}
	return nil
}

func checkSelectedSpace(dir string, picks []string, sizes map[string]int64) error {
	var total int64
	for _, name := range picks {
		n, ok := sizes[name]
		if !ok || n < 0 || total > math.MaxInt64-n {
			return fmt.Errorf("invalid staging size for %s", name)
		}
		total += n
	}
	return checkSpace(dir, total)
}

func checkQCOWSpace(ctx context.Context, r sysutil.CommandRunner, bin, input, dir string) error {
	out, err := r.Run(ctx, bin, "measure", "--output=json", "-f", "qcow2", "-O", "qcow2", "--", input)
	if err != nil {
		return fmt.Errorf("measure qcow2 staging: %w", err)
	}
	var report struct {
		Required int64 `json:"required"`
	}
	if json.Unmarshal(out, &report) != nil || report.Required <= 0 {
		return fmt.Errorf("invalid qcow2 staging estimate")
	}
	return checkSpace(dir, report.Required)
}
