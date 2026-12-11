package ha

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"webkvm/internal/netguard"
)

// ProtectClusterJail reconciles the local jail with the configured cluster members.
func ProtectClusterJail(ctx context.Context, path string, jail *netguard.Jail) error {
	nodes, _, err := readCorosyncNodes(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, node := range nodes {
		if node.Addr == "" {
			continue
		}
		ips := []string{node.Addr}
		if net.ParseIP(node.Addr) == nil {
			ips, err = net.DefaultResolver.LookupHost(ctx, node.Addr)
			if err != nil {
				errs = append(errs, fmt.Errorf("resolve cluster node %s: %w", node.Name, err))
				continue
			}
		}
		for _, ip := range ips {
			if net.ParseIP(ip) == nil {
				continue
			}
			if jail.IsBanned(ip) {
				if err := jail.Unban(ip); err != nil {
					errs = append(errs, err)
					continue
				}
			}
			if !jail.IsAllowedPublic(ip) {
				if err := jail.AddWhitelist(ip, "HA cluster node "+node.Name); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// WatchClusterJail reconciles at startup and when cluster membership changes.
func WatchClusterJail(ctx context.Context, path string, jail *netguard.Jail, report func(error)) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := ProtectClusterJail(probe, path, jail)
		cancel()
		if err != nil && report != nil {
			report(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
