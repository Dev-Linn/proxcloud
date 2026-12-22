package cloud

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// A server's snapshots and its protection (add-ons) are billed on their own but live in the server's data.
//
// Invariant: once an add-on was written to its server's row, it is either on that row (live) or in the archive (ended),
// never on both and never on neither. Both bills an hour twice, neither loses the last one. MergeServerAddons decides,
// under the row's lock, what a write that started from an older read may change; settleAddons archives in the same
// transaction what the write ends.

// TypeServerAddon is the type of a history row that is one ended add-on, never of a live resource. Its data is the
// server's with that one add-on in it, and the server row's id under DataAddonOf. Not TypeServer: a build that does not
// know these rows would bill each as a server.
const (
	TypeServerAddon = "SERVER_ADDON"
	DataAddonOf     = "addonOf"
)

// The kinds of ServerAddon: each is the field of data.server it is in.
const (
	AddonProtection = "protection"
	AddonSnapshots  = "snapshots"
)

// ServerAddon is one snapshot or the protection of a server.
type ServerAddon struct {
	Kind    string
	Name    string // a snapshot's
	Started time.Time
	Value   map[string]any // the field of its kind, with this add-on only
}

// key identifies an add-on for billing. A snapshot is its name and start, which never change: deleted, it does not come
// back. A protection is one unbroken time that the server was seen protected, under the start its row holds. Its tag on
// the VM is only where that start comes from, if it has one by then: a rollback, a restore or an operator can change the tag and change it back
// while the protection runs on, and can bring back that of one disabled long ago. So a changed tag neither ends nor
// starts a protection, and one seen again after its end is a new one (protectionStart). Nor does the replication job's id
// tell: a job made again has the id of the one before. Its last sync does, which is back at none until its own first one
// (replicated).
func (a ServerAddon) key() string {
	return fmt.Sprintf("%s-%s-%d", a.Kind, a.Name, a.Started.Unix())
}

// BilledFrom is where the add-on's line on a server row made at row starts. A server that gets a new row brings its old
// snapshots, with their dates: the time before is on the old row's line, if there was one.
func (a ServerAddon) BilledFrom(row *time.Time) time.Time {
	if a.Kind == AddonSnapshots && row != nil && row.After(a.Started) {
		return *row
	}
	return a.Started
}

// ServerAddons lists the add-ons in a server row's data that have what billing needs: a start, and for a protection a
// replica (replicated), whatever start an earlier protection left on its tag.
func ServerAddons(data map[string]any) []ServerAddon {
	server, _ := data["server"].(map[string]any)
	var out []ServerAddon
	add := func(kind, name string, start any, value map[string]any) {
		s, _ := start.(string)
		if started, err := time.Parse(time.RFC3339, s); err == nil {
			out = append(out, ServerAddon{Kind: kind, Name: name, Started: started, Value: value})
		}
	}
	if pr, ok := server[AddonProtection].(map[string]any); ok && replicated(pr) {
		add(AddonProtection, "", pr["since"], pr)
	}
	snaps, _ := server[AddonSnapshots].(map[string]any)
	items, _ := snaps["items"].([]any)
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			one := maps.Clone(snaps)
			one["items"] = []any{m}
			name, _ := m["name"].(string)
			add(AddonSnapshots, name, m["createdAt"], one)
		}
	}
	return out
}

// replicated reports a protection with a replica: its job has completed a sync, or it is up under its HA resource. One on
// shared storage has none. HA stands in for the sync because HA may have just moved the server to its other node, where
// the job has not run yet. Without HA, a job with no sync is taken for one made again, which protects nothing yet.
// shortcut: Proxmox tells these two apart by nothing but the HA resource. A job made again with HA left in place and no
// read in between stays billed, and one whose HA resource is removed right after such a move ends until its next sync.
func replicated(pr map[string]any) bool {
	return pr["mode"] != "shared" && !(pr["state"] == "syncing" && neverSynced(pr))
}

// neverSynced reports a protection whose job has no completed sync. A status that cannot be read is no such answer: its
// readers leave the row's protection as it is then.
func neverSynced(pr map[string]any) bool { return fmt.Sprint(pr["lastSync"]) == "0" }

func addonsByKey(data map[string]any) map[string]ServerAddon {
	out := map[string]ServerAddon{}
	for _, a := range ServerAddons(data) {
		out[a.key()] = a
	}
	return out
}

// CopyServerAddons gives a server's data the add-ons of from, or none if it has none.
func CopyServerAddons(from, to map[string]any) {
	src, _ := from["server"].(map[string]any)
	dst, _ := to["server"].(map[string]any)
	if dst == nil {
		return
	}
	for _, kind := range []string{AddonProtection, AddonSnapshots} {
		delete(dst, kind)
		if v, ok := src[kind]; ok {
			dst[kind] = v
		}
	}
}

// MergeServerAddons settles the add-ons of fresh, the data about to replace a server's row. before is the row as the
// writer knew it before it read the provider, cur the row now. The writer's read decides on what it knew: gone from the
// read, it ended. What the row gained since then began after that read, and what it lost had ended: the row decides.
// Whose clock says what does not matter. A writer that did not read the add-ons leaves those of before in fresh.
func MergeServerAddons(before, cur, fresh map[string]any) {
	curServer, _ := cur["server"].(map[string]any)
	server, _ := fresh["server"].(map[string]any)
	if curServer == nil || server == nil {
		return
	}
	known, stored, read := addonsByKey(before), addonsByKey(cur), addonsByKey(fresh)

	was, is := protectionOf(known), protectionOf(stored)
	pr, there := server[AddonProtection].(map[string]any)
	switch {
	case is != nil && there && replicated(pr): // it goes on, whatever its tag says now
		pr = maps.Clone(pr)
		pr["since"] = is.Value["since"]
		server[AddonProtection] = pr
	case is != nil && (was == nil || was.key() != is.key()), is == nil && was != nil: // began, or ended, since before
		delete(server, AddonProtection)
		if v, ok := curServer[AddonProtection]; ok {
			server[AddonProtection] = v
		}
	}

	keep := map[string]ServerAddon{}
	for k, a := range read {
		if _, ok := stored[k]; ok || !has(known, k) {
			keep[k] = a
		}
	}
	for k, a := range stored {
		if !has(read, k) && !has(known, k) {
			keep[k] = a
		}
	}
	setSnapshots(server, keep)
}

func has(m map[string]ServerAddon, k string) bool { _, ok := m[k]; return ok }

func protectionOf(addons map[string]ServerAddon) *ServerAddon {
	for _, a := range addons {
		if a.Kind == AddonProtection {
			return &a
		}
	}
	return nil
}

// setSnapshots makes the snapshots among addons those of the server. Their size is one for all, the server's disks: that
// of the server's own field if it has one.
func setSnapshots(server map[string]any, addons map[string]ServerAddon) {
	field, _ := server[AddonSnapshots].(map[string]any)
	field = maps.Clone(field)
	list := make([]ServerAddon, 0, len(addons))
	for _, a := range addons {
		if a.Kind == AddonSnapshots {
			list = append(list, a)
		}
	}
	delete(server, AddonSnapshots)
	if len(list) == 0 {
		return
	}
	slices.SortFunc(list, func(a, b ServerAddon) int { return cmp.Or(cmp.Compare(a.Name, b.Name), a.Started.Compare(b.Started)) })
	items := make([]any, 0, len(list))
	for _, a := range list {
		if field == nil {
			field = maps.Clone(a.Value)
		}
		items = append(items, a.Value["items"].([]any)...)
	}
	field["items"] = items
	server[AddonSnapshots] = field
}

// firstSeenWithin is how old the start on a protection's tag may be when the row gets it: a new one is stamped at the
// first sync of its replica and read by the next full sync (15 minutes).
// shortcut: a protection that no read could see for longer than this is billed from when it is seen.
const firstSeenWithin = time.Hour

// protectionStart is the start of a protection that is new on the row of the server id ("": the row is new too). The
// tag's, unless the time since then is another line's (that of the server's row before, or of one that ended after it)
// or too long for a new one: it then runs from now.
func (r *Repo) protectionStart(ctx context.Context, id string, a ServerAddon, now time.Time) (time.Time, error) {
	billed := id == ""
	if !billed {
		var err error
		if billed, err = r.history.Exists(ctx, pgdoc.M{"type": TypeServerAddon, "data.addonOf": id,
			"data.server.protection": pgdoc.M{"$ne": nil}, "deletedAt": pgdoc.M{"$gt": a.Started}}); err != nil {
			return a.Started, err
		}
	}
	if billed || now.Sub(a.Started) > firstSeenWithin {
		a.Started = now.Truncate(time.Second)
	}
	for { // two in one second
		ended, err := r.ended(ctx, id, a)
		if err != nil || !ended {
			return a.Started, err
		}
		if next := now.Truncate(time.Second); next.After(a.Started) {
			a.Started = next
		} else {
			a.Started = a.Started.Add(time.Second)
		}
	}
}

func (r *Repo) ended(ctx context.Context, id string, a ServerAddon) (bool, error) {
	return r.history.Exists(ctx, pgdoc.M{"cloudResourceId": id + "-" + a.key()})
}

// settleAddons keeps the invariant over a write that replaces the data of cur, a stored SERVER row, by next: what next
// no longer has is archived, as a deleted volume's row is, and still owes the time up to now. What is new in next and
// has ended before is taken out if it is a snapshot (a slow writer read it, others wrote and ended it meanwhile), and
// is a new one if it is a protection. It runs in the write's transaction, under the row's lock.
func (r *Repo) settleAddons(ctx context.Context, cur *CloudResource, next map[string]any) error {
	server, ok := next["server"].(map[string]any)
	if cur.Type != TypeServer || !ok {
		return nil
	}
	now := time.Now().UTC()
	// The sync that first sees a completed sync writes the row before it may set the start tag on the VM (it repairs only
	// what it has verified). The row gets its start here, so that what ends before the next read is billed too.
	if pr, ok := server[AddonProtection].(map[string]any); ok && replicated(pr) && pr["since"] == nil {
		pr = maps.Clone(pr)
		pr["since"] = now.Format(time.RFC3339)
		server[AddonProtection] = pr
	}
	stored, live := addonsByKey(cur.Data), addonsByKey(next)
	for k, a := range live {
		if has(stored, k) {
			continue
		}
		if a.Kind == AddonProtection {
			if neverSynced(a.Value) { // its job was made again under the HA resource of the one before: no replica yet
				pr := maps.Clone(a.Value)
				delete(pr, "since")
				server[AddonProtection] = pr
				continue
			}
			start, err := r.protectionStart(ctx, cur.ID, a, now)
			if err != nil {
				return err
			}
			if !start.Equal(a.Started) {
				pr := maps.Clone(a.Value)
				pr["since"] = start.Format(time.RFC3339)
				server[AddonProtection] = pr
			}
			continue
		}
		ended, err := r.ended(ctx, cur.ID, a)
		if err != nil {
			return err
		}
		if ended {
			delete(live, k)
			setSnapshots(server, live)
		}
	}
	live = addonsByKey(next)
	old, _ := cur.Data["server"].(map[string]any)
	for k, a := range stored {
		if has(live, k) {
			continue
		}
		from, end := a.BilledFrom(cur.CreatedAt), now
		if !end.After(from) { // the start is the provider's clock, which may run ahead of this one
			end = from.Add(time.Second)
		}
		// No external id: this must not read as a delete of the server (WasUserDeletedAfter).
		if err := r.archive(ctx, &CloudResource{
			ID: cur.ID + "-" + k, ProjectID: cur.ProjectID, ServiceID: cur.ServiceID, Region: cur.Region, Type: TypeServerAddon,
			Data:      map[string]any{DataAddonOf: cur.ID, "server": map[string]any{"name": old["name"], a.Kind: a.Value}},
			CreatedAt: &from,
		}, end); err != nil {
			return err
		}
	}
	return nil
}

// withStoredAddons is res, a server about to be archived from an earlier read of its row, with the add-ons the row has now.
func (r *Repo) withStoredAddons(ctx context.Context, res *CloudResource) (*CloudResource, error) {
	server, ok := res.Data["server"].(map[string]any)
	if res.Type != TypeServer || !ok {
		return res, nil
	}
	var cur CloudResource
	if found, err := r.resources.GetForUpdate(ctx, res.ID, &cur); err != nil || !found {
		return res, err
	}
	out := *res
	out.Data = maps.Clone(res.Data)
	out.Data["server"] = maps.Clone(server)
	CopyServerAddons(cur.Data, out.Data)
	return &out, nil
}
