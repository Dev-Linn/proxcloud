package project

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// A Proxmox provider without a backup store (config.backupStorage absent, as on a site without a NAS) has no
// archive of any server: LIST_BACKUPS answers an empty list, while taking, restoring or deleting a backup keeps
// its 409. The MCP tool list_backups calls this action for a server, so a caller that lists before it decides must
// read no backups, not an error (#661's empty-list answer, for the server side of the same tool).
func TestPVEListBackupsWithoutStore(t *testing.T) {
	h := &Handler{}
	es := &externalservice.ExternalService{ID: "pve", Config: map[string]any{"provider": "proxmox"}}
	cr := &cloud.CloudResource{ID: "r1", ProjectID: "p1", ServiceID: "pve", ExternalID: "101", Type: cloud.TypeServer}
	call := func(action string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/project/p1/cloud/r1/action", strings.NewReader(`{"action":"`+action+`"}`))
		if !h.pveBackupAction(w, req, nil, &Project{ID: "p1"}, es, cr, action, map[string]any{}) {
			t.Fatalf("%s: not handled", action)
		}
		return w
	}
	w := call("LIST_BACKUPS")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"result":[]`) {
		t.Fatalf("LIST_BACKUPS without a backup store: %d %s, want 200 with an empty list", w.Code, w.Body.String())
	}
	for _, action := range []string{"CREATE_BACKUP", "RESTORE_BACKUP", "DELETE_BACKUP"} {
		if w := call(action); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no backup storage configured") {
			t.Errorf("%s without a backup store: %d %s, want 409", action, w.Code, w.Body.String())
		}
	}
}
