package hainstall

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAgents(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "resource.d", "webkvm")
	if err := writeAgents(dir); err == nil {
		t.Fatal("a node without Pacemaker got its directories")
	}
	if err := os.Mkdir(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	m := &Manager{agentDir: dir}
	m.InstallAgents()
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the agents were installed without the module")
	}
	m.status.State = StateInstalled
	for range 2 { // the second time the old file is replaced
		m.InstallAgents()
		for _, name := range []string{"webkvm", "incus"} {
			want, err := os.ReadFile("../../../packaging/ocf/" + name)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, name)
			got, err := os.ReadFile(path)
			if err != nil || string(got) != string(want) {
				t.Fatalf("%s is not the one of packaging/ocf: %v", name, err)
			}
			if st, _ := os.Stat(path); st.Mode().Perm() != 0o755 {
				t.Fatalf("%s has mode %v", name, st.Mode())
			}
			if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
