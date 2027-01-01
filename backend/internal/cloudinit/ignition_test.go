package cloudinit

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestIgnitionUserData(t *testing.T) {
	doc, err := ignitionUserData(Config{
		User: "ana", Password: "una-clave-larga", SSHKey: "ssh-ed25519 AAAA x", Hostname: "nodo", SudoNoPassword: true,
		MACs:     []string{"52:54:00:00:00:01"},
		Networks: []NetworkConfig{{IPv4: "192.0.2.5/24", Gateway4: "192.0.2.1", DNS: []string{"192.0.2.1"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Ignition struct{ Version string }
		Passwd   struct{ Users []ignUser }
		Storage  struct{ Files []ignFile }
	}
	if err := json.Unmarshal([]byte(doc), &got); err != nil {
		t.Fatal(err)
	}
	if got.Ignition.Version == "" || len(got.Passwd.Users) != 1 || got.Passwd.Users[0].Name != "ana" ||
		!strings.HasPrefix(got.Passwd.Users[0].PasswordHash, "$6$") || len(got.Passwd.Users[0].SSHKeys) != 1 {
		t.Fatalf("unexpected document: %s", doc)
	}
	files := map[string]string{}
	for _, f := range got.Storage.Files {
		b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(f.Contents["source"], "data:;base64,"))
		if err != nil {
			t.Fatal(err)
		}
		files[f.Path] = string(b)
	}
	if files["/etc/hostname"] != "nodo\n" || files["/etc/sudoers.d/90-webkvm"] != "ana ALL=(ALL) NOPASSWD:ALL\n" {
		t.Fatalf("files = %v", files)
	}
	if n := files["/etc/systemd/network/10-webkvm-0.network"]; !strings.Contains(n, "MACAddress=52:54:00:00:00:01") || !strings.Contains(n, "Address=192.0.2.5/24") || !strings.Contains(n, "Gateway=192.0.2.1") {
		t.Fatalf("network = %q", n)
	}
}

func TestIgnitionCustomDocument(t *testing.T) {
	if _, err := ignitionUserData(Config{User: "ana", CustomUserData: "#cloud-config\npackages: [vim]\n"}); err == nil {
		t.Fatal("cloud-config must be refused, Flatcar would ignore it")
	}
	const own = `{"ignition":{"version":"3.3.0"}}`
	if doc, err := ignitionUserData(Config{User: "ana", CustomUserData: own}); err != nil || strings.TrimSpace(doc) != own {
		t.Fatalf("doc = %q, err = %v", doc, err)
	}
	// The check before the deploy must let it through.
	if err := (Config{User: "ana", CustomUserData: own}).CheckUserData(); err != nil {
		t.Fatalf("CheckUserData = %v", err)
	}
}
