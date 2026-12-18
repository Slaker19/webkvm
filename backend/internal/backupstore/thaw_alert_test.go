package backupstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"webkvm/internal/models"
)

func TestThawFailureCritical(t *testing.T) {
	r := Runner{logger: discardLogger()}
	r.SetGuestFSFreeze(func(_ string, freeze bool) (int, error) {
		if freeze {
			return 1, nil
		}
		return 0, context.DeadlineExceeded
	})
	count := 0
	r.SetAlertFunc(func(level, subject, msg string) {
		if level == "critical" && strings.Contains(msg, "test-guest") {
			count++
		}
	})
	err := r.withGuestQuiesced(models.VM{ID: "test-guest", State: models.VMStateRunning}, func() error { return nil })
	if count != 1 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("critical alerts=%d err=%v", count, err)
	}
}
