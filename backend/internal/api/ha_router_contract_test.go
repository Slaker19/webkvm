package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/auth"
	"webkvm/internal/config"
	"webkvm/internal/configstore"
	"webkvm/internal/ha"
	"webkvm/internal/models"
	"webkvm/internal/sysutil"
	"webkvm/internal/user"
)

func newHAContractRouter(t *testing.T, runner sysutil.CommandRunner, clusterHA bool) (*chi.Mux, *configstore.Store, string, string) {
	t.Helper()
	dir := t.TempDir()

	prevRunner := sysutil.DefaultRunner
	prevPVE := pveEnvTweak
	prevSvc := clusterServicesRunnerTweak
	prevCluster := clusterEnvTweak
	t.Cleanup(func() {
		sysutil.DefaultRunner = prevRunner
		pveEnvTweak = prevPVE
		clusterServicesRunnerTweak = prevSvc
		clusterEnvTweak = prevCluster
	})

	sysutil.DefaultRunner = runner
	clusterServicesRunnerTweak = nil

	settings := mustSettings(t, dir)
	if clusterHA {
		if _, failed, err := settings.SetMany(map[string]any{"modules.cluster_ha": true}); err != nil || len(failed) > 0 {
			t.Fatalf("enable modules.cluster_ha: %v %v", err, failed)
		}
	}

	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	us, err := user.NewStore(dir)
	if err != nil {
		t.Fatalf("user store: %v", err)
	}
	if _, err := us.Create(models.CreateUserRequest{
		Username: "haadmin",
		Password: "Str0ng-Pass#2026",
		Role:     models.RoleAdmin,
	}); err != nil {
		t.Fatalf("create admin user: %v", err)
	}

	authMgr := auth.NewManager("ha-router-contract-test-secret", nil)
	t.Cleanup(authMgr.Close)
	token, _, err := authMgr.GenerateToken("haadmin", models.RoleAdmin)
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}

	r := NewRouter(
		&config.Config{DataDir: dir},
		nil, nil, authMgr, nil, nil, nil, us, nil,
		nil, nil, nil, settings, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil,
	)
	return r, settings, dir, token
}

func doAuthRequest(t *testing.T, handler http.Handler, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertOnlyReadOnlyServiceProbes(t *testing.T, cmds []string) {
	t.Helper()
	for _, cmd := range cmds {
		if cmd != "systemctl is-active corosync" && cmd != "systemctl is-active pacemaker" {
			t.Fatalf("unexpected cluster command executed: %q (all: %v)", cmd, cmds)
		}
	}
}

func TestRouter_DisableHAModule_PutAndPostAckContract(t *testing.T) {
	activePacemaker := func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" && len(args) == 2 && args[0] == "is-active" {
			if args[1] == "pacemaker" {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), errors.New("exit 3")
		}
		return nil, errors.New("unexpected command")
	}

	for _, method := range []string{http.MethodPut, http.MethodPost} {
		t.Run(method+" requires ack when pacemaker active and persists when acked", func(t *testing.T) {
			runner := newRecordingRunner(activePacemaker)
			r, settings, dir, token := newHAContractRouter(t, runner, true)

			for _, body := range []string{"", `{}`, `{"acknowledgePacemakerRunning":false}`} {
				before := len(runner.Commands())
				rec := doAuthRequest(t, r, token, method, "/api/modules/ha/disable", body)
				var resp map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode 409 response: %v (body=%s)", err, rec.Body.String())
				}
				if rec.Code != http.StatusConflict || resp["code"] != CodePacemakerRunning || resp["error"] != pacemakerRunningMessage {
					t.Fatalf("%s body=%q -> %d %s", method, body, rec.Code, rec.Body.String())
				}
				if !settings.GetBool("modules.cluster_ha") {
					t.Fatalf("%s body=%q mutated modules.cluster_ha to false on 409", method, body)
				}
				reloaded, err := configstore.New(dir, configstore.DefaultSchema())
				if err != nil {
					t.Fatalf("reload configstore: %v", err)
				}
				if !reloaded.GetBool("modules.cluster_ha") {
					t.Fatalf("%s body=%q persisted false on 409", method, body)
				}
				assertOnlyReadOnlyServiceProbes(t, runner.Commands()[before:])
			}

			beforeAck := len(runner.Commands())
			rec := doAuthRequest(t, r, token, method, "/api/modules/ha/disable", `{"acknowledgePacemakerRunning":true}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s acked -> %d %s", method, rec.Code, rec.Body.String())
			}
			var okResp map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &okResp); err != nil {
				t.Fatalf("decode 200 response: %v", err)
			}
			if len(okResp) != 1 || okResp["enabled"] != false {
				t.Fatalf("%s acked body = %#v, want {\"enabled\":false}", method, okResp)
			}
			if settings.GetBool("modules.cluster_ha") {
				t.Fatal("modules.cluster_ha stayed true after acknowledged disable")
			}
			reloaded, err := configstore.New(dir, configstore.DefaultSchema())
			if err != nil {
				t.Fatalf("reload configstore: %v", err)
			}
			if reloaded.GetBool("modules.cluster_ha") {
				t.Fatal("modules.cluster_ha was not persisted as false on disk")
			}
			if cmds := runner.Commands()[beforeAck:]; len(cmds) != 0 {
				t.Fatalf("acknowledged disable must execute zero commands, ran: %v", cmds)
			}

			// Confirm the router's requireClusterHA gate observes the disabled state.
			gated := doAuthRequest(t, r, token, http.MethodGet, "/api/ha/readiness", "")
			if gated.Code != http.StatusNotFound {
				t.Fatalf("GET /api/ha/readiness after disable = %d %s, want 404", gated.Code, gated.Body.String())
			}
		})
	}
}

func TestRouter_PutSettings_ClusterHADisableAckContract(t *testing.T) {
	runner := newRecordingRunner(func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" && len(args) == 2 && args[0] == "is-active" {
			if args[1] == "pacemaker" {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), errors.New("exit 3")
		}
		return nil, errors.New("unexpected command")
	})
	r, settings, dir, token := newHAContractRouter(t, runner, true)

	// Without ack: 409 PACEMAKER_RUNNING, setting stays true in memory and on disk.
	rec := doAuthRequest(t, r, token, http.MethodPut, "/api/settings", `{"values":{"modules.cluster_ha":false}}`)
	var errResp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode 409 response: %v (body=%s)", err, rec.Body.String())
	}
	if rec.Code != http.StatusConflict || errResp["code"] != CodePacemakerRunning || errResp["error"] != pacemakerRunningMessage {
		t.Fatalf("PUT /api/settings without ack = %d %s", rec.Code, rec.Body.String())
	}
	if !settings.GetBool("modules.cluster_ha") {
		t.Fatal("modules.cluster_ha mutated on 409")
	}
	reloaded, err := configstore.New(dir, configstore.DefaultSchema())
	if err != nil {
		t.Fatalf("reload configstore: %v", err)
	}
	if !reloaded.GetBool("modules.cluster_ha") {
		t.Fatal("modules.cluster_ha mutated on disk on 409")
	}
	assertOnlyReadOnlyServiceProbes(t, runner.Commands())

	// With ack: 200 OK, persisted false on disk, zero cluster commands executed.
	beforeAck := len(runner.Commands())
	rec = doAuthRequest(t, r, token, http.MethodPut, "/api/settings", `{"values":{"modules.cluster_ha":false},"acknowledgePacemakerRunning":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings with ack = %d %s", rec.Code, rec.Body.String())
	}
	if settings.GetBool("modules.cluster_ha") {
		t.Fatal("modules.cluster_ha stayed true in memory after acknowledged PUT /api/settings")
	}
	reloaded, err = configstore.New(dir, configstore.DefaultSchema())
	if err != nil {
		t.Fatalf("reload configstore: %v", err)
	}
	if reloaded.GetBool("modules.cluster_ha") {
		t.Fatal("modules.cluster_ha stayed true on disk after acknowledged PUT /api/settings")
	}
	if cmds := runner.Commands()[beforeAck:]; len(cmds) != 0 {
		t.Fatalf("acknowledged PUT /api/settings executed commands: %v", cmds)
	}
}

func TestRouter_HAMutationRoutes_RefuseProxmoxManaged(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mounts    string
		missingFS bool
	}{
		{name: "pve mount live", mounts: "/dev/fuse /etc/pve fuse rw 0 0\n"},
		{name: "detection error fails closed", missingFS: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := newRecordingRunner(func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name {
				case "dpkg-query":
					return []byte("install ok installed"), nil
				case "systemctl":
					return []byte("inactive\n"), errors.New("exit 3")
				default:
					return nil, errors.New("unexpected command")
				}
			})
			r, _, _, token := newHAContractRouter(t, runner, true)

			pveDir := t.TempDir()
			mounts := filepath.Join(pveDir, "proc-mounts")
			if !tc.missingFS {
				if err := os.WriteFile(mounts, []byte(tc.mounts), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pveEnvTweak = func(e ha.PVEEnv) ha.PVEEnv {
				e.ProcMounts = mounts
				e.PVEMountPoint = "/etc/pve"
				e.PVECorosync = filepath.Join(pveDir, "etc", "pve", "corosync.conf")
				e.CorosyncConf = filepath.Join(pveDir, "etc", "corosync", "corosync.conf")
				e.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
				e.Runner = runner
				return e
			}

			confirmedSetup := strings.Replace(planBody, "{", `{"confirm":true,`, 1)
			guardedRoutes := []struct {
				method, path, body string
			}{
				{http.MethodPost, "/api/modules/ha/preflight", `{}`},
				{http.MethodPost, "/api/modules/ha/install", `{}`},
				{http.MethodPost, "/api/modules/ha/verify", ""},
				{http.MethodPost, "/api/modules/ha/enable", ""},
				{http.MethodPost, "/api/modules/ha/uninstall", `{"confirm":true}`},
				{http.MethodPost, "/api/modules/ha/cluster/plan", planBody},
				{http.MethodPost, "/api/modules/ha/cluster/setup", confirmedSetup},
				{http.MethodPost, "/api/modules/ha/cluster/auth", `{"host":"n3","password":"secret"}`},
				{http.MethodPost, "/api/modules/ha/cluster/nodes", `{"host":"n3","address":"10.0.0.3"}`},
				{http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3"}`},
				{http.MethodPost, "/api/ha/fencing/test", `{"node":"n2","confirm":"FENCE n2"}`},
				{http.MethodPost, "/api/ha/nodes/n2/standby", ""},
				{http.MethodPost, "/api/ha/nodes/n2/unstandby", ""},
				{http.MethodPost, "/api/ha/workloads/bulk", `{"action":"enable","items":[{"kind":"kvm","name":"web"}]}`},
				{http.MethodPost, "/api/ha/workloads/kvm/web/enable", `{}`},
				{http.MethodDelete, "/api/ha/workloads/kvm/web", ""},
				{http.MethodPut, "/api/ha/workloads/kvm/web/placement", `{"allowed_nodes":["n1","n2"]}`},
				{http.MethodPost, "/api/ha/workloads/kvm/web/move", `{"node":"n2"}`},
				{http.MethodPost, "/api/ha/workloads/kvm/web/clear-failcount", ""},
				{http.MethodPost, "/api/ha/workloads/kvm/web/maintenance", `{"action":"begin"}`},
				{http.MethodPost, "/api/ha/released/web/restore", `{"confirm":"web"}`},
				{http.MethodDelete, "/api/ha/released/web?confirm=web", ""},
			}

			for _, rt := range guardedRoutes {
				rec := doAuthRequest(t, r, token, rt.method, rt.path, rt.body)
				var resp map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("%s %s decode error: %v (body=%s)", rt.method, rt.path, err, rec.Body.String())
				}
				if rec.Code != http.StatusConflict || resp["code"] != ha.CodeProxmoxManaged || resp["error"] != ha.ProxmoxManagedMessage {
					t.Fatalf("%s %s = %d %s, want 409 %s", rt.method, rt.path, rec.Code, rec.Body.String(), ha.CodeProxmoxManaged)
				}
			}

			for _, cmd := range runner.Commands() {
				if !strings.HasPrefix(cmd, "dpkg-query ") &&
					!strings.HasPrefix(cmd, "systemctl is-active ") &&
					cmd != "cat /etc/os-release" {
					t.Fatalf("unexpected command executed on PVE-managed host: %q", cmd)
				}
			}
		})
	}
}
