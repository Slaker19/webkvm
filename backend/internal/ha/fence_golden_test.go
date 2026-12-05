package ha

import (
	"strings"
	"testing"
)

// C5 golden test: the exact commands FencePVECommands generates for a fixed
// configuration. Label: "generated, not tested". This pins the text; it does
// not prove that fence_pve fences anything. Argument names change between
// fence_pve versions: check them with `fence_pve -o metadata` before trusting.
func TestFencePVECommandsGolden(t *testing.T) {
	cfg := basePVEConfig("https://10.10.10.1:8006")
	commands, _, err := FencePVECommands(cfg, []string{"webkvm-1", "webkvm-2"})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"pcs property set stonith-enabled=true",
		"pcs stonith create fence-pve fence_pve ip='10.10.10.1' ipport='8006' pve_node='pve1' token_id='root@pam!webkvm' token_secret='<PVE_TOKEN_SECRET>' pcmk_host_map='webkvm-1:100,webkvm-2:101'",
		"pcs stonith config fence-pve",
		"pcs stonith history show",
	}, "\n")
	if got := strings.Join(commands, "\n"); got != want {
		t.Fatalf("generated fence_pve commands changed.\nwant:\n%s\ngot:\n%s", want, got)
	}
}
