package tokens

import (
	"slices"
	"testing"
)

func TestTokenAllows(t *testing.T) {
	for _, tc := range []struct {
		scopes       []string
		method, path string
		want         bool
	}{
		{nil, "DELETE", "/api/users/ana", true},
		{[]string{""}, "DELETE", "/api/users/ana", true}, // accepted by older versions as no scope
		{[]string{"*"}, "DELETE", "/api/users/ana", true},
		{[]string{"future"}, "GET", "/api/vms", false},
		{[]string{"power"}, "POST", "/api/vms/web/start", true},
		{[]string{"power"}, "GET", "/api/vms/", true},
		{[]string{"power"}, "DELETE", "/api/vms/web", false},
		{[]string{"power"}, "POST", "/api/vms/web/start/x", false},
		{[]string{"power"}, "POST", "/api/vms//start", false},
		{[]string{"power"}, "POST", "/api/vms/a%2Fstart", false},
		{[]string{"power", "backup"}, "POST", "/api/backup/targets/t1/run", true},
		{[]string{"backup"}, "DELETE", "/api/backup/targets/t1/files/x", false},
		{[]string{"read"}, "GET", "/api/storage/pools/breakdown", true},
		{[]string{"read"}, "GET", "/api/storage", true},
		{[]string{"read"}, "GET", "/api/storage//x", false},
		{[]string{"read"}, "GET", "/api/storagex", false},
		{[]string{"read"}, "GET", "/api/vms/web/vnc", false},
		{[]string{"read"}, "GET", "/api/host/terminal", false},
		{[]string{"read"}, "POST", "/api/vms", false},
		{[]string{"metrics"}, "GET", "/api/vms/web", false},
		{[]string{"vms"}, "GET", "/api/vms/web/export", false},
		{[]string{"vms"}, "POST", "/api/tokens", false},
	} {
		if got := (Token{Scopes: tc.scopes}).Allows(tc.method, tc.path); got != tc.want {
			t.Errorf("%v %s %s = %v", tc.scopes, tc.method, tc.path, got)
		}
	}
}

func TestNormalizeScopes(t *testing.T) {
	got, err := NormalizeScopes([]string{" Read", "", "read", "power"})
	if err != nil || !slices.Equal(got, []string{"read", "power"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range [][]string{{"admin"}, {"*", "read"}} {
		if _, err := NormalizeScopes(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
