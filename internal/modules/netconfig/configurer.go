// Package netconfig statically applies IP/netmask/gateway/DNS/MTU
// configuration to a network interface identified by MAC address. Platform-
// specific implementations are selected at compile time via build tags,
// mirroring internal/modules/diskresize's Resizer pattern.
package netconfig

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/plusclouds/ubuntu-agent/pkg/isoconfig"
)

// Configurer statically applies IP/netmask/gateway/DNS/MTU configuration to
// a network interface identified by MAC address.
type Configurer interface {
	Configure(ctx context.Context, nic isoconfig.VirtualNetworkCard) (*Result, error)
}

// CommandRunner matches *executor.Executor.Execute's signature, letting
// tests inject a fake instead of shelling out for real.
type CommandRunner interface {
	Execute(ctx context.Context, command string, args ...string) (stdout, stderr string, err error)
}

// Result reports the outcome of a Configure call.
type Result struct {
	MACAddr   string   `json:"mac_addr"`
	Interface string   `json:"interface,omitempty"`
	Addresses []string `json:"addresses"`
	Message   string   `json:"message"`
}

// netInterfaces is overridable in tests (net.Interfaces can't be faked
// directly).
var netInterfaces = net.Interfaces

// findInterfaceByMAC returns the OS interface name whose hardware address
// matches mac (case-insensitive), or an error if none is found.
func findInterfaceByMAC(mac string) (string, error) {
	ifaces, err := netInterfaces()
	if err != nil {
		return "", fmt.Errorf("listing network interfaces: %w", err)
	}
	for _, i := range ifaces {
		if strings.EqualFold(i.HardwareAddr.String(), mac) {
			return i.Name, nil
		}
	}
	return "", fmt.Errorf("no interface with MAC %q found", mac)
}

// buildAddresses converts a NIC's ip_list into CIDR address strings. Every
// entry is included, including ones marked is_reserved — the metadata's
// ip_list is treated as the full set of addresses to statically assign to
// this interface.
func buildAddresses(nic isoconfig.VirtualNetworkCard) []string {
	addrs := make([]string, 0, len(nic.IPList.Data))
	for _, ip := range nic.IPList.Data {
		if ip.IPAddr == "" {
			continue
		}
		addrs = append(addrs, ip.IPAddr)
	}
	return addrs
}

// unmanagedReason returns why the agent must leave nic exactly as the guest
// OS has it, or "" when the metadata asks for the NIC to be configured.
//
// An empty ip_list means the platform does not know the NIC's address,
// which is the norm on a customer-owned network whose range the platform
// does not manage. Applying that empty desired state would remove the
// address the customer set inside the guest (and replace its DNS and
// gateway) on every boot, so such a NIC is left alone instead.
func unmanagedReason(nic isoconfig.VirtualNetworkCard) string {
	if nic.Network.Managed != nil && !*nic.Network.Managed {
		return "network is marked as not managed in metadata, leaving the adapter as is"
	}
	if len(buildAddresses(nic)) == 0 {
		return "no addresses in metadata, leaving the adapter as is"
	}
	return ""
}

// unmanagedResult is the Result returned for a NIC that is left alone.
func unmanagedResult(nic isoconfig.VirtualNetworkCard, iface, reason string) *Result {
	return &Result{
		MACAddr:   nic.MACAddr,
		Interface: iface,
		Addresses: []string{},
		Message:   reason,
	}
}

// stripDNSCIDR removes a CIDR suffix (e.g. "/32") from each DNS nameserver
// entry — dns_nameservers entries in the metadata are CIDR-suffixed, but
// nameserver configuration (netplan, Windows DNS client) wants bare
// addresses.
func stripDNSCIDR(nameservers []string) []string {
	out := make([]string, 0, len(nameservers))
	for _, ns := range nameservers {
		if idx := strings.IndexByte(ns, '/'); idx >= 0 {
			ns = ns[:idx]
		}
		if ns != "" {
			out = append(out, ns)
		}
	}
	return out
}
