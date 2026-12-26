package sysutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

const (
	defaultPTYPromptTimeout  = 15 * time.Second
	defaultPTYOverallTimeout = 45 * time.Second
	ptyPasswordPrompt        = "Password:"
)

// DiskTimeout bounds the work on a whole disk (copy, convert, archive). It is
// there for what hangs: several terabytes take many hours.
const DiskTimeout = 24 * time.Hour

// CommandRunner abstracts host command execution for testability and safety.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	RunWithTimeout(name string, timeout time.Duration, args ...string) ([]byte, error)
}

// InputCommandRunner extends CommandRunner for commands that consume stdin,
// such as a reviewed script sent over SSH.
type InputCommandRunner interface {
	RunInput(ctx context.Context, name string, input []byte, args ...string) ([]byte, error)
}

// PTYCommandRunner extends CommandRunner for interactive commands (such as
// `pcs host auth` in pcs 0.12) that call getpass.getpass() and read from a
// controlling TTY (/dev/tty) rather than piped stdin, without putting secrets
// on argv.
type PTYCommandRunner interface {
	RunPTY(ctx context.Context, name string, input []byte, args ...string) ([]byte, error)
}

// OSCommandRunner executes commands directly on the host system.
type OSCommandRunner struct {
	// PTYPromptTimeout bounds how long RunPTY waits for the literal
	// "Password:" prompt before aborting without sending input.
	// Zero uses defaultPTYPromptTimeout.
	PTYPromptTimeout time.Duration
	// PTYOverallTimeout bounds the full RunPTY execution when ctx has no
	// deadline or has a longer deadline. Zero uses defaultPTYOverallTimeout.
	PTYOverallTimeout time.Duration
}

var DefaultRunner CommandRunner = &OSCommandRunner{}

func (r *OSCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	// All callers pass a hard-coded command
	// name and separate argv entries; this wrapper never invokes a shell.
	cmd := exec.CommandContext(ctx, name, args...)
	return atMost(ctx, cmd, cmd.CombinedOutput)
}

// Stdout runs a command and returns only its standard output, for those whose
// output is parsed.
func Stdout(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return atMost(ctx, cmd, cmd.Output)
}

// killWait is how long a command that was killed may take to be gone.
const killWait = 3 * time.Second

// atMost runs cmd and, once ctx is done, does not wait for it: a process that
// needs a server that is off may not even die when it is killed.
func atMost(ctx context.Context, cmd *exec.Cmd, run func() ([]byte, error)) ([]byte, error) {
	cmd.WaitDelay = killWait
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := run()
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		return r.out, r.err
	case <-ctx.Done():
	}
	var r result
	select {
	case r = <-done:
	case <-time.After(2 * killWait):
		r.err = fmt.Errorf("%s: %w", cmd.Path, ctx.Err())
	}
	if cause := context.Cause(ctx); r.err != nil && !errors.Is(cause, ctx.Err()) {
		r.err = cause
	}
	return r.out, r.err
}

// RunInput runs a command with a byte slice connected to stdin.
func (r *OSCommandRunner) RunInput(ctx context.Context, name string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = bytes.NewReader(input)
	return atMost(ctx, cmd, cmd.CombinedOutput)
}

// RunPTY runs a command inside an isolated pseudo-terminal so getpass.getpass()
// reads from the PTY slave without touching the parent's /dev/tty.
// It waits until the literal "Password:" prompt appears (bounded by
// PTYPromptTimeout and an overall bounded deadline), disables PTY ECHO before
// writing input (appending '\n' if absent), and scrubs the secret from both
// captured output and returned errors.
func (r *OSCommandRunner) RunPTY(ctx context.Context, name string, input []byte, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	overallTimeout := r.PTYOverallTimeout
	if overallTimeout <= 0 {
		overallTimeout = defaultPTYOverallTimeout
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline || r.PTYOverallTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overallTimeout)
		defer cancel()
	}
	promptTimeout := r.PTYPromptTimeout
	if promptTimeout <= 0 {
		promptTimeout = defaultPTYPromptTimeout
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	// All callers pass a hard-coded command
	// name and separate argv entries; this wrapper never invokes a shell.
	cmd := exec.CommandContext(runCtx, name, args...)
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, err
	}
	disablePTYEcho(ptmx)

	var closeOnce sync.Once
	closePTY := func() { closeOnce.Do(func() { _ = ptmx.Close() }) }
	defer closePTY()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-runCtx.Done():
			closePTY()
		case <-done:
		}
	}()

	var payload []byte
	if len(input) > 0 {
		if bytes.HasSuffix(input, []byte("\n")) || bytes.HasSuffix(input, []byte("\r")) {
			payload = make([]byte, len(input))
			copy(payload, input)
		} else {
			payload = make([]byte, len(input)+1)
			copy(payload, input)
			payload[len(input)] = '\n'
		}
		defer clear(payload)
	}
	secret := ptySecret(input)

	var (
		promptHandled  atomic.Bool
		promptTimedOut atomic.Bool
		writeErr       error
	)
	var promptTimer *time.Timer
	if len(payload) > 0 {
		promptTimer = time.AfterFunc(promptTimeout, func() {
			if promptHandled.CompareAndSwap(false, true) {
				promptTimedOut.Store(true)
				cancelRun()
				closePTY()
			}
		})
		defer promptTimer.Stop()
	}

	var out bytes.Buffer
	buf := make([]byte, 1024)
	for {
		n, rerr := ptmx.Read(buf)
		if n > 0 {
			_, _ = out.Write(buf[:n])
			if len(payload) > 0 && !promptHandled.Load() && strings.Contains(out.String(), ptyPasswordPrompt) {
				if promptHandled.CompareAndSwap(false, true) {
					if promptTimer != nil {
						promptTimer.Stop()
					}
					disablePTYEcho(ptmx)
					_, writeErr = ptmx.Write(payload)
				}
			}
		}
		if rerr != nil {
			// On Linux, reading from a PTY master returns EIO once the slave exits.
			if errors.Is(rerr, io.EOF) || strings.Contains(rerr.Error(), "input/output error") {
				break
			}
			break
		}
	}
	waitErr := cmd.Wait()
	scrubbedOut := scrubPTYBytes(out.Bytes(), secret)

	if promptTimedOut.Load() {
		return scrubbedOut, fmt.Errorf("timed out waiting for password prompt: %w", context.DeadlineExceeded)
	}
	if ctx.Err() != nil && waitErr != nil {
		return scrubbedOut, scrubPTYError(fmt.Errorf("%w: %v", ctx.Err(), waitErr), secret)
	}
	if waitErr != nil {
		return scrubbedOut, scrubPTYError(waitErr, secret)
	}
	if writeErr != nil {
		return scrubbedOut, scrubPTYError(writeErr, secret)
	}
	return scrubbedOut, nil
}

func disablePTYEcho(ptmx *os.File) {
	t, err := unix.IoctlGetTermios(int(ptmx.Fd()), unix.TCGETS)
	if err != nil {
		return
	}
	t.Lflag &^= unix.ECHO | unix.ECHOE | unix.ECHOK | unix.ECHONL
	_ = unix.IoctlSetTermios(int(ptmx.Fd()), unix.TCSETS, t)
}

func ptySecret(input []byte) []byte {
	return bytes.TrimRight(input, "\r\n")
}

func scrubPTYBytes(data, secret []byte) []byte {
	if len(secret) == 0 || len(data) == 0 {
		return data
	}
	return bytes.ReplaceAll(data, secret, []byte("[REDACTED]"))
}

func scrubPTYError(err error, secret []byte) error {
	if err == nil || len(secret) == 0 {
		return err
	}
	s := string(secret)
	if !strings.Contains(err.Error(), s) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), s, "[REDACTED]"))
}

func (r *OSCommandRunner) RunWithTimeout(name string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return r.Run(ctx, name, args...)
}

// MockCommandRunner allows simulating command executions in tests.
type MockCommandRunner struct {
	Handler      func(ctx context.Context, name string, args ...string) ([]byte, error)
	InputHandler func(ctx context.Context, name string, input []byte, args ...string) ([]byte, error)
	PTYHandler   func(ctx context.Context, name string, input []byte, args ...string) ([]byte, error)
}

func (m *MockCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if m.Handler != nil {
		return m.Handler(ctx, name, args...)
	}
	return nil, nil
}

func (m *MockCommandRunner) RunInput(ctx context.Context, name string, input []byte, args ...string) ([]byte, error) {
	if m.InputHandler != nil {
		return m.InputHandler(ctx, name, input, args...)
	}
	return m.Run(ctx, name, args...)
}

func (m *MockCommandRunner) RunPTY(ctx context.Context, name string, input []byte, args ...string) ([]byte, error) {
	if m.PTYHandler != nil {
		return m.PTYHandler(ctx, name, input, args...)
	}
	return m.RunInput(ctx, name, input, args...)
}

func (m *MockCommandRunner) RunWithTimeout(name string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return m.Run(ctx, name, args...)
}

// MockRunner is a MockCommandRunner with a registered command response map for testing.
type MockRunner struct {
	MockCommandRunner
	responses map[string][]byte
	errors    map[string]error
}

// NewMockRunner creates a convenient registry-backed MockRunner.
func NewMockRunner() *MockRunner {
	m := &MockRunner{
		responses: make(map[string][]byte),
		errors:    make(map[string]error),
	}
	m.Handler = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if err, ok := m.errors[name]; ok {
			return m.responses[name], err
		}
		return m.responses[name], nil
	}
	return m
}

// Register maps a binary name to a canned output and error response.
func (m *MockRunner) Register(name string, out []byte, err error) {
	m.responses[name] = out
	if err != nil {
		m.errors[name] = err
	}
}
