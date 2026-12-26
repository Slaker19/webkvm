package cloudinit

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func readUserData(t *testing.T, doc string) map[string]any {
	t.Helper()
	if !strings.HasPrefix(doc, "#cloud-config\n") || strings.Count(doc, "#cloud-config") != 1 {
		t.Fatalf("header:\n%s", doc)
	}
	var out map[string]any
	if err := yaml.Unmarshal([]byte(doc), &out); err != nil {
		t.Fatalf("%v\n%s", err, doc)
	}
	return out
}

// Pasted one after the other, only the last "runcmd" and "packages" counted.
func TestSnippetsAndCustomDataAddUp(t *testing.T) {
	cfg := Config{
		User: "ana", Password: "secret1",
		SnippetData: []string{
			"#cloud-config\npackages: [nginx]\nruncmd:\n  - systemctl enable --now nginx\nwrite_files:\n  - path: /etc/a\n    permissions: '0600'\n",
			"#cloud-config\npackages:\n  - htop\nruncmd:\n  - echo two\ntimezone: UTC\n",
		},
		CustomUserData: "#cloud-config\ntimezone: Europe/Madrid\nruncmd:\n  - [sh, -c, \"docker ps --format '{{.Names}}'\"]\n",
	}
	plain := readUserData(t, BuildUserData(Config{User: "ana", Password: "secret1"}))
	doc := BuildUserData(cfg)
	got := readUserData(t, doc)

	generated, _ := plain["runcmd"].([]any)
	runcmd := got["runcmd"].([]any)
	if len(runcmd) != len(generated)+3 {
		t.Fatalf("runcmd: %d of ours, %d in all\n%s", len(generated), len(runcmd), doc)
	}
	last := runcmd[len(runcmd)-1].([]any)
	if runcmd[len(runcmd)-2] != "echo two" || last[2] != "docker ps --format '{{.Names}}'" {
		t.Errorf("order of runcmd: %v", runcmd)
	}
	generatedPkgs, _ := plain["packages"].([]any)
	if pkgs := got["packages"].([]any); len(pkgs) != len(generatedPkgs)+2 {
		t.Errorf("packages: %v", pkgs)
	}
	if got["timezone"] != "Europe/Madrid" {
		t.Errorf("what the operator writes must win: %v", got["timezone"])
	}
	if len(got["users"].([]any)) != len(plain["users"].([]any)) {
		t.Errorf("users: %v", got["users"])
	}
	if !strings.Contains(doc, "permissions: '0600'") {
		t.Errorf("the mode of the file changed:\n%s", doc)
	}
}

// The password of the form turns password access on, and this snippet has to win.
func TestHardenedSnippetClosesPasswordAccess(t *testing.T) {
	for _, s := range builtInPresets {
		cfg := Config{User: "ana", Password: "secret1", SnippetData: []string{s.Content}}
		if err := cfg.CheckUserData(); err != nil {
			t.Errorf("%s: %v", s.ID, err)
		}
		if got := readUserData(t, BuildUserData(cfg)); got["ssh_pwauth"] != (s.ID != "preset-hardened") {
			t.Errorf("%s: ssh_pwauth is %v", s.ID, got["ssh_pwauth"])
		}
	}
}

func TestScriptsRunAtFirstBoot(t *testing.T) {
	for script, shell := range map[string]string{
		"#!/bin/bash\nset -e\necho: 'a'\n":  "bash",
		"#!/bin/sh\necho hello\n":           "sh",
		"apt-get update\napt-get install x": "sh",
	} {
		for _, cfg := range []Config{{CustomUserData: script}, {User: "ana", Password: "secret1", CustomUserData: script}} {
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			runcmd := readUserData(t, BuildUserData(cfg))["runcmd"].([]any)
			last := runcmd[len(runcmd)-1].([]any)
			if last[0] != shell || strings.TrimSpace(last[2].(string)) != strings.TrimSpace(script) {
				t.Errorf("%q: %q", script, last)
			}
		}
	}
}

func TestUserDataThatCannotBeRead(t *testing.T) {
	for _, bad := range []string{"#cloud-config\nruncmd:\n - a\n  b: [", "#cloud-config\njust words"} {
		err := Config{User: "ana", Password: "secret1", CustomUserData: bad}.Validate()
		if err == nil || !strings.Contains(err.Error(), "cloud-config") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := (Config{User: "ana", Password: "secret1", CustomUserData: "#cloud-config\n# nothing yet\n"}).Validate(); err != nil {
		t.Error(err)
	}
}

// A document on its own is not touched, comments included.
func TestCustomDocumentStaysAsWritten(t *testing.T) {
	const doc = "#cloud-config\n# mine\nhostname:   web\n"
	if got := BuildUserData(Config{CustomUserData: doc}); got != doc {
		t.Errorf("got %q", got)
	}
}
