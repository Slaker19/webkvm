package backupstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

type pbsClient struct {
	repository  string
	password    string
	fingerprint string
	namespace   string
	authID      string
}

// TestPBS checks the connection using the supplied, unsaved credentials.
func TestPBS(t Target) (string, error) {
	if err := validatePBS(&t); err != nil {
		return "", err
	}
	c := pbsClient{repository: t.Repository, password: t.Secret.Password, fingerprint: t.Fingerprint, namespace: t.Namespace, authID: t.AuthID}
	args := []string{"snapshot", "list", "host/" + t.BackupID, "--output-format", "json", "--repository", t.Repository}
	if t.Namespace != "" {
		args = append(args, "--ns", t.Namespace)
	}
	if t.AuthID != "" {
		args = append(args, "--auth-id", t.AuthID)
	}
	if _, err := c.run(60*time.Second, args...); err != nil {
		return "", err
	}
	return "PBS connection successful", nil
}

type pbsOutput struct {
	bytes.Buffer
	overflow bool
}

func (b *pbsOutput) Write(p []byte) (int, error) {
	const maxOutput = 8 << 20
	n := len(p)
	if b.Len()+n > maxOutput {
		b.overflow = true
		return n, nil
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}

func (c pbsClient) run(timeout time.Duration, args ...string) ([]byte, error) {
	binary := os.Getenv("WEBKVM_PBS_CLIENT")
	if binary == "" {
		binary = "proxmox-backup-client"
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return nil, errors.New("proxmox-backup-client not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PBS_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	for key, value := range map[string]string{
		"PBS_REPOSITORY": c.repository, "PBS_PASSWORD": c.password,
		"PBS_FINGERPRINT": c.fingerprint, "PBS_NAMESPACE": c.namespace,
		"PBS_AUTH_ID": c.authID,
	} {
		if value != "" {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	var stdout pbsOutput
	cmd.Stdout = &stdout
	err = cmd.Run()
	if err != nil {
		command := "command"
		if len(args) > 0 {
			command = args[0]
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("pbs %s timed out", command)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("pbs %s failed (exit %d)", command, exitErr.ExitCode())
		}
		return nil, fmt.Errorf("pbs %s failed to start", command)
	}
	if stdout.overflow {
		return nil, errors.New("pbs output exceeds limit")
	}
	return stdout.Bytes(), nil
}
