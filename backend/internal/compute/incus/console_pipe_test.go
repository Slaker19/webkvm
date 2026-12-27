package incus

import (
	"io"
	"testing"
	"time"
)

func TestIncusConsoleCommandUsesShFallback(t *testing.T) {
	c := incusConsoleCommand()
	if len(c) != 3 || c[0] != "/bin/sh" || c[1] != "-c" {
		t.Fatalf("command = %v", c)
	}
}

func TestWatchIncusConsoleDoneUnblocksRecv(t *testing.T) {
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	defer stdinR.Close()
	done := make(chan bool)
	watchIncusConsoleDone(done, stdinW, stdoutW)
	close(done) // simulate Incus closing DataDone on shell exit

	got := make(chan error, 1)
	go func() {
		_, err := stdoutR.Read(make([]byte, 64))
		got <- err
	}()
	select {
	case err := <-got:
		if err != io.EOF {
			t.Fatalf("Read error = %v, want EOF", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Recv blocked after exec done closed")
	}
}
