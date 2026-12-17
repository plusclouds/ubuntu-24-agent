//go:build linux

package netconfig

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"go.uber.org/zap"

	"github.com/plusclouds/ubuntu-agent/pkg/isoconfig"
)

const (
	ifupdownMainFile = "/etc/network/interfaces"
	ifupdownDir      = "/etc/network/interfaces.d"
	sourceLine       = "source /etc/network/interfaces.d/*"
)

// ifupdownConfigurer configures networking on Debian-style hosts that use
// ifupdown (the Debian default) and have no netplan. It writes one file per
// NIC under /etc/network/interfaces.d, disables any other stanza for the same
// interface name, and applies the change with ifdown/ifup.
//
// ifupdown has no MAC matching, so the NIC's current interface name is
// resolved from its MAC at configure time.
type ifupdownConfigurer struct {
	runner   CommandRunner
	logger   *zap.Logger
	mainFile string // overridable in tests
	dir      string // overridable in tests
	// ifaceByMAC resolves a MAC to an interface name. Overridable in tests.
	ifaceByMAC func(mac string) (string, error)
}

func newIfupdownConfigurer(runner CommandRunner, logger *zap.Logger) *ifupdownConfigurer {
	return &ifupdownConfigurer{
		runner:     runner,
		logger:     logger,
		mainFile:   ifupdownMainFile,
		dir:        ifupdownDir,
		ifaceByMAC: findInterfaceByMAC,
	}
}

// New returns a Configurer backed by netplan when it is installed, and by
// ifupdown (/etc/network/interfaces) otherwise, which is the Debian default.
func New(runner CommandRunner, logger *zap.Logger) Configurer {
	if _, err := exec.LookPath("netplan"); err == nil {
		return &linuxConfigurer{runner: runner, logger: logger, dir: netplanDir}
	}
	return newIfupdownConfigurer(runner, logger)
}

var reIfaceName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// validatedNIC holds values re-rendered from parsed form, never raw input.
// Metadata values land in a file whose "up"/"down" lines ifupdown runs as
// root, so anything that is not a well-formed address is rejected rather
// than escaped.
type validatedNIC struct {
	addrs []string // canonical CIDR
	gw    string   // canonical IP or ""
	dns   []string // canonical IPs
}

func validateNIC(iface string, nic isoconfig.VirtualNetworkCard) (*validatedNIC, error) {
	if !reIfaceName.MatchString(iface) {
		return nil, fmt.Errorf("invalid interface name %q", iface)
	}
	v := &validatedNIC{}
	for _, a := range buildAddresses(nic) {
		ip, ipnet, err := net.ParseCIDR(strings.TrimSpace(a))
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", a, err)
		}
		ones, _ := ipnet.Mask.Size()
		v.addrs = append(v.addrs, fmt.Sprintf("%s/%d", ip.String(), ones))
	}
	if gw := nic.Network.Gateway; gw != nil && *gw != "" {
		ip := net.ParseIP(strings.TrimSpace(*gw))
		if ip == nil {
			return nil, fmt.Errorf("invalid gateway %q", *gw)
		}
		v.gw = ip.String()
	}
	for _, d := range stripDNSCIDR(nic.Network.DNSNameservers) {
		ip := net.ParseIP(strings.TrimSpace(d))
		if ip == nil {
			return nil, fmt.Errorf("invalid DNS nameserver %q", d)
		}
		v.dns = append(v.dns, ip.String())
	}
	return v, nil
}

func ifupdownFilePath(dir, mac string) string {
	safe := strings.ReplaceAll(mac, ":", "-")
	// ifupdown only sources names made of [A-Za-z0-9_-], so no extension.
	return filepath.Join(dir, "90-plusclouds-"+safe)
}

// renderIfupdown builds the stanza for iface. The first IPv4 address becomes
// the static address; all others, and every route, are added with "up ip"
// hooks so multiple addresses, IPv6 and /32 addresses with an off-subnet
// gateway (hence "onlink") all work.
func renderIfupdown(iface string, nic isoconfig.VirtualNetworkCard) (string, error) {
	v, err := validateNIC(iface, nic)
	if err != nil {
		return "", err
	}
	addrs := v.addrs

	primary := -1
	for i, a := range addrs {
		if ip, _, err := net.ParseCIDR(a); err == nil && ip.To4() != nil {
			primary = i
			break
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Managed by plusclouds-agent. Do not edit.\nauto %s\n", iface)
	if primary >= 0 {
		fmt.Fprintf(&b, "iface %s inet static\n    address %s\n", iface, addrs[primary])
	} else {
		fmt.Fprintf(&b, "iface %s inet manual\n", iface)
	}
	if nic.Network.MTU > 0 {
		fmt.Fprintf(&b, "    mtu %d\n", nic.Network.MTU)
	}
	for i, a := range addrs {
		if i == primary {
			continue
		}
		fmt.Fprintf(&b, "    up ip addr add %s dev %s\n", a, iface)
		fmt.Fprintf(&b, "    down ip addr del %s dev %s\n", a, iface)
	}
	if v.gw != "" {
		fam := "-4"
		if net.ParseIP(v.gw).To4() == nil {
			fam = "-6"
		}
		fmt.Fprintf(&b, "    up ip %s route replace default via %s dev %s onlink\n", fam, v.gw, iface)
	}
	if len(v.dns) > 0 {
		fmt.Fprintf(&b, "    dns-nameservers %s\n", strings.Join(v.dns, " "))
	}
	return b.String(), nil
}

var ifupdownKeywords = map[string]bool{
	"auto": true, "allow-auto": true, "allow-hotplug": true, "iface": true,
	"mapping": true, "source": true, "source-directory": true,
	"no-auto-down": true, "no-scripts": true,
}

const disabledPrefix = "# plusclouds-disabled: "

// disableIface comments out every ifupdown stanza for iface in content so it
// cannot collide with the stanza we write. It returns the new content and
// whether anything changed. Other interfaces are left alone.
func disableIface(content, iface string) (string, bool) {
	changed := false
	inConflict := false
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if !ifupdownKeywords[f[0]] {
			if inConflict {
				lines[i] = disabledPrefix + line
				changed = true
			}
			continue
		}
		inConflict = false
		switch f[0] {
		case "iface", "mapping":
			if len(f) > 1 && f[1] == iface {
				inConflict = true
				lines[i] = disabledPrefix + line
				changed = true
			}
		case "auto", "allow-auto", "allow-hotplug":
			var keep []string
			for _, n := range f[1:] {
				if n != iface {
					keep = append(keep, n)
				}
			}
			if len(keep) != len(f)-1 {
				changed = true
				if len(keep) == 0 {
					lines[i] = disabledPrefix + line
				} else {
					lines[i] = f[0] + " " + strings.Join(keep, " ")
				}
			}
		}
	}
	return strings.Join(lines, "\n"), changed
}

// disableConflicts runs disableIface over the main file and every other file
// in the interfaces directory. Originals are backed up once as <file>.plusclouds.bak.
func (c *ifupdownConfigurer) disableConflicts(iface, ownFile string) error {
	files := []string{c.mainFile}
	entries, err := os.ReadDir(c.dir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading %q: %w", c.dir, err)
	}
	for _, e := range entries {
		p := filepath.Join(c.dir, e.Name())
		if e.IsDir() || p == ownFile || strings.HasSuffix(p, ".plusclouds.bak") {
			continue
		}
		files = append(files, p)
	}

	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("reading %q: %w", p, err)
		}
		updated, changed := disableIface(string(data), iface)
		if !changed {
			continue
		}
		bak := p + ".plusclouds.bak"
		if _, err := os.Stat(bak); os.IsNotExist(err) {
			if err := os.WriteFile(bak, data, 0644); err != nil {
				return fmt.Errorf("backing up %q: %w", p, err)
			}
		}
		if err := os.WriteFile(p, []byte(updated), 0644); err != nil {
			return fmt.Errorf("writing %q: %w", p, err)
		}
		c.logger.Info("netconfig: disabled conflicting ifupdown stanza", zap.String("file", p), zap.String("iface", iface))
	}
	return nil
}

// ensureSourceLine makes sure the main file includes interfaces.d.
func (c *ifupdownConfigurer) ensureSourceLine() error {
	data, err := os.ReadFile(c.mainFile)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading %q: %w", c.mainFile, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "source" || f[0] == "source-directory") && strings.HasPrefix(f[1], c.dir) {
			return nil
		}
	}
	text := string(data)
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += sourceLine + "\n"
	if err := os.MkdirAll(filepath.Dir(c.mainFile), 0755); err != nil {
		return err
	}
	return os.WriteFile(c.mainFile, []byte(text), 0644)
}

func (c *ifupdownConfigurer) Configure(ctx context.Context, nic isoconfig.VirtualNetworkCard) (*Result, error) {
	if nic.MACAddr == "" {
		return nil, fmt.Errorf("nic.mac_addr is required")
	}
	if reason := unmanagedReason(nic); reason != "" {
		c.logger.Info("netconfig: "+reason, zap.String("mac_addr", nic.MACAddr))
		return unmanagedResult(nic, "", reason), nil
	}
	iface, err := c.ifaceByMAC(nic.MACAddr)
	if err != nil {
		return nil, err
	}

	rendered, err := renderIfupdown(iface, nic)
	if err != nil {
		return nil, fmt.Errorf("rejecting network config: %w", err)
	}
	path := ifupdownFilePath(c.dir, nic.MACAddr)
	addrs := buildAddresses(nic)

	existing, err := os.ReadFile(path)
	if err == nil && string(existing) == rendered {
		return &Result{
			MACAddr:   nic.MACAddr,
			Interface: iface,
			Addresses: addrs,
			Message:   "no change — configuration already applied",
		}, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("reading existing %q: %w", path, err)
	}

	if err := os.MkdirAll(c.dir, 0755); err != nil {
		return nil, fmt.Errorf("creating %q: %w", c.dir, err)
	}
	if err := c.disableConflicts(iface, path); err != nil {
		return nil, err
	}
	if err := c.ensureSourceLine(); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(rendered), 0644); err != nil {
		return nil, fmt.Errorf("writing %q: %w", path, err)
	}

	// ifdown fails harmlessly when the interface was never brought up by
	// ifupdown (e.g. configured by the installer or DHCP elsewhere).
	if _, stderr, err := c.runner.Execute(ctx, "ifdown", "--force", iface); err != nil {
		c.logger.Warn("netconfig: ifdown failed, continuing", zap.String("iface", iface), zap.Error(err), zap.String("stderr", stderr))
	}
	// Drop leftover addresses (DHCP leases, previous static config) so they
	// cannot collide with the new set.
	if _, stderr, err := c.runner.Execute(ctx, "ip", "addr", "flush", "dev", iface); err != nil {
		return nil, fmt.Errorf("ip addr flush failed: %w (stderr: %s)", err, stderr)
	}
	if _, stderr, err := c.runner.Execute(ctx, "ifup", iface); err != nil {
		return nil, fmt.Errorf("ifup %s failed: %w (stderr: %s)", iface, err, stderr)
	}

	if dns := stripDNSCIDR(nic.Network.DNSNameservers); len(dns) > 0 {
		_, e1 := exec.LookPath("resolvconf")
		_, e2 := exec.LookPath("resolvectl")
		if e1 != nil && e2 != nil {
			c.logger.Warn("netconfig: neither resolvconf nor systemd-resolved found; dns-nameservers will not be applied")
		}
	}

	return &Result{
		MACAddr:   nic.MACAddr,
		Interface: iface,
		Addresses: addrs,
		Message:   fmt.Sprintf("applied static configuration to %s via ifupdown", path),
	}, nil
}
