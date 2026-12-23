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
