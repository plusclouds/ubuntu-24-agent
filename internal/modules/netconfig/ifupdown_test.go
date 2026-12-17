//go:build linux

package netconfig

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/plusclouds/ubuntu-agent/pkg/isoconfig"
)

func newTestIfupdown(t *testing.T, runner CommandRunner, main string) (*ifupdownConfigurer, string, string) {
	t.Helper()
	root := t.TempDir()
	mainFile := filepath.Join(root, "interfaces")
	dir := filepath.Join(root, "interfaces.d")
	if err := os.WriteFile(mainFile, []byte(main), 0644); err != nil {
		t.Fatal(err)
	}
	c := &ifupdownConfigurer{
		runner:     runner,
		logger:     zap.NewNop(),
		mainFile:   mainFile,
		dir:        dir,
		ifaceByMAC: func(string) (string, error) { return "ens3", nil },
	}
	return c, mainFile, dir
}

func TestRenderIfupdown_PrivateNIC(t *testing.T) {
	got := mustRender(t, "ens3", privateNIC())
	for _, want := range []string{
		"auto ens3\n",
		"iface ens3 inet static\n",
		"    address 10.128.0.1/32\n",
		"    mtu 1500\n",
		"    dns-nameservers 198.51.100.53\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "route") {
		t.Errorf("no gateway set, expected no route:\n%s", got)
	}
}

func TestRenderIfupdown_GatewayAndExtraAddresses(t *testing.T) {
	nic := publicNIC()
	gw := "203.0.113.1"
	nic.Network.Gateway = &gw
	nic.IPList.Data = append(nic.IPList.Data[:1], nic.IPList.Data[0])
	nic.IPList.Data[1].IPAddr = "203.0.113.20/32"

	got := mustRender(t, "ens3", nic)
	if !strings.Contains(got, "up ip -4 route replace default via 203.0.113.1 dev ens3 onlink") {
		t.Errorf("missing onlink default route:\n%s", got)
	}
	if !strings.Contains(got, "up ip addr add 203.0.113.20/32 dev ens3") ||
		!strings.Contains(got, "down ip addr del 203.0.113.20/32 dev ens3") {
		t.Errorf("missing secondary address hooks:\n%s", got)
	}
}

func TestRenderIfupdown_Deterministic(t *testing.T) {
	if mustRender(t, "ens3", publicNIC()) != mustRender(t, "ens3", publicNIC()) {
		t.Error("render not deterministic")
	}
}

func TestDisableIface_CommentsOnlyMatchingStanza(t *testing.T) {
	in := `auto lo
iface lo inet loopback

auto ens3 ens4
allow-hotplug ens3
iface ens3 inet dhcp
    hwaddress ether 02:00:00:00:00:01
iface ens4 inet dhcp
`
	got, changed := disableIface(in, "ens3")
	if !changed {
		t.Fatal("expected change")
	}
	want := `auto lo
iface lo inet loopback

auto ens4
# plusclouds-disabled: allow-hotplug ens3
# plusclouds-disabled: iface ens3 inet dhcp
# plusclouds-disabled:     hwaddress ether 02:00:00:00:00:01
iface ens4 inet dhcp
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, changed := disableIface(got, "ens3"); changed {
		t.Error("second pass must be a no-op")
	}
}

func TestIfupdownConfigure_WritesFileDisablesConflictAndApplies(t *testing.T) {
	fr := &fakeRunner{}
	c, mainFile, dir := newTestIfupdown(t, fr, "auto ens3\niface ens3 inet dhcp\n")

	res, err := c.Configure(context.Background(), privateNIC())
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if res.Interface != "ens3" {
		t.Errorf("interface: %q", res.Interface)
	}

	if _, err := os.Stat(ifupdownFilePath(dir, privateNIC().MACAddr)); err != nil {
		t.Errorf("config file not written: %v", err)
	}
	main, _ := os.ReadFile(mainFile)
	if strings.Contains(strings.ReplaceAll(string(main), disabledPrefix, ""), "\niface ens3 inet dhcp") == false {
		t.Errorf("unexpected main file:\n%s", main)
	}
	if strings.Contains(string(main), "\niface ens3") {
		t.Errorf("conflicting stanza still active:\n%s", main)
	}
	if !strings.Contains(string(main), sourceLine) {
		t.Errorf("source line not added:\n%s", main)
	}
	if _, err := os.Stat(mainFile + ".plusclouds.bak"); err != nil {
		t.Errorf("backup missing: %v", err)
	}

	var cmds []string
	for _, c := range fr.calls {
		cmds = append(cmds, c.command)
	}
	if strings.Join(cmds, ",") != "ifdown,ip,ifup" {
		t.Errorf("commands: %v", cmds)
	}
}

func TestIfupdownConfigure_Idempotent(t *testing.T) {
	fr := &fakeRunner{}
	c, _, _ := newTestIfupdown(t, fr, "source /etc/network/interfaces.d/*\n")
	c.dir = filepath.Join(filepath.Dir(c.mainFile), "interfaces.d")

	if _, err := c.Configure(context.Background(), privateNIC()); err != nil {
		t.Fatal(err)
	}
	n := len(fr.calls)
	res, err := c.Configure(context.Background(), privateNIC())
	if err != nil {
		t.Fatal(err)
	}
	if len(fr.calls) != n {
		t.Errorf("re-apply ran commands: %d -> %d", n, len(fr.calls))
	}
	if !strings.Contains(res.Message, "no change") {
		t.Errorf("message: %q", res.Message)
	}
}

func TestEnsureSourceLine_NotDuplicated(t *testing.T) {
	c, mainFile, _ := newTestIfupdown(t, &fakeRunner{}, "")
	c.dir = "/etc/network/interfaces.d"
	os.WriteFile(mainFile, []byte("auto lo\nsource /etc/network/interfaces.d/*\n"), 0644)
	if err := c.ensureSourceLine(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(mainFile)
	if strings.Count(string(data), "source ") != 1 {
		t.Errorf("duplicated:\n%s", data)
	}
}

func mustRender(t *testing.T, iface string, nic isoconfig.VirtualNetworkCard) string {
	t.Helper()
	out, err := renderIfupdown(iface, nic)
	if err != nil {
		t.Fatalf("renderIfupdown: %v", err)
	}
	return out
}

func TestRenderIfupdown_RejectsInjection(t *testing.T) {
	evil := "10.0.0.1\n    up rm -rf /"
	cases := map[string]func(n *isoconfig.VirtualNetworkCard, iface *string){
		"address":   func(n *isoconfig.VirtualNetworkCard, _ *string) { n.IPList.Data[0].IPAddr = "10.0.0.2/24\n up id" },
		"gateway":   func(n *isoconfig.VirtualNetworkCard, _ *string) { n.Network.Gateway = &evil },
		"dns":       func(n *isoconfig.VirtualNetworkCard, _ *string) { n.Network.DNSNameservers = []string{"1.1.1.1; id"} },
		"interface": func(_ *isoconfig.VirtualNetworkCard, i *string) { *i = "ens3\nup id" },
	}
	for name, mutate := range cases {
		nic := privateNIC()
		iface := "ens3"
		mutate(&nic, &iface)
		if _, err := renderIfupdown(iface, nic); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
}

func TestIfupdownConfigure_InvalidInput_WritesNothing(t *testing.T) {
	fr := &fakeRunner{}
	c, _, dir := newTestIfupdown(t, fr, "")
	nic := privateNIC()
	nic.IPList.Data[0].IPAddr = "10.0.0.2/24\nup id"
	if _, err := c.Configure(context.Background(), nic); err == nil {
		t.Fatal("expected error")
	}
	if len(fr.calls) != 0 {
		t.Errorf("commands ran: %v", fr.calls)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("interfaces.d created despite invalid input")
	}
}

func TestIfupdownConfigure_EmptyIPList_LeavesCustomerStanzaAlone(t *testing.T) {
	fr := &fakeRunner{}
	original := "auto ens3\niface ens3 inet static\n    address 192.168.10.5/24\n"
	c, mainFile, dir := newTestIfupdown(t, fr, original)

	nic := privateNIC()
	nic.IPList.Data = nil

	if _, err := c.Configure(context.Background(), nic); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if len(fr.calls) != 0 {
		t.Errorf("expected no commands, got %v", fr.calls)
	}
	main, _ := os.ReadFile(mainFile)
	if string(main) != original {
		t.Errorf("customer stanza changed:\n%s", main)
	}
	if _, err := os.Stat(ifupdownFilePath(dir, nic.MACAddr)); !os.IsNotExist(err) {
		t.Errorf("config file must not be written, stat err = %v", err)
	}
}
