package api

import (
	"net"
	"testing"

	"webkvm/internal/models"
)

func TestSubnetInUse(t *testing.T) {
	old := hostAddresses
	defer func() { hostAddresses = old }()
	hostAddresses = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("192.168.1.10").To4(), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("127.0.0.1").To4(), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP("fd00::1"), Mask: net.CIDRMask(64, 128)},
		}, nil
	}
	nets := []models.Network{
		{Name: "nat1", CIDR: "10.20.0.1/24", Active: true},
		{Name: "stopped", CIDR: "10.30.0.1/24"},
		{Name: "switch", Active: true},
	}
	for cidr, want := range map[string]bool{
		"10.20.0.0/24":     true,
		"10.20.0.128/25":   true,
		"10.0.0.0/8":       true,
		"192.168.0.0/16":   true,
		"192.168.1.0/24":   true,
		"10.21.0.0/24":     false,
		"10.30.0.0/24":     false,
		"192.168.100.0/24": false,
		"fd00:0:0:1::/64":  false,
		"fd00::/64":        true,
		"nonsense":         false,
	} {
		if by, got := subnetInUse(cidr, nets); got != want {
			t.Errorf("%s: in use = %v (%s), want %v", cidr, got, by, want)
		}
	}
}
