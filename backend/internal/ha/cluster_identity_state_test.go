package ha

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPCSDIdentityStatesLegacyAndMissing(t *testing.T) {
	dir := t.TempDir()
	env := ClusterEnv{DataDir: dir, PcsKnownHosts: filepath.Join(dir, "known-hosts")}
	legacy := []byte(`{"n2":"` + strings.TrimSuffix(strings.Repeat("AB:", 32), ":") + `"}`)
	if err := os.WriteFile(filepath.Join(dir, legacyPCSDPinsFile), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	got := PCSDIdentityStates(env, []string{"n1", "n2"})
	want := map[string]string{"n1": IdentityMissing, "n2": IdentityLegacy}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("states = %v, want %v", got, want)
	}
}

func TestMembershipBlockedByListsEveryNonApprovedHost(t *testing.T) {
	states := map[string]string{"n3": IdentityLegacy, "n1": IdentityApproved, "n2": IdentityMissing}
	got := MembershipBlockedBy(states)
	if !reflect.DeepEqual(got, []string{"n2", "n3"}) {
		t.Fatalf("blocked = %v", got)
	}
	if len(MembershipBlockedBy(map[string]string{"n1": IdentityApproved})) != 0 {
		t.Fatal("all approved must block nothing")
	}
}

func TestPCSDIdentityStatesEmptyHosts(t *testing.T) {
	if got := PCSDIdentityStates(ClusterEnv{}, nil); len(got) != 0 {
		t.Fatalf("no hosts must yield no states: %v", got)
	}
}
