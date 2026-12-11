package pve

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Discover scans the local subnets for Proxmox nodes. It is a deliberate
// network scan: the endpoint behind it is admin-only, and an IDS on the LAN
// will see the probes.

// DiscoveredNode is a host answering like a Proxmox node.
type DiscoveredNode struct {
	Address string `json:"address"`
	Version string `json:"version"` // empty when the API keeps it behind a login
	Node    string `json:"node"`
}

const discoverPort = 8006

// Discover probes port 8006 on every /24 around this server's addresses and
// keeps the hosts that answer with a Proxmox version.
func Discover(ctx context.Context, timeout time.Duration) []DiscoveredNode {
	if timeout <= 0 {
		timeout = 400 * time.Millisecond
	}
	candidates := discoveryTargets()
	sem := make(chan struct{}, 64)
	var mu sync.Mutex
	var found []DiscoveredNode
	var wg sync.WaitGroup
	for _, addr := range candidates {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(addr string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			node, ok := probeProxmox(ctx, addr, timeout)
			if !ok {
				return
			}
			mu.Lock()
			found = append(found, node)
			mu.Unlock()
		}(addr)
	}
	wg.Wait()
	sort.Slice(found, func(i, j int) bool { return found[i].Address < found[j].Address })
	return found
}

// discoveryTargets returns the /24 candidates to probe, leaving out this
// server's own IPs and the bridges that only hold containers.
func discoveryTargets() []string {
	own := map[string]bool{}
	var candidates []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 || skipDiscoveryInterface(ifi.Name) {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip4 := ipnet.IP.To4(); ip4 != nil {
				own[ip4.String()] = true
			}
		}
	}
	seen := map[string]bool{}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 || skipDiscoveryInterface(ifi.Name) {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil {
				continue
			}
			for _, host := range subnetHosts(ip4) {
				if own[host] || seen[host] {
					continue
				}
				seen[host] = true
				candidates = append(candidates, host)
			}
		}
	}
	return candidates
}

func skipDiscoveryInterface(name string) bool {
	for _, prefix := range []string{"docker", "veth", "br-", "incus", "lxc", "virbr", "cni", "flannel", "kube"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// subnetHosts returns the usable /24 hosts around ip, without the network and
// broadcast addresses.
func subnetHosts(ip net.IP) []string {
	base := ip.Mask(net.CIDRMask(24, 32)).To4()
	if base == nil {
		return nil
	}
	out := make([]string, 0, 254)
	for last := 1; last <= 254; last++ {
		out = append(out, net.IPv4(base[0], base[1], base[2], byte(last)).String())
	}
	return out
}

// probeProxmox checks that addr serves a Proxmox node on 8006. Since PVE 7 the
// version endpoint answers 401 without a ticket, so detection reads the login
// page, which is anonymous; the version and node name are added when the
// endpoint happens to answer.
func probeProxmox(ctx context.Context, addr string, timeout time.Duration) (DiscoveredNode, bool) {
	port := strconv.Itoa(discoverPort)
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // fingerprint only; the real connection pins the cert
		},
	}
	get := func(path string, timeout time.Duration) ([]byte, int) {
		rctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(rctx, http.MethodGet, "https://"+net.JoinHostPort(addr, port)+path, nil)
		if err != nil {
			return nil, 0
		}
		req.Header.Set("User-Agent", "webkvm-discover")
		resp, err := client.Do(req)
		if err != nil {
			return nil, 0
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return body, resp.StatusCode
	}

	body, status := get("/", 2*time.Second)
	if status != http.StatusOK || !looksLikeProxmox(body) {
		return DiscoveredNode{}, false
	}
	node := DiscoveredNode{Address: addr, Node: nodeNameFromPage(body)}

	// Best effort: some builds expose the version without a ticket. A node
	// that does not answer this endpoint quickly is left without one, so the
	// scan never waits on a login-walled API.
	if raw, code := get("/api2/json/version", 400*time.Millisecond); code == http.StatusOK {
		var payload struct {
			Data struct {
				Version string `json:"version"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &payload) == nil {
			node.Version = payload.Data.Version
		}
	}
	return node, true
}

func looksLikeProxmox(body []byte) bool {
	page := string(body)
	if strings.Contains(page, "Proxmox Virtual Environment") {
		return true
	}
	// The login page always loads the pve2 assets and names the auth cookie.
	return strings.Contains(page, "pve2") && strings.Contains(page, "PVEAuthCookie")
}

// nodeNameFromPage reads the NodeName the login page embeds, so the list can
// show it before any credential exists.
func nodeNameFromPage(body []byte) string {
	page := string(body)
	i := strings.Index(page, "NodeName:")
	if i < 0 {
		return ""
	}
	rest := page[i+len("NodeName:"):]
	start := strings.IndexAny(rest, "\"'")
	if start < 0 {
		return ""
	}
	quote := rest[start]
	end := strings.IndexByte(rest[start+1:], quote)
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[start+1 : start+1+end])
}
