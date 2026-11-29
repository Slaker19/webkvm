package sysutil

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestOSCommandRunner(t *testing.T) {
	runner := &OSCommandRunner{}
	out, err := runner.RunWithTimeout("echo", 1*time.Second, "hello")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(out) != "hello\n" {
		t.Fatalf("expected 'hello\\n', got %q", string(out))
	}
}

func TestOSCommandRunnerInput(t *testing.T) {
	runner := &OSCommandRunner{}
	out, err := runner.RunInput(context.Background(), "cat", []byte("stdin payload"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(out) != "stdin payload" {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestMockCommandRunner(t *testing.T) {
	mock := &MockCommandRunner{
		Handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "smartctl" {
				return []byte(`{"smart_status":{"passed":true}}`), nil
			}
			return nil, errors.New("command not found")
		},
	}

	out, err := mock.Run(context.Background(), "smartctl", "-j")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(out) != `{"smart_status":{"passed":true}}` {
		t.Fatalf("unexpected output: %s", string(out))
	}

	_, err = mock.Run(context.Background(), "unknown")
	if err == nil {
		t.Fatal("expected error for unknown command")
	}
}

func TestMockCommandRunnerInput(t *testing.T) {
	wantInput := []byte("script")
	mock := &MockCommandRunner{
		InputHandler: func(_ context.Context, name string, input []byte, args ...string) ([]byte, error) {
			if name != "ssh" || string(input) != string(wantInput) || len(args) != 1 || args[0] != "user@host" {
				t.Fatalf("unexpected command: %q %q %q", name, input, args)
			}
			return []byte("ok"), nil
		},
	}
	got, err := mock.RunInput(context.Background(), "ssh", wantInput, "user@host")
	if err != nil || string(got) != "ok" {
		t.Fatalf("RunInput() = %q, %v", got, err)
	}
}

func TestMockCommandRunnerPTY(t *testing.T) {
	wantInput := []byte("secret\n")
	mock := &MockCommandRunner{
		PTYHandler: func(_ context.Context, name string, input []byte, args ...string) ([]byte, error) {
			if name != "pcs" || string(input) != string(wantInput) || len(args) != 4 {
				t.Fatalf("unexpected PTY call: %q %q %v", name, input, args)
			}
			return []byte("n1: Authorized\n"), nil
		},
	}
	got, err := mock.RunPTY(context.Background(), "pcs", wantInput, "host", "auth", "-u", "hacluster")
	if err != nil || string(got) != "n1: Authorized\n" {
		t.Fatalf("RunPTY() = %q, %v", got, err)
	}
}

func TestRunPTYHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_PTY_HELPER") != "1" {
		return
	}
	mode := os.Getenv("GO_PTY_MODE")
	switch mode {
	case "slow_prompt", "slow_prompt_echo_on":
		if mode == "slow_prompt_echo_on" {
			if term, err := unix.IoctlGetTermios(0, unix.TCGETS); err == nil {
				term.Lflag |= unix.ECHO
				_ = unix.IoctlSetTermios(0, unix.TCSETS, term)
			}
		}
		time.Sleep(350 * time.Millisecond)
		if pending, err := unix.IoctlGetInt(0, unix.TIOCINQ); err == nil && pending > 0 {
			fmt.Fprintf(os.Stderr, "EARLY_INPUT:%d\n", pending)
			os.Exit(2)
		}
		fmt.Print("Password: ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			fmt.Fprintf(os.Stderr, "READ_ERR:%v\n", err)
			os.Exit(3)
		}
		want := os.Getenv("GO_PTY_EXPECT") + "\n"
		if line != want {
			fmt.Fprintf(os.Stderr, "MISMATCH\n")
			os.Exit(4)
		}
		fmt.Println("n1: Authorized")
		os.Exit(0)

	case "echo_leak_scrub":
		time.Sleep(300 * time.Millisecond)
		fmt.Print("Password: ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			os.Exit(3)
		}
		sec := strings.TrimRight(line, "\r\n")
		fmt.Printf("auth failed for secret=%s\n", sec)
		os.Exit(1)

	case "prompt_timeout", "overall_timeout":
		if mode == "overall_timeout" {
			fmt.Print("Password: ")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		}
		time.Sleep(3 * time.Second)
		os.Exit(0)

	default:
		os.Exit(9)
	}
}

func TestOSCommandRunnerPTY_SlowPromptNoEcho(t *testing.T) {
	secret := "S3cr3t!SlowPrompt"
	for _, mode := range []string{"slow_prompt", "slow_prompt_echo_on"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("GO_WANT_PTY_HELPER", "1")
			t.Setenv("GO_PTY_MODE", mode)
			t.Setenv("GO_PTY_EXPECT", secret)

			runner := &OSCommandRunner{
				PTYPromptTimeout:  2 * time.Second,
				PTYOverallTimeout: 5 * time.Second,
			}
			out, err := runner.RunPTY(context.Background(), os.Args[0], []byte(secret), "-test.run=^TestRunPTYHelperProcess$")
			if err != nil {
				t.Fatalf("RunPTY(%s) unexpected error: %v (out=%q)", mode, err, out)
			}
			if !bytes.Contains(out, []byte("Password:")) || !bytes.Contains(out, []byte("n1: Authorized")) {
				t.Fatalf("RunPTY(%s) missing expected prompt/auth output: %q", mode, out)
			}
			if bytes.Contains(out, []byte(secret)) {
				t.Fatalf("RunPTY(%s) leaked secret in output: %q", mode, out)
			}
			if bytes.Contains(out, []byte("[REDACTED]")) {
				t.Fatalf("RunPTY(%s) expected ECHO disabled (no echo to scrub), got: %q", mode, out)
			}
		})
	}
}

func TestOSCommandRunnerPTY_ScrubsLeakedSecretFromOutput(t *testing.T) {
	secret := "LeakedSecret#99"
	t.Setenv("GO_WANT_PTY_HELPER", "1")
	t.Setenv("GO_PTY_MODE", "echo_leak_scrub")

	runner := &OSCommandRunner{
		PTYPromptTimeout:  2 * time.Second,
		PTYOverallTimeout: 5 * time.Second,
	}
	out, err := runner.RunPTY(context.Background(), os.Args[0], []byte(secret+"\n"), "-test.run=^TestRunPTYHelperProcess$")
	if err == nil {
		t.Fatalf("expected non-nil error, got nil (out=%q)", out)
	}
	if bytes.Contains(out, []byte(secret)) {
		t.Fatalf("secret leaked in output: %q", out)
	}
	if !bytes.Contains(out, []byte("[REDACTED]")) {
		t.Fatalf("expected [REDACTED] in output: %q", out)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("secret leaked in error: %v", err)
	}
}

func TestOSCommandRunnerPTY_PromptTimeoutAndOverallTimeout(t *testing.T) {
	t.Run("prompt_timeout", func(t *testing.T) {
		secret := "NeverSentSecret!"
		t.Setenv("GO_WANT_PTY_HELPER", "1")
		t.Setenv("GO_PTY_MODE", "prompt_timeout")

		runner := &OSCommandRunner{
			PTYPromptTimeout:  120 * time.Millisecond,
			PTYOverallTimeout: 2 * time.Second,
		}
		start := time.Now()
		out, err := runner.RunPTY(context.Background(), os.Args[0], []byte(secret), "-test.run=^TestRunPTYHelperProcess$")
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v (out=%q)", err, out)
		}
		if elapsed > 1*time.Second {
			t.Fatalf("prompt timeout took too long: %v", elapsed)
		}
		if bytes.Contains(out, []byte(secret)) || strings.Contains(err.Error(), secret) {
			t.Fatalf("secret leaked on timeout")
		}
	})

	t.Run("overall_timeout", func(t *testing.T) {
		secret := "OverallTimeoutSecret!"
		t.Setenv("GO_WANT_PTY_HELPER", "1")
		t.Setenv("GO_PTY_MODE", "overall_timeout")

		runner := &OSCommandRunner{
			PTYPromptTimeout:  1 * time.Second,
			PTYOverallTimeout: 180 * time.Millisecond,
		}
		start := time.Now()
		out, err := runner.RunPTY(context.Background(), os.Args[0], []byte(secret), "-test.run=^TestRunPTYHelperProcess$")
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v (out=%q)", err, out)
		}
		if elapsed > 1*time.Second {
			t.Fatalf("overall timeout took too long: %v", elapsed)
		}
		if bytes.Contains(out, []byte(secret)) || strings.Contains(err.Error(), secret) {
			t.Fatalf("secret leaked on overall timeout")
		}
	})
}
