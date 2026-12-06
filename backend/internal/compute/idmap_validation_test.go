package compute

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateRawIDMap_Valid(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "whitespace only", in: "  \n\t ", want: ""},
		{name: "single both", in: "both 1000 1000", want: "both 1000 1000"},
		{name: "multiline normalized", in: "both 1000 1000\r\n\r\n  uid   50-60   500-510 \ngid 100000-110000 10000-20000\n", want: "both 1000 1000\nuid 50-60 500-510\ngid 100000-110000 10000-20000"},
		{name: "zero and single-element range", in: "uid 0-0 100000-100000", want: "uid 0-0 100000-100000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateRawIDMap(tc.in)
			if err != nil {
				t.Fatalf("ValidateRawIDMap(%q) unexpected error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidateRawIDMap_Invalid(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantSub string
	}{
		{name: "too few fields", in: "uid 1000", wantSub: "expected"},
		{name: "too many fields", in: "both 1000 1000 extra", wantSub: "expected"},
		{name: "unknown type", in: "user 1000 1000", wantSub: "invalid raw.idmap type"},
		{name: "non-numeric id", in: "uid root 0", wantSub: "non-negative integer"},
		{name: "negative id", in: "gid -1 1000", wantSub: "non-negative integer"},
		{name: "overflow id", in: "both 4294967295 0", wantSub: "out of valid range"},
		{name: "inverted range", in: "uid 200-100 300-400", wantSub: "must be >= start"},
		{name: "mismatched range sizes", in: "gid 100-110 200-205", wantSub: "does not match"},
		{name: "bad second line", in: "both 1000 1000\nbad 1 1", wantSub: "line 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateRawIDMap(tc.in)
			if err == nil {
				t.Fatalf("expected error for %q, got nil", tc.in)
			}
			if !errors.Is(err, ErrInvalidInput) {
				t.Errorf("error %v does not wrap ErrInvalidInput", err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantSub)) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestValidateContainerMountPath(t *testing.T) {
	if got, err := ValidateContainerMountPath(" /mnt/nfs/ "); err != nil || got != "/mnt/nfs" {
		t.Fatalf("got (%q, %v), want (/mnt/nfs, nil)", got, err)
	}
	for _, bad := range []string{"relative/path", "/", "/mnt/../etc"} {
		if _, err := ValidateContainerMountPath(bad); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("ValidateContainerMountPath(%q) err = %v, want ErrInvalidInput", bad, err)
		}
	}
}
