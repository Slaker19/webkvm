package ha

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func selfEnv(name string, addrs []string, err error) ClusterEnv {
	return ClusterEnv{
		Hostname:   func() (string, error) { return name, nil },
		LookupHost: func(context.Context, string) ([]string, error) { return addrs, err },
	}
}

func TestSelfResolutionRoutableAddressPasses(t *testing.T) {
	ok, detail := selfResolutionCheck(context.Background(), selfEnv("n1", []string{"192.168.1.254"}, nil))
	if !ok || !strings.Contains(detail, "192.168.1.254") {
		t.Fatalf("routable address must pass: ok=%v detail=%q", ok, detail)
	}
}

func TestSelfResolutionDebianLoopbackFails(t *testing.T) {
	ok, detail := selfResolutionCheck(context.Background(), selfEnv("zz-livetest-ha5", []string{"127.0.1.1"}, nil))
	if ok {
		t.Fatal("127.0.1.1 only must fail")
	}
	if !strings.Contains(detail, "127.0.1.1") || !strings.Contains(detail, "/etc/hosts") {
		t.Fatalf("detail must name the address and the fix: %q", detail)
	}
}

func TestSelfResolutionLinkLocalOnlyFails(t *testing.T) {
	ok, _ := selfResolutionCheck(context.Background(), selfEnv("n1", []string{"fe80::be24:11ff:fe33:9522"}, nil))
	if ok {
		t.Fatal("link-local only must fail")
	}
}

func TestSelfResolutionMixedPassesWhenOneRoutable(t *testing.T) {
	ok, _ := selfResolutionCheck(context.Background(), selfEnv("n1", []string{"127.0.1.1", "10.0.0.5"}, nil))
	if !ok {
		t.Fatal("a routable address among others must pass")
	}
}

func TestSelfResolutionLookupErrorFails(t *testing.T) {
	ok, detail := selfResolutionCheck(context.Background(), selfEnv("n1", nil, errors.New("no such host")))
	if ok || !strings.Contains(detail, "does not resolve") {
		t.Fatalf("lookup error must fail: ok=%v detail=%q", ok, detail)
	}
}

func TestSelfResolutionUnknownHostnameFails(t *testing.T) {
	env := ClusterEnv{
		Hostname:   func() (string, error) { return "", errors.New("no hostname") },
		LookupHost: func(context.Context, string) ([]string, error) { return []string{"10.0.0.5"}, nil },
	}
	if ok, _ := selfResolutionCheck(context.Background(), env); ok {
		t.Fatal("unknown hostname must fail closed")
	}
}
