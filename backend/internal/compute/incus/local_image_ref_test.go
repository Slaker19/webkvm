package incus

import (
	"errors"
	"testing"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

type localImageStub struct {
	incus.InstanceServer
	alias *api.ImageAliasesEntry
	img   *api.Image
}

func (s localImageStub) GetImageAlias(name string) (*api.ImageAliasesEntry, string, error) {
	if s.alias != nil && s.alias.Name == name {
		return s.alias, "etag", nil
	}
	return nil, "", errors.New("not found")
}

func (s localImageStub) GetImage(fp string) (*api.Image, string, error) {
	if s.img != nil && (s.img.Fingerprint == fp || fp == s.img.Fingerprint[:12]) {
		return s.img, "etag", nil
	}
	return nil, "", errors.New("not found")
}

func TestLocalImageByBareRef(t *testing.T) {
	fp := "ae7da6d77a92abcdef0123456789abcdef0123456789abcdef0123456789abcd"
	b := &IncusBackend{client: localImageStub{
		alias: &api.ImageAliasesEntry{Name: "qa", ImageAliasesEntryPut: api.ImageAliasesEntryPut{Target: fp}},
		img:   &api.Image{Fingerprint: fp},
	}}
	if got, ok, err := b.localImageByBareRef("qa"); err != nil || !ok || got != fp {
		t.Fatalf("alias qa -> %q %v %v", got, ok, err)
	}
	if got, ok, err := b.localImageByBareRef(fp[:12]); err != nil || !ok || got != fp {
		t.Fatalf("short fingerprint -> %q %v %v", got, ok, err)
	}
	if _, ok, err := b.localImageByBareRef("images:alpine/3.24"); err != nil || ok {
		t.Fatalf("remote ref must not resolve locally: ok=%v err=%v", ok, err)
	}
	if _, ok, err := b.localImageByBareRef("missing"); err == nil || ok {
		t.Fatalf("missing local alias must error: ok=%v err=%v", ok, err)
	}
}
