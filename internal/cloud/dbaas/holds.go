package dbaas

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"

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

// mariaDBBackupChart is the first chart that gives a changed MariaDB backup schedule or store a new object.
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

// backupIdentity is what a MariaDB backup object is made for, its schedule and its store.
func backupIdentity(block map[string]any) any {
	return plainJSON([]any{digStr(block, "schedule"), block["s3"]})
}

// holdMariaDBBackup runs change and refuses its result when the cluster would: mariadb-operator takes no other schedule
// and no other store on a backup object that is there, a chart before mariaDBBackupChart keeps the object, and every
// later change of the database would then wait behind the refused one. The first backup settings of a database pass, and
// so do another retention and the settings that were applied last, which take a refused change back.
func holdMariaDBBackup(app map[string]any, change func(values map[string]any) error) error {
	values, there := appValues(app), backupBlockThere(app)
	was := backupIdentity(there) // before change, which can write into the same block
	if err := change(values); err != nil {
		return err
	}
	next, _ := values["backup"].(map[string]any)
	if digStr(values, "engine") != EngineMariaDB || there == nil || chartAtLeast(digStr(app, "spec", "source", "targetRevision"), mariaDBBackupChart) ||
		reflect.DeepEqual(was, backupIdentity(next)) {
		return nil
	}
	return mariaDBRefusal(http.StatusConflict, "The backup schedule and the backup store of this MariaDB database cannot change on its database chart, and one of them would. Ask your platform operator to move the database to chart 0.6.4 or later first")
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
