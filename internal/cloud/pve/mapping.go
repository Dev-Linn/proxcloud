package pve

import (
	"context"
	"net/url"
	"strings"
)

// PCIMapping is one cluster PCI resource mapping (GET /cluster/mapping/pci), the admin-side unit of GPU passthrough: one
// mapping per card, one map entry per node. What the scheduler reads from an entry is in gputopology.go.
type PCIMapping struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Map         []string `json:"map"` // "id=10de:2204,iommugroup=27,node=pve1,path=0000:41:00,subsystem-id=..."
}

// ListPCIMappings lists cluster PCI mappings. Non-empty is also the host-prereq
// preflight signal (IOMMU + vfio configured ⇒ the admin could create mappings).
func (c *Client) ListPCIMappings(ctx context.Context) ([]PCIMapping, error) {
	var out []PCIMapping
	if err := c.get(ctx, "/cluster/mapping/pci", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// PCIMappingsHidden is what the operator reads when ListPCIMappings names none of the configured mappings ids. Proxmox
// leaves a mapping the token has no right on out of the list, without an error, so a missing right and a wrong name look
// the same.
func PCIMappingsHidden(ids []string) string {
	return "Proxmox shows the portal's token none of the PCI mappings in config.gpus (" + strings.Join(ids, ", ") + "), so no server can get these GPUs. " +
		"Grant Mapping.Audit and Mapping.Use on /mapping/pci (role " + PlatformRole + ") to the token and to its user (see docs/proxmox-permissions.md). " +
		"If both have them, no mapping has these names: correct config.gpus."
}

// PCIMappingProblems has node compare its entries with its hardware (check-node: a card that moved, another IOMMU
// group) and answers what it finds, by mapping id.
func (c *Client) PCIMappingProblems(ctx context.Context, node string) (map[string][]string, error) {
	var rows []struct {
		ID     string `json:"id"`
		Checks []struct {
			Message string `json:"message"`
		} `json:"checks"`
	}
	if err := c.get(ctx, "/cluster/mapping/pci", url.Values{"check-node": {node}}, &rows); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, m := range rows {
		for _, p := range m.Checks {
			out[m.ID] = append(out[m.ID], p.Message)
		}
	}
	return out, nil
}

// splitCommaKV parses "k=v,k2=v2" into pairs (PVE property-string syntax).
func splitCommaKV(s string) [][2]string {
	var out [][2]string
	for _, part := range splitEsc(s, ',') {
		for i := 0; i < len(part); i++ {
			if part[i] == '=' {
				out = append(out, [2]string{part[:i], part[i+1:]})
				break
			}
		}
	}
	return out
}

// splitEsc splits on sep. PVE property strings don't escape sep inside values we
// care about (ids, nodes, paths), so a plain split is faithful.
func splitEsc(s string, sep byte) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == sep {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start <= len(s) {
		out = append(out, s[start:])
	}
	return out
}

// NodeHardwarePCI lists a node's raw PCI devices (admin preflight display).
func (c *Client) NodeHardwarePCI(ctx context.Context, node string) ([]map[string]any, error) {
	var out []map[string]any
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/hardware/pci", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}
