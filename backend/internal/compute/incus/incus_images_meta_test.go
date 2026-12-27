package incus

import (
	"encoding/json"
	"github.com/lxc/incus/v7/shared/api"
	"strings"
	"testing"
)

func TestSimplestreamsCatalogUsesRealAliasesAndContainerRootfs(t *testing.T) {
	raw := `{"products":{"freebsd:15.1:amd64:default+ufs":{"aliases":"freebsd/15.1","versions":{"v":{"items":{"a":{"ftype":"incus.tar.xz"},"b":{"ftype":"disk-kvm.img"}}}}},"gentoo:current:amd64:openrc":{"aliases":"gentoo/current/openrc,gentoo/openrc","versions":{"v":{"items":{"a":{"ftype":"root.tar.xz"}}}}},"gentoo:current:amd64:systemd":{"aliases":"gentoo/current/systemd,gentoo/systemd","versions":{"v":{"items":{"a":{"ftype":"root.tar.xz"}}}}},"centos:10-Stream:amd64:default":{"aliases":"centos/10-Stream/default,centos/10-Stream","versions":{"v":{"items":{"a":{"ftype":"root.tar.xz"}}}}},"ubuntu:noble:amd64:default":{"aliases":"ubuntu/noble/default,ubuntu/noble","versions":{"v":{"items":{"a":{"ftype":"root.tar.xz"}}}}},"gentoo:current:arm64:systemd":{"aliases":"gentoo/systemd","versions":{"v":{"items":{"a":{"ftype":"root.tar.xz"}}}}}}}`
	var doc simplestreamsImagesDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	items := parseSimplestreamsImagesDocForArch(doc, "amd64")
	var allAliases = map[string]bool{"freebsd/15.1": true, "gentoo/current/openrc": true, "gentoo/openrc": true, "gentoo/current/systemd": true, "gentoo/systemd": true, "centos/10-Stream/default": true, "centos/10-Stream": true, "ubuntu/noble/default": true, "ubuntu/noble": true}
	found := map[string]string{}
	for _, it := range items {
		al := strings.TrimPrefix(it.Ref, "images:")
		if it.Ref == al || !allAliases[al] {
			t.Fatalf("ref %q is not one of the published aliases", it.Ref)
		}
		found[al] = it.Ref
	}
	for _, forbidden := range []string{"freebsd/15.1"} {
		for al := range found {
			if strings.HasPrefix(al, forbidden) {
				t.Fatalf("VM-only image leaked into container catalog: %s", al)
			}
		}
	}
	if _, ok := found["centos/10-Stream"]; !ok {
		t.Fatalf("centos case-sensitive alias missing: %+v", found)
	}
	gentooOK := false
	for al := range found {
		if strings.HasPrefix(al, "gentoo/") {
			gentooOK = true
		}
	}
	if !gentooOK {
		t.Fatalf("gentoo container entry missing: %+v", found)
	}
}

func TestMergeLocalImagesNoAliasUsesFingerprintRef(t *testing.T) {
	img := api.Image{Fingerprint: "85b7b4e12ea1abcdef0123456789abcdef0123456789abcdef0123456789abcd", ImagePut: api.ImagePut{Properties: map[string]string{"os": "gentoo", "release": "current"}}}
	out := mergeLocalImages(nil, []api.Image{img})
	if len(out) != 1 || strings.HasPrefix(out[0].Ref, "images:") || !isImageFingerprint(out[0].Ref) {
		t.Fatalf("local image without alias got remote-like ref: %+v", out)
	}
}
