package pve

import (
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
)

var (
	legNet  = netip.MustParsePrefix("192.0.2.0/24")
	legPool = netip.MustParsePrefix("198.51.100.0/24")
)

// The script printed in docs/managed-services.md is what the API generates. What it does on a node is TestNodeLeg
// (test/integration).
func TestLegScriptMatchesDocs(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/managed-services.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "<!-- generated: GET /api/v1/admin/setup/proxmox-script?installation=<id>&leg= -->\n```sh\n")
	block, _, closed := strings.Cut(rest, "```\n")
	if !ok || !closed {
		t.Fatal("docs/managed-services.md has no generated node leg command")
	}
	got, err := LegScript("plat140", legNet, legPool, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if got != block {
		t.Fatalf("docs/managed-services.md differs from the generated script. Generated:\n%s", got)
	}
}

// Pasted into an interactive root shell: no tab (completion), no ! outside single quotes (history), and nothing from
// a caller that is not a vnet id, an IPv4 network or an IPv4 address.
func TestLegScriptIsSafeToPaste(t *testing.T) {
	leg := netip.MustParseAddr("192.0.2.2")
	s, err := LegScript("plat140", netip.MustParsePrefix("192.0.2.9/24"), legPool, leg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "PC_BR='plat140'; PC_NET='192.0.2.0/24'; PC_POOL='198.51.100.0/24'; PC_ASKED='192.0.2.2'\n") {
		t.Errorf("the values of the site:\n%s", s)
	}
	for i, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "\t") || bangOutsideSingleQuotes(l) {
			t.Errorf("line %d: %q", i+1, l)
		}
	}
	if out, err := exec.Command("bash", "-n", "-c", s).CombinedOutput(); err != nil {
		t.Errorf("bash -n: %v %s", err, out)
	}
	for _, bridge := range []string{"", "plat140'; id; '", "$(id)", "plat 140", "plat140\nid", "-i", "vmbr0.140", "plat14000"} {
		if s, err := LegScript(bridge, legNet, legPool, leg); err == nil {
			t.Errorf("bridge %q accepted:\n%s", bridge, s)
		}
	}
	six := netip.MustParsePrefix("2001:db8::/64")
	for _, bad := range []struct {
		network, pool netip.Prefix
		leg           netip.Addr
	}{
		{network: six, pool: legPool, leg: leg}, {network: legNet, pool: six, leg: leg}, {pool: legPool, leg: leg}, {network: legNet, leg: leg},
		{network: legNet, pool: legPool, leg: six.Addr()}, {network: legNet, pool: legPool, leg: netip.MustParseAddr("fe80::1%$(id)")},
	} {
		if s, err := LegScript("plat140", bad.network, bad.pool, bad.leg); err == nil {
			t.Errorf("%+v accepted:\n%s", bad, s)
		}
	}
}
