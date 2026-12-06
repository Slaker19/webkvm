package compute

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"webkvm/internal/models"
)

type parsedProxyAddr struct {
	proto string
	ip    net.IP
	ports int
}

// ValidateAttachProxyRequest validates an Incus proxy device creation request.
// It enforces supported protocols ("tcp", "udp", "unix"), IPv4/IPv6 addresses,
// ports in 1..65535 (including ranges and comma-separated lists), port count
// parity, and NAT-mode constraints matching Incus's proxy device rules.
func ValidateAttachProxyRequest(req *models.AttachProxyRequest) error {
	if req == nil {
		return fmt.Errorf("%w: proxy request is required", ErrInvalidInput)
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Listen = strings.TrimSpace(req.Listen)
	req.Connect = strings.TrimSpace(req.Connect)

	if req.Name != "" {
		if err := validateProxyDeviceName(req.Name); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
	}
	if req.Listen == "" {
		return fmt.Errorf("%w: listen address is required", ErrInvalidInput)
	}
	if req.Connect == "" {
		return fmt.Errorf("%w: connect address is required", ErrInvalidInput)
	}

	listenAddr, err := parseProxyAddr("listen", req.Listen)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	connectAddr, err := parseProxyAddr("connect", req.Connect)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	if (listenAddr.proto != "unix" && connectAddr.ports > listenAddr.ports) ||
		(listenAddr.proto == "unix" && connectAddr.ports > 1) {
		return fmt.Errorf("%w: mismatch between listen port(s) and connect port(s) count", ErrInvalidInput)
	}

	if req.NAT {
		if listenAddr.proto == "unix" || connectAddr.proto == "unix" || listenAddr.proto != connectAddr.proto {
			return fmt.Errorf("%w: proxying %s <-> %s is not supported when nat=true (must be tcp<->tcp or udp<->udp)", ErrInvalidInput, listenAddr.proto, connectAddr.proto)
		}
		listenV4 := listenAddr.ip.To4() != nil
		connectV4 := connectAddr.ip.To4() != nil
		if listenV4 != connectV4 {
			return fmt.Errorf("%w: cannot mix IPv4 and IPv6 addresses between listen and connect when nat=true", ErrInvalidInput)
		}
	}
	return nil
}

func validateProxyDeviceName(name string) error {
	if name == "." || name == ".." || strings.Contains(name, "..") {
		return fmt.Errorf("invalid proxy device name %q", name)
	}
	if len(name) > 64 {
		return fmt.Errorf("proxy device name %q exceeds 64 characters", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return fmt.Errorf("proxy device name %q contains invalid character %q", name, c)
	}
	return nil
}

func parseProxyAddr(field, raw string) (parsedProxyAddr, error) {
	parts := strings.SplitN(raw, ":", 2)
	if len(parts) != 2 {
		return parsedProxyAddr{}, fmt.Errorf("%s %q must use <protocol>:<address> format", field, raw)
	}
	proto, rest := parts[0], parts[1]
	switch proto {
	case "tcp", "udp", "unix":
	default:
		return parsedProxyAddr{}, fmt.Errorf("unknown %s protocol %q (supported: tcp, udp, unix)", field, proto)
	}
	if rest == "" {
		return parsedProxyAddr{}, fmt.Errorf("%s address is empty", field)
	}
	if proto == "unix" {
		if strings.ContainsAny(rest, " \t\r\n") {
			return parsedProxyAddr{}, fmt.Errorf("%s unix socket path %q must not contain whitespace", field, rest)
		}
		return parsedProxyAddr{proto: proto}, nil
	}

	host, portSpec, err := net.SplitHostPort(rest)
	if err != nil {
		return parsedProxyAddr{}, fmt.Errorf("invalid %s address %q: %w", field, raw, err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return parsedProxyAddr{}, fmt.Errorf("invalid %s IP address %q", field, host)
	}
	if portSpec == "" {
		return parsedProxyAddr{}, fmt.Errorf("%s port is required", field)
	}

	portCount := 0
	for _, seg := range strings.Split(portSpec, ",") {
		if seg == "" {
			return parsedProxyAddr{}, fmt.Errorf("empty port segment in %s %q", field, raw)
		}
		bounds := strings.Split(seg, "-")
		if len(bounds) > 2 {
			return parsedProxyAddr{}, fmt.Errorf("invalid port range %q in %s", seg, field)
		}
		start, err := parseStrictPort(bounds[0])
		if err != nil {
			return parsedProxyAddr{}, fmt.Errorf("invalid %s port %q: %w", field, bounds[0], err)
		}
		if len(bounds) == 1 {
			portCount++
			continue
		}
		end, err := parseStrictPort(bounds[1])
		if err != nil {
			return parsedProxyAddr{}, fmt.Errorf("invalid %s port %q: %w", field, bounds[1], err)
		}
		if end <= start {
			return parsedProxyAddr{}, fmt.Errorf("invalid %s port range %q: end port must be greater than start port", field, seg)
		}
		portCount += end - start + 1
	}

	return parsedProxyAddr{proto: proto, ip: ip, ports: portCount}, nil
}

func parseStrictPort(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty port")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("must be numeric")
		}
	}
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("port %q out of range (1-65535)", s)
	}
	return p, nil
}
