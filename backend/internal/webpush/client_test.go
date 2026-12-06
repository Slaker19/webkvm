package webpush

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"testing"
)

func TestPushClientBlocksPrivateDestinations(t *testing.T) {
	client := newPushClient()
	transport := client.Transport.(*http.Transport)
	for _, addr := range []string{"127.0.0.1:443", "10.0.0.1:443", "172.16.0.1:443", "192.168.1.1:443", "169.254.169.254:443", "[::1]:443", "[fc00::1]:443", "[::ffff:127.0.0.1]:443"} {
		t.Run(addr, func(t *testing.T) {
			conn, err := transport.DialContext(context.Background(), "tcp", addr)
			if conn != nil {
				conn.Close()
			}
			if err == nil {
				t.Fatal("connection to restricted destination succeeded")
			}
		})
	}
	if blockedPushIP(net.ParseIP("8.8.8.8")) || blockedPushIP(net.ParseIP("2606:4700:4700::1111")) {
		t.Fatal("public address blocked")
	}
	if err := client.CheckRedirect(&http.Request{URL: &url.URL{Scheme: "http", Host: "example.com"}}, nil); err == nil {
		t.Fatal("insecure redirect allowed")
	}
}
