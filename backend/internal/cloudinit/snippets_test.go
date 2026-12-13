package cloudinit

import (
	"strings"
	"testing"
	"testing/synctest"
)

func TestSnippetsBuiltinPresets(t *testing.T) {
	dir := t.TempDir()
	store, err := NewSnippetStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	list := store.List()
	if len(list) < 7 {
		t.Fatalf("expected at least 7 built-in presets, got %d", len(list))
	}
	docker, ok := store.Get("preset-docker")
	if !ok || !docker.IsPreset {
		t.Fatalf("expected preset-docker to exist and be marked as preset")
	}
	if !strings.Contains(docker.Content, "docker-ce") {
		t.Errorf("expected docker-ce in preset-docker content, got:\n%s", docker.Content)
	}
	nginx, ok := store.Get("preset-nginx")
	if !ok || !nginx.IsPreset {
		t.Fatalf("expected preset-nginx to exist and be marked as preset")
	}
	if !strings.Contains(nginx.Content, "nginx") {
		t.Errorf("expected nginx in preset-nginx content, got:\n%s", nginx.Content)
	}
	wireguard, ok := store.Get("preset-wireguard")
	if !ok || !wireguard.IsPreset {
		t.Fatalf("expected preset-wireguard to exist and be marked as preset")
	}
	if !strings.Contains(wireguard.Content, "wireguard") {
		t.Errorf("expected wireguard in preset-wireguard content, got:\n%s", wireguard.Content)
	}
}

func TestSnippetsCustomCRUD(t *testing.T) {
	dir := t.TempDir()
	store, err := NewSnippetStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	sn, err := store.Create(Snippet{
		Name:    "Custom Script",
		Type:    "user-data",
		Content: "#cloud-config\nruncmd:\n  - echo hello\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sn.ID == "" {
		t.Fatal("expected generated ID")
	}
	fetched, ok := store.Get(sn.ID)
	if !ok || fetched.Name != "Custom Script" {
		t.Fatalf("expected to fetch created snippet, got %+v", fetched)
	}

	// Update
	updated, err := store.Update(Snippet{
		ID:      sn.ID,
		Name:    "Updated Script",
		Content: "#cloud-config\nruncmd:\n  - echo updated\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Updated Script" {
		t.Errorf("expected updated name, got %s", updated.Name)
	}

	// Persistence across re-open
	store2, err := NewSnippetStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	fetched2, ok := store2.Get(sn.ID)
	if !ok || fetched2.Name != "Updated Script" {
		t.Fatalf("snippet failed to persist across re-open: %+v", fetched2)
	}

	// Delete
	if err := store.Delete(sn.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get(sn.ID); ok {
		t.Fatal("expected snippet to be deleted")
	}
}

func TestCannotMutatePresetSnippets(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewSnippetStore(dir)
	_, err := store.Update(Snippet{ID: "preset-docker", Name: "Hacked"})
	if err == nil {
		t.Fatal("expected error when trying to update preset snippet")
	}
	err = store.Delete("preset-docker")
	if err == nil {
		t.Fatal("expected error when trying to delete preset snippet")
	}
}

func TestExpandTemplate(t *testing.T) {
	raw := "User is {{ .VM.User }} on host {{ .VM.Hostname }} with IP {{ .VM.IP }}"
	var vars TemplateVars
	vars.VM.User = "ubuntu"
	vars.VM.Hostname = "srv-01"
	vars.VM.IP = "192.168.50.50"

	expanded, err := ExpandTemplate(raw, vars)
	if err != nil {
		t.Fatal(err)
	}
	expected := "User is ubuntu on host srv-01 with IP 192.168.50.50"
	if expanded != expected {
		t.Errorf("got %q, want %q", expanded, expected)
	}
}

func TestExpandTemplateRestricted(t *testing.T) {
	var vars TemplateVars
	vars.Host.DNS = "dns"
	vars.VM.User = "{{ .Host.DNS }}"
	vars.Extra = map[string]any{"nested": map[string]any{"count": float64(42), "enabled": true}}
	raw := "{{ .VM.User }} {{ .Host.DNS }} {{ .Extra.nested.count }}/{{ .Extra.nested.enabled }} {{ .Extra.missing }}"
	want := "{{ .Host.DNS }} dns 42/true <no value>"
	if got, err := ExpandTemplate(raw, vars); got != want || err != nil {
		t.Fatalf("ExpandTemplate = %q, %v; want %q", got, err, want)
	}
	for _, raw := range []string{
		`{{ printf "%s" .VM.User }}`,
		`{{ $user := .VM.User }}`,
		`{{ range .Extra }}{{ . }}{{ end }}`,
		`{{ .Extra.nested }}`,
		`{{ .VM.Unknown }}`,
		`{{ .VM.User`,
	} {
		if got, err := ExpandTemplate(raw, vars); err == nil || got != "" {
			t.Errorf("expected a rejected template with no partial output for %q", raw)
		}
	}
}

func TestExpandTemplateSizeLimits(t *testing.T) {
	var vars TemplateVars
	vars.VM.User = strings.Repeat("x", MaxTemplateBytes/2)
	for _, tc := range []struct {
		name, raw string
		wantErr   bool
	}{
		{"source at limit", strings.Repeat("x", MaxTemplateBytes), false},
		{"source over limit", strings.Repeat("x", MaxTemplateBytes+1), true},
		{"output at limit", strings.Repeat("{{ .VM.User }}", 2), false},
		{"output over limit", strings.Repeat("{{ .VM.User }}", 2) + "x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExpandTemplate(tc.raw, vars)
			if tc.wantErr {
				if err == nil || got != "" {
					t.Fatal("expected rejection with no partial output")
				}
			} else if err != nil || len(got) != MaxTemplateBytes {
				t.Fatalf("rendered %d bytes: %v", len(got), err)
			}
		})
	}
}

func TestBuildUserDataWithCustomContent(t *testing.T) {
	cfg := Config{
		CustomUserData: "#cloud-config\nruncmd:\n  - echo direct\n",
	}
	ud := BuildUserData(cfg)
	if !strings.Contains(ud, "echo direct") {
		t.Errorf("custom user-data missing from output:\n%s", ud)
	}

	// With user and custom data
	cfg2 := Config{
		User:           "demo",
		Password:       "secret123",
		CustomUserData: "runcmd:\n  - systemctl restart myapp\n",
	}
	ud2 := BuildUserData(cfg2)
	if !strings.Contains(ud2, "users:\n  - name: demo") || !strings.Contains(ud2, "systemctl restart myapp") {
		t.Errorf("merged user-data malformed:\n%s", ud2)
	}
}

func TestSnippetIDsWithFrozenClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, err := NewSnippetStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		seen := make(map[string]bool)
		for _, name := range []string{"first", "second", "third"} {
			sn, err := store.Create(Snippet{Name: name, Content: "#cloud-config"})
			if err != nil {
				t.Fatal(err)
			}
			if sn.ID == "" || seen[sn.ID] {
				t.Fatalf("invalid generated ID %q", sn.ID)
			}
			seen[sn.ID] = true
			if _, err := store.Create(sn); err == nil {
				t.Fatal("accepted a duplicate explicit ID")
			}
		}
	})
}
