package api

import "testing"

func TestIsNewerFixSuffix(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"0.1.12-fix01", "0.1.12", true},
		{"v0.1.12-fix01", "0.1.12", true},
		{"0.1.12-fix02", "0.1.12-fix01", true},
		{"0.1.12-fix01", "0.1.12-fix01", false},
		{"0.1.12", "0.1.12-fix01", false},
		{"0.1.13", "0.1.12-fix01", true},
		{"0.1.12-fix", "0.1.12", true},
		{"v0.1.16", "0.1.16-rc8", true},
		{"v0.1.15-fix02", "0.1.16-rc8", false},
		{"v0.1.16-rc8", "0.1.16", false},
		{"v0.1.16-beta1", "0.1.16-alpha9", true},
		{"v0.1.16-rc.1", "0.1.16-beta9", true},
		{"v0.1.16-rc10", "0.1.16-rc.9", true},
		{"v0.1.16", "0.1.16-rc8-3-gabcdef0", true},
		{"v0.1.16-fix01", "0.1.16-fix01-3-gabcdef0", false},
		{"v0.1.16", "0.1.16+build.2", false},
	}
	for _, tc := range cases {
		if got := isNewer(tc.latest, tc.current); got != tc.want {
			t.Errorf("isNewer(%q,%q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}
