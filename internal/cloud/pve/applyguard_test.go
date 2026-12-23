package pve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// guardSite is a cluster of pve1 (online), pve2 (unknown: its statistics are late) and pve3 (offline: asking it fails
// the test) with the vnet plat140 in the VLAN zone lan. content and network are what a node answers ("" = 500, and "ok"
// = nothing to report), zones and vnets the rows of the SDN configuration with what is pending.
type guardSite struct {
	content, network map[string]string
	zones, vnets     string
	applies          int
	hang             bool // the apply task never ends
}

func (g *guardSite) service(t *testing.T, bridge string) *Service {
	t.Helper()
	say := func(body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }
	}
	routes := map[string]func(http.ResponseWriter, *http.Request){
		"GET /api2/json/nodes": say(`{"data":[{"node":"pve2","status":"unknown"},{"node":"pve1","status":"online"},{"node":"pve3","status":"offline"}]}`),
		"PUT /api2/json/cluster/sdn": func(w http.ResponseWriter, _ *http.Request) {
			g.applies++
			fmt.Fprint(w, `{"data":"UPID:pve1:00000001:00000001:00000001:reloadnetworkall::t@pve!x:"}`)
		},
		"GET /api2/json/nodes/pve1/tasks/UPID:pve1:00000001:00000001:00000001:reloadnetworkall::t@pve!x:/status": func(w http.ResponseWriter, _ *http.Request) {
			if g.hang {
				fmt.Fprint(w, `{"data":{"status":"running"}}`)
				return
			}
			fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
		},
	}
	for kind, rows := range map[string]string{"zones": g.zones, "vnets": g.vnets} {
		routes["GET /api2/json/cluster/sdn/"+kind] = func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("pending") != "1" {
				t.Errorf("%s asked without pending=1: a staged edit would not show", kind)
			}
			if rows == "!" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, `{"data":[`+rows+`]}`)
		}
	}
	for _, node := range []string{"pve1", "pve2", "pve3"} {
		for path, bodies := range map[string]map[string]string{"/sdn/zones/lan/content": g.content, "/network": g.network} {
			routes["GET /api2/json/nodes/"+node+path] = func(w http.ResponseWriter, r *http.Request) {
				if node == "pve3" {
					t.Errorf("asked the offline node: %s", r.URL.Path)
				}
				switch body, set := bodies[node]; {
				case !set || body == "ok":
					fmt.Fprint(w, `{"data":[{"vnet":"plat140","status":"available"}]}`)
				case body == "":
					w.WriteHeader(http.StatusInternalServerError)
				default:
					fmt.Fprint(w, body)
				}
			}
		}
	}
	_, c := fakePVE(t, routes)
	s := &Service{C: c}
	if bridge != "" {
		s.LegBridges = func(context.Context, *Client) (map[string]string, error) {
			return map[string]string{bridge: "lan"}, nil
		}
	}
	return s
}

// #1167: what an apply is refused for, what it is not refused for, and that a refusal reaches no PUT /cluster/sdn.
func TestApplyGuard(t *testing.T) {
	const (
		leg    = `{"data":[{"vnet":"plat140","status":"error","statusmsg":"error plat140"}]}`
		edit   = `{"data":[],"changes":"--- /etc/network/interfaces\n+++ /etc/network/interfaces.new\n"}`
		noEdit = `{"data":[],"changes":null}`
		old    = `{"data":[{"vnet":"plat140","status":"pending","statusmsg":"local sdn network configuration is too old, please reload"}]}`
	)
	on := func(node, body string) map[string]string { return map[string]string{node: body} }
	for _, tc := range []struct {
		name             string
		bridge           string // where a node may need a leg
		content, network map[string]string
		zones, vnets     string
		off              bool
		refused          string // parts of the reason, split at "|"; "" = applied
		not              string // the reason does not say it
		unread           bool   // an error that is no refusal
	}{
		{name: "nothing to protect", bridge: "plat140", network: on("pve1", noEdit)},
		{name: "a hand-made leg on one node", bridge: "plat140", content: on("pve2", leg), refused: `"error plat140" on node pve2: |node leg command|router advertisement|connected address that was added with ip addr add`},
		{name: "on both, among other messages", bridge: "plat140",
			content: map[string]string{"pve1": `{"data":[{"vnet":"plat140","status":"error","statusmsg":"missing vxlan_x, error plat140"}]}`, "pve2": leg}, refused: "on node pve1, pve2:"},
		{name: "another vnet's error, or another bridge's name in the message", bridge: "plat140",
			content: on("pve1", `{"data":[{"vnet":"v9","status":"error","statusmsg":"error plat140"},{"vnet":"plat140","status":"error","statusmsg":"error plat1401"}]}`)},
		{name: "a node with an older SDN configuration", bridge: "plat140", content: on("pve1", old), refused: "node pve1 has not loaded the current SDN configuration|ip addr show dev plat140|apply SDN in Proxmox"},
		{name: "where no node may need a leg", content: on("pve1", old)},
		{name: "a node with no SDN file yet", bridge: "plat140",
			content: on("pve1", `{"data":[{"vnet":"plat140","status":"pending","statusmsg":"local sdn network configuration is not yet generated, please reload"}]}`)},
		{name: "a zone that is not on the node", bridge: "plat140", content: on("pve1", `{"data":[]}`)},
		{name: "no bridge where a node may need a leg", content: on("pve1", leg)},
		{name: "an unapplied node edit", network: on("pve2", edit), refused: "node pve2 has a network edit that was saved and not applied|Apply it or revert it there"},
		{name: "both", bridge: "plat140", content: on("pve1", leg), network: on("pve2", edit), refused: "error plat140|pve2 has a network edit|Revert it there, or apply it only after the node leg command", not: "Apply it or"},
		{name: "a staged VLAN tag of the platform vnet", vnets: `{"vnet":"plat140","zone":"lan","tag":140,"state":"changed","pending":{"tag":141}}`, refused: "SDN edit that was saved and not applied (vnet plat140)|Apply it or revert it there"},
		{name: "a staged edit of a customer's vnet", vnets: `{"vnet":"v1","zone":"pcm0","alias":"st:p1:web","state":"changed"}`, refused: "(vnet v1)"},
		{name: "a staged zone edit, and the delete of the platform vnet", zones: `{"zone":"lan","type":"vlan","state":"changed"}`, vnets: `{"vnet":"plat140","zone":"lan","state":"deleted"}`, refused: "(vnet plat140, zone lan)"},
		{name: "ProxCloud's own staged work", zones: `{"zone":"pcm0","type":"simple","state":"new"},{"zone":"p0000001","type":"evpn","state":"deleted"}`,
			vnets: `{"vnet":"v1","state":"new","pending":{"alias":"st:p1:web"}},{"vnet":"v2","alias":"st:p1:old","state":"deleted"},{"vnet":"pcplat0","alias":"proxcloud-platform:pi-1","state":"deleted"},{"vnet":"plat140","zone":"lan"}`},
		{name: "a leg and an SDN edit", bridge: "plat140", content: on("pve1", leg), vnets: `{"vnet":"plat140","state":"changed"}`, refused: "error plat140|Revert it there (Datacenter, SDN), or apply it only after"},
		{name: "switched off", off: true, bridge: "plat140", content: on("pve1", leg), network: on("pve2", edit), vnets: `{"vnet":"plat140","state":"changed"}`},
		{name: "a node that cannot be read", network: on("pve2", ""), refused: "node pve2 could not be read, so network changes wait until it answers", not: "500"},
		{name: "nor its zone", bridge: "plat140", content: on("pve1", ""), network: on("pve1", ""), refused: "node pve1 could not be read", not: "pve1, pve1"},
		{name: "a leg, and a node that cannot be read", bridge: "plat140", content: on("pve1", leg), network: on("pve2", ""), refused: "error plat140|node pve2 could not be read"},
		{name: "the SDN configuration cannot be read", vnets: "!", unread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := &guardSite{content: tc.content, network: tc.network, zones: tc.zones, vnets: tc.vnets}
			s := site.service(t, tc.bridge)
			s.ApplyGuardOff = tc.off
			err := s.ApplyAndWait(context.Background())
			var refused *ApplyRefused
			switch {
			case tc.refused != "":
				if !errors.As(err, &refused) {
					t.Fatalf("err = %v, want a refusal", err)
				}
				for _, w := range strings.Split(tc.refused, "|") {
					if !strings.Contains(refused.Reason, w) {
						t.Errorf("no %q in: %s", w, refused.Reason)
					}
				}
				if tc.not != "" && strings.Contains(refused.Reason, tc.not) {
					t.Errorf("%q in: %s", tc.not, refused.Reason)
				}
			case tc.unread:
				if err == nil || errors.As(err, &refused) {
					t.Errorf("err = %v, want one that is no refusal", err)
				}
			case err != nil:
				t.Errorf("err = %v, want applied", err)
			}
			if want := map[bool]int{true: 1}[err == nil]; site.applies != want {
				t.Errorf("%d applies, want %d", site.applies, want)
			}
		})
	}
}

// An apply task that hangs ends the wait, so the caller gives the sdn-apply lock back.
func TestApplyAndWaitIsBounded(t *testing.T) {
	defer func(d time.Duration) { applyWait = d }(applyWait)
	applyWait = 300 * time.Millisecond
	site := &guardSite{hang: true}
	if err := site.service(t, "").ApplyAndWait(context.Background()); !errors.Is(err, context.DeadlineExceeded) || site.applies != 1 {
		t.Fatalf("err = %v after %d applies", err, site.applies)
	}
}

// SET_SNAT to what the subnet has needs no apply, unless the value only waits for one (Proxmox: pending=1, state).
func TestSubnetSNATIs(t *testing.T) {
	for _, tc := range []struct {
		row  string
		snat bool
		want bool
	}{
		{`"snat":1`, true, true},
		{`"snat":1`, false, false},
		{`"snat":0`, false, true},
		{`"other":0`, false, true}, // Proxmox leaves the key out
		{`"snat":0,"state":"changed","pending":{"snat":1}`, true, false},
		{`"snat":0,"state":"changed","pending":{"snat":1}`, false, false},
		{`"snat":1,"state":"new"`, true, false},
	} {
		_, c := fakePVE(t, map[string]func(http.ResponseWriter, *http.Request){
			"GET /api2/json/cluster/sdn/vnets": func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"data":[{"vnet":"v1","zone":"pc","alias":"st:p1:web"}]}`)
			},
			"GET /api2/json/cluster/sdn/vnets/v1/subnets": func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("pending") != "1" {
					t.Error("asked without pending=1: an unapplied change would not show")
				}
				fmt.Fprintf(w, `{"data":[{"cidr":"10.100.1.0/24"},{"cidr":"10.100.0.0/24",%s}]}`, tc.row)
			},
		})
		s := &Service{C: c}
		if got, err := s.SubnetSNATIs(context.Background(), "p1", "v1", "10.100.0.0/24", tc.snat); err != nil || got != tc.want {
			t.Errorf("%s, snat %v: %v %v, want %v", tc.row, tc.snat, got, err, tc.want)
		}
		if _, err := s.SubnetSNATIs(context.Background(), "p2", "v1", "10.100.0.0/24", true); err == nil {
			t.Error("another project's network was answered")
		}
	}
}
