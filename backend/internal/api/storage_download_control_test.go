package api

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestPausableReaderPausesResumesAndCancels(t *testing.T) {
	ctl := registerDownloadControl("pause-resume")
	defer dropDownloadControl("pause-resume")
	r := &pausableReader{r: strings.NewReader("hello"), ctl: ctl}

	ctl.pause()
	buf := make([]byte, 5)
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(r, buf)
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("read returned while paused: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	ctl.resume()
	if err := <-done; err != nil {
		t.Fatalf("read after resume: %v", err)
	}
	if string(buf) != "hello" {
		t.Fatalf("got %q", buf)
	}

	cancelCtl := registerDownloadControl("cancel")
	defer dropDownloadControl("cancel")
	blocked := &pausableReader{r: strings.NewReader("x"), ctl: cancelCtl}
	cancelCtl.pause()
	cancelCtl.cancel()
	_, err := blocked.Read(make([]byte, 1))
	if !errors.Is(err, errDownloadCancelled) {
		t.Fatalf("expected errDownloadCancelled, got %v", err)
	}
}
