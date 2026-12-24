package pve

// applyguard.go — what is read before an SDN apply (#1167). An apply commits every SDN edit that is staged and reloads
// the network of every node, which does three things nobody asked for: it removes an address that was added to a bridge
// by hand, it activates a node's network edit that somebody saved and did not apply, and the same for an SDN edit.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// ApplyRefused: an apply now would cut running tenants or activate someone's unapplied edit, or a node that may be in
// that state cannot be read. Reason is for the operator: it names nodes and bridges, so a tenant's answer never carries
// it (project.pveVolumeErr).
type ApplyRefused struct{ Reason string }

func (e *ApplyRefused) Error() string { return "network changes are paused on this site: " + e.Reason }

// PlatformAlias starts the alias of a vnet that ProxCloud made for a managed-services installation.
const PlatformAlias = "proxcloud-platform:"

// BeforeApply refuses (*ApplyRefused) while a network apply would do harm:
//
//   - a node holds a leg that was added by hand on a platform bridge where a leg carries tenants (LegBridges, of any
//     provider): the reload removes it, and every tenant cluster and managed database loses the platform.
//   - a node has not loaded the running SDN configuration, so Proxmox cannot say whether it holds such a leg.
//   - a node has a network edit, or the cluster an SDN edit, that was saved and not applied: the apply would activate it.
//   - a node that is not offline cannot be read: it may be in one of these states.
//
// Any other error means the list of nodes, the SDN layout or the database could not be read. ApplyAndWait calls it; a
// caller that stages something calls it before its first write too, under the sdn-apply lock, so that a refusal leaves
// nothing staged. It cannot see a leg that is already gone, nor one written as post-up lines in a file of the node, nor
// one added by hand where the node has any other stanza of the bridge, before or after Proxmox's own: ifquery puts the
// difference on the first stanza and Proxmox reports the last
// (docs/managed-services.md, "The path from tenants to the platform"). syncjob.checkTenantPath sees after the apply that
// such a leg is gone.
func (s *Service) BeforeApply(ctx context.Context) error {
	if s.ApplyGuardOff {
		return nil
	}
	var why, unread []string
	failed := func(err error) error {
		return fmt.Errorf("pve: read the site's networks before an apply: %w", err)
	}
	legs := false
	if s.LegBridges != nil {
		zones, err := s.LegBridges(ctx, s.C)
		if err != nil {
			return failed(err)
		}
		for _, bridge := range slices.Sorted(maps.Keys(zones)) {
			nodes, err := s.LegStates(ctx, bridge, zones[bridge])
			if err != nil {
				return failed(err)
			}
			unread = append(unread, nodes[NodeUnread]...)
			if hand := nodes[LegByHand]; len(hand) > 0 {
				legs = true
				why = append(why, fmt.Sprintf("Proxmox reports \"error %s\" on node %s: the platform bridge holds an address that is not in the node's network configuration, as a leg added by hand is. "+
					"A network apply removes such a leg and cuts tenant clusters and databases off the platform. Run the node leg command on that node (Managed services, step 3) before anything else applies the network. "+
					"Two other things read the same: an IPv6 address that the node took from a router advertisement (ip -6 addr show dev %s), and a connected address that was added with ip addr add, where the command stops because such a node gets no leg. "+
					"docs/managed-services.md, \"The path from tenants to the platform\", says how to end the pause for each",
					bridge, strings.Join(hand, ", "), bridge))
			}
			if stale := nodes[LegUnknown]; len(stale) > 0 {
				why = append(why, fmt.Sprintf("node %s has not loaded the current SDN configuration, so ProxCloud cannot see whether a leg was added by hand on %s. "+
					"Look on that node with ip addr show dev %s: if there is an address, run the node leg command there (Managed services, step 3). Then apply SDN in Proxmox",
					strings.Join(stale, ", "), bridge, bridge))
			}
		}
	}
	staged, err := s.C.foreignSDNEdits(ctx)
	if err != nil {
		return failed(err)
	}
	if len(staged) > 0 {
		why = append(why, "Proxmox has an SDN edit that was saved and not applied ("+strings.Join(staged, ", ")+"): a customer's network change would activate it. "+edit(legs, "there (Datacenter, SDN)"))
	}
	nodes, err := s.C.nodesWithPendingEdit(ctx)
	if err != nil {
		return failed(err)
	}
	unread = append(unread, nodes[NodeUnread]...)
	if edited := nodes[nodeEdited]; len(edited) > 0 {
		why = append(why, "node "+strings.Join(edited, ", ")+" has a network edit that was saved and not applied (the node, System, Network): a network apply would activate it. "+edit(legs, "there"))
	}
	if len(unread) > 0 {
		slices.Sort(unread)
		why = append(why, "node "+strings.Join(slices.Compact(unread), ", ")+" could not be read, so network changes wait until it answers (the log of the ProxCloud API has the error)")
	}
	if len(why) > 0 {
		return &ApplyRefused{Reason: strings.Join(why, "; ")}
	}
	return nil
}

// edit says how to end an unapplied edit. Applying it would remove a hand-made leg, on whichever page.
func edit(legs bool, where string) string {
	if legs {
		return "Revert it " + where + ", or apply it only after the node leg command has run"
	}
	return "Apply it or revert it " + where
}

// What askNodes finds of a node.
const (
	LegByHand  = "leg"    // LegStates: Proxmox reports "error <bridge>"
	LegUnknown = "stale"  // LegStates: the node runs an older SDN configuration, so Proxmox did not compare
	nodeEdited = "edited" // nodesWithPendingEdit
	NodeUnread = "unread" // the question failed
)

// LegStates groups the nodes by what Proxmox says of the vnet bridge of a VLAN zone there: LegByHand when it does not
// match the node's configuration ("error <bridge>", which Proxmox takes from ifquery and shows for an address added at
// runtime, also one that the kernel took from an IPv6 router advertisement), LegUnknown and NodeUnread. A node with no
// row (its zone is on other nodes) or with no SDN file yet has no such bridge.
func (s *Service) LegStates(ctx context.Context, bridge, zone string) (map[string][]string, error) {
	return s.C.askNodes(ctx, func(node string) (string, error) {
		var vnets []struct{ Vnet, Status, StatusMsg string }
		err := s.C.get(ctx, "/nodes/"+url.PathEscape(node)+"/sdn/zones/"+url.PathEscape(zone)+"/content", nil, &vnets)
		for _, v := range vnets {
			switch {
			case v.Vnet != bridge:
			case slices.ContainsFunc(strings.Split(v.StatusMsg, ","), func(m string) bool { return strings.TrimSpace(m) == "error "+bridge }):
				return LegByHand, err
			case v.Status == "pending" && !strings.Contains(v.StatusMsg, "not yet generated"):
				return LegUnknown, err
			}
		}
		return "", err
	})
}

// nodesWithPendingEdit finds the nodes whose /etc/network/interfaces.new differs from interfaces (nodeEdited). Proxmox
// answers the difference as "changes", beside "data". Staged SDN objects never show there.
func (c *Client) nodesWithPendingEdit(ctx context.Context) (map[string][]string, error) {
	return c.askNodes(ctx, func(node string) (string, error) {
		var whole wholeAnswer
		err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/network", nil, &whole)
		if slices.Contains([]string{"", "null", `""`}, string(whole["changes"])) {
			return "", err
		}
		return nodeEdited, err
	})
}

// foreignSDNEdits names the zones and vnets with a staged edit that is not ProxCloud's. ProxCloud makes and deletes
// them and never changes one, so a changed one is somebody's edit, and so is the delete of a vnet without its alias.
// Not seen: a new vnet or zone (it cuts nobody), and an edit of a subnet, a controller or a fabric.
// ponytail: a project's zone or the routed platform vnet that was deleted, not applied, and made again with another
// value reads as changed. The reason names it and an SDN apply ends it; the native SDN lock with rollback would too.
func (c *Client) foreignSDNEdits(ctx context.Context) (out []string, err error) {
	for _, kind := range []string{"zone", "vnet"} {
		var rows []struct{ Zone, Vnet, State, Alias string }
		if err := c.get(ctx, "/cluster/sdn/"+kind+"s", url.Values{"pending": {"1"}}, &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			name := r.Zone
			if kind == "vnet" {
				name = r.Vnet
			}
			_, _, tenant := aliasProject(r.Alias)
			if r.State == "changed" || kind == "vnet" && r.State == "deleted" && !tenant && !strings.HasPrefix(r.Alias, PlatformAlias) {
				out = append(out, kind+" "+name)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// wholeAnswer, given as out, takes an answer with the attributes beside its "data".
type wholeAnswer map[string]json.RawMessage

// askNodes groups the nodes by what ask answers, "" for nothing to say. One that cannot be read is NodeUnread, its
// error is logged and the others are still asked. Only an offline node is not asked: no apply reaches it. "unknown" is
// a node whose statistics are late, and an apply does reload it.
func (c *Client) askNodes(ctx context.Context, ask func(node string) (string, error)) (map[string][]string, error) {
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, n := range nodes {
		if n.Status == "offline" {
			continue
		}
		found, err := ask(n.Node)
		if err != nil {
			slog.Warn("pve: a node could not be read before a network apply", "node", n.Node, "err", err)
			found = NodeUnread
		}
		if found != "" {
			out[found] = append(out[found], n.Node)
		}
	}
	for _, names := range out {
		slices.Sort(names)
	}
	return out, nil
}
