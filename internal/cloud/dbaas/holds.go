package dbaas

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// holds.go: the actions a database does not take now. Read from the live Application, in the read whose answer the
// change is written over, so nothing the caller read before decides.

// PatchDatabaseAction is PatchDatabaseValues for a customer's action: refused with 409 while the database does not
// take it.
func (s *Service) PatchDatabaseAction(ctx context.Context, dbID, action string, mutate func(values map[string]any) error) error {
	return s.PatchDatabaseApp(ctx, dbID, func(app map[string]any) error {
		values := appValues(app)
		if values == nil {
			return fmt.Errorf("dbaas: database %s: application carries no values", dbID)
		}
		switch action {
		case "RESTART", "RESIZE", "SET_PARAMETERS", "UPGRADE":
			if mariaDBHeld(app) {
				return conflict("This restarts a MariaDB database with several instances, which can lose writes until database chart 0.6.2 or later is fully applied. Ask your platform operator to move the database to it, or wait if that was just done")
			}
		}
		waits := !changeApplied(app)
		if waits && action == "UPGRADE" {
			return conflict("An earlier change of this database is not applied yet. Wait until it is, then try again")
		}
		if err := mutate(values); err != nil {
			return err
		}
		// Parameters the operator refuses are never applied, and nothing but this action takes them back.
		if applied := parametersOf(lastApplied(app)); waits && action == "SET_PARAMETERS" && !reflect.DeepEqual(parametersOf(dig(app, "spec", "source")), applied) {
			text, _ := json.Marshal(applied)
			return conflict("An earlier change of this database is not applied yet. Wait until it is, then try again. Until then you can only set back the parameters that were applied last: " + string(text))
		}
		return nil
	})
}

// mariaDBBackupChart is the first chart that names a MariaDB's backup object after its schedule and its store.
// TestMariaDBBackupChartIsTheCharts holds it against the chart.
var mariaDBBackupChart = []int{0, 6, 4}

// backupBlockThere is the backup block the cluster has: of the last sync that succeeded, else the stored one; nil
// without backups.
func backupBlockThere(app map[string]any) map[string]any {
	applied, _ := dig(lastApplied(app), "helm", "valuesObject").(map[string]any)
	for _, values := range []map[string]any{applied, appValues(app)} {
		if b, _ := values["backup"].(map[string]any); b["enabled"] == true {
			return b
		}
	}
	return nil
}

// mariaDBSchedule is the backup schedule the cluster has for a MariaDB database. Before mariaDBBackupChart that is the one
// of its backup object, because a database whose schedule was changed right after the create may never have had a sync
// that succeeded; one without the object yet is about to get it with the schedule it has now.
func (s *Service) mariaDBSchedule(ctx context.Context, app map[string]any) (string, error) {
	has := digStr(backupBlockThere(app), "schedule")
	if mariaDBBackupFree(app) {
		return has, nil
	}
	plural, group, version := BackupCRFor(EngineMariaDB)
	objects, err := s.api.ListCRs(ctx, group, version, plural, digStr(app, "spec", "destination", "namespace"), "")
	for _, o := range objects {
		if digStr(o, "metadata", "name") == digStr(app, "metadata", "name")+"-backup" {
			has = digStr(o, "spec", "schedule", "cron")
		}
	}
	return has, err
}

// mariaDBBackupFree reports a database whose backup schedule and store can change: every one that is not a MariaDB with
// backups on a chart before mariaDBBackupChart.
func mariaDBBackupFree(app map[string]any) bool {
	return digStr(appValues(app), "engine") != EngineMariaDB || backupBlockThere(app) == nil ||
		chartAtLeast(digStr(app, "spec", "source", "targetRevision"), mariaDBBackupChart)
}

// mariaDBBackupHeld refuses another schedule or another store on an older chart. mariadb-operator does not let either
// change on the object that chart keeps for good, and a refused change stops every later one of the database. The schedule
// that object has is always taken: that is how a database gets free on which such a change was written before.
func (s *Service) mariaDBBackupHeld(ctx context.Context, app map[string]any, schedule string, store map[string]any) error {
	if mariaDBBackupFree(app) {
		return nil
	}
	has, err := s.mariaDBSchedule(ctx, app)
	if err != nil {
		return err
	}
	if !sameStore(wiredStore(app), store) {
		return mariaDBRefusal(http.StatusConflict, "The backup store of this location has changed, and this database cannot follow before your platform operator moves it to database chart 0.6.4 or later. Until then its backup settings stay as they are, and its backups go to the store it has")
	}
	if has == schedule {
		return nil
	}
	keeps := "with the schedule " + strconv.Quote(has)
	if has == "" {
		keeps = "and no schedule (on demand only)"
	}
	return mariaDBRefusal(http.StatusConflict, "The backup schedule of this database cannot change before your platform operator moves it to database chart 0.6.4 or later. Until then only the retention can, "+keeps)
}

func conflict(msg string) error {
	return httpx.NewError(http.StatusConflict, http.StatusConflict, msg)
}

func appValues(app map[string]any) map[string]any {
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	return values
}

// mariaDBHeld reports a MariaDB of several instances whose `app` user may still write on a read-only server. While its
// operator moves the primary, such writes land on the old one and are lost. The chart that ends it (haChart) counts once
// a sync with it succeeded, not when it is pinned: the same sync would restart the database before it changes the grant.
// That sync ends only once the proxies are replaced, which closes the connections that still hold the old right
// (mariadb/haproxy-deployment.yaml in the chart). So the health of the database is not asked, neither now nor later: one
// that is down takes the change that repairs it.
func mariaDBHeld(app map[string]any) bool {
	values, applied := appValues(app), lastApplied(app)
	before, _ := dig(applied, "helm", "valuesObject").(map[string]any)
	if digStr(values, "engine") != EngineMariaDB || max(intAt(values, "instances"), intAt(before, "instances")) < 2 {
		return false
	}
	return !chartAtLeast(digStr(app, "spec", "source", "targetRevision"), haChart) || !chartAtLeast(digStr(applied, "targetRevision"), haChart)
}

// lastApplied is the source of the last sync that succeeded, nil when none did.
func lastApplied(app map[string]any) map[string]any {
	history, _ := dig(app, "status", "history").([]any)
	if len(history) == 0 {
		return nil
	}
	last, _ := history[len(history)-1].(map[string]any)
	source, _ := last["source"].(map[string]any)
	return source
}

// changeApplied reports that the cluster got the database as the Application has it now: ArgoCD found it Synced when it
// compared this very source, not the one before the last change, or its last sync was of this source and succeeded (an
// object an operator changes later is OutOfSync, and no change waits for it). CloudNativePG refuses a new image together
// with new parameters when it switches over (primaryUpdateMethod), so one must have reached it before the other is
// written: together they would never be applied. Applied is not healthy: a database that is down takes the change that
// repairs it.
func changeApplied(app map[string]any) bool {
	source := plainJSON(dig(app, "spec", "source"))
	isSource := func(keys ...string) bool {
		return source != nil && reflect.DeepEqual(source, plainJSON(dig(app, keys...)))
	}
	return digStr(app, "status", "sync", "status") == "Synced" && isSource("status", "sync", "comparedTo", "source") ||
		digStr(app, "status", "operationState", "phase") == "Succeeded" && isSource("status", "operationState", "syncResult", "source")
}

// imageWaits reports that a version or a chart was stored, either of which can bring another image, and the cluster has not
// got it yet. That is asked of the CloudNativePG Cluster alone: a sync also waits until the database is healthy, and one
// with a full disk is not. With full, a sync that was tried and failed holds nothing: waiting does not help there, and the
// disk has to grow.
func imageWaits(app map[string]any, full bool) bool {
	image := func(source map[string]any) [3]string {
		values, _ := dig(source, "helm", "valuesObject").(map[string]any)
		return [3]string{digStr(source, "targetRevision"), digStr(values, "engineVersion"), digStr(values, "postgresql", "osBase")}
	}
	source, _ := dig(app, "spec", "source").(map[string]any)
	applied := lastApplied(app)
	if applied == nil || image(applied) == image(source) || changeApplied(app) {
		return false
	}
	now := plainJSON(source)
	if reflect.DeepEqual(now, plainJSON(dig(app, "status", "sync", "comparedTo", "source"))) {
		resources, _ := dig(app, "status", "resources").([]any)
		for _, raw := range resources {
			if r, _ := raw.(map[string]any); digStr(r, "group") == "postgresql.cnpg.io" && digStr(r, "kind") == "Cluster" && digStr(r, "status") == "Synced" {
				return false
			}
		}
	}
	failed := slices.Contains([]string{"Failed", "Error"}, digStr(app, "status", "operationState", "phase")) &&
		reflect.DeepEqual(now, plainJSON(dig(app, "status", "operationState", "syncResult", "source")))
	return !full || !failed
}

// holdForImage is called before a change of app, and what it returns after it: a refusal when the change moves the limit of
// the log (chartSlotLimit: the storage, a second instance, backups turned on) or the chart while a new image has not
// reached the cluster. See changeApplied for why the two must not arrive together. Not when one instance is left, which
// CloudNativePG restarts without a switchover.
func holdForImage(app map[string]any, full bool) func() error {
	parameters := func() [2]string {
		return [2]string{chartSlotLimit(app), digStr(app, "spec", "source", "targetRevision")}
	}
	waits, was := imageWaits(app, full), parameters()
	return func() error {
		if waits && parameters() != was && intAt(appValues(app), "instances") > 1 {
			return httpx.NewError(http.StatusConflict, http.StatusConflict, "A new version of this database is not applied yet. Wait until it is, then try again").
				WithDetails(map[string]any{"reason": "version_waits"}) // the Backups tab shows the sentence of a refusal with a reason
		}
		return nil
	}
}

// parametersOf is the parameters in an Application source, empty when it has none.
func parametersOf(source any) map[string]any {
	src, _ := plainJSON(source).(map[string]any)
	engine := digStr(src, "helm", "valuesObject", "engine")
	params, _ := dig(src, "helm", "valuesObject", ParamBlockFor(engine), "parameters").(map[string]any)
	if params == nil {
		return map[string]any{}
	}
	return params
}

// plainJSON is a copy of v as JSON decodes it, so that two documents compare whatever Go types built them.
func plainJSON(v any) (out any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	_ = json.Unmarshal(raw, &out)
	return out
}
