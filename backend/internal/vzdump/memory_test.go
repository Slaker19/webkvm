package vzdump

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Incus stores limits.memory as "512MiB"; exporting uppercased it and
// stripped only "MB", leaving "512MIB" in pct.conf, which the importer (and
// Proxmox) reject. The round trip has to survive its own output.
func TestExportMemoryUnitsRoundTrip(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"512MiB", "memory: 512\n"},
		{"2GiB", "memory: 2048\n"},
		{"1024MB", "memory: 1024\n"},
		{"1TiB", "memory: 1048576\n"},
		{" 768MiB ", "memory: 768\n"},
	} {
		raw := "container:\n  name: ct\n  config:\n    limits.memory: \"" + tc.in + "\"\n"
		var meta incusBackupMeta
		if err := yaml.Unmarshal([]byte(raw), &meta); err != nil {
			t.Fatal(err)
		}
		conf := buildPctConf(meta)
		if !strings.Contains(conf, tc.want) {
			t.Fatalf("limits.memory %q -> missing %q:\n%s", tc.in, tc.want, conf)
		}
		if strings.Contains(conf, "MIB") || strings.Contains(conf, "GIB") {
			t.Fatalf("limits.memory %q leaked a unit into pct.conf:\n%s", tc.in, conf)
		}
	}
}

// An unparsable value keeps the 512 MB default instead of writing junk that
// the importer would reject.
func TestExportMemoryUnparsableKeepsDefault(t *testing.T) {
	raw := "container:\n  name: ct\n  config:\n    limits.memory: \"a lot\"\n"
	var meta incusBackupMeta
	if err := yaml.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatal(err)
	}
	if conf := buildPctConf(meta); !strings.Contains(conf, "memory: 512\n") {
		t.Fatalf("expected the 512 MB default:\n%s", conf)
	}
}
