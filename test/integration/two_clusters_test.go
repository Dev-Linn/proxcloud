//go:build integration

package integration

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// clusterSite is project p1 of one owner on the Proxmox providers named (the first is the default one), behind the real
// router. Each is a cluster of its own with the servers 101 and 102 and a data volume detached from 101, so the same VM
// numbers and the same disk names stand for different things on each. A provider's location is called "City <id>".
type clusterSite struct {
	db     *pgdoc.DB
	repo   *cloud.Repo
	fake   map[string]*rowsPVE
	router http.Handler
}

const twoClustersVolume = "local-zfs:vm-101-disk-1"

func newClusterSite(t *testing.T, providers ...string) *clusterSite {
	t.Helper()
	ctx := context.Background()
	db := freshPG(t)
	orgRepo, billingRepo, users := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db)
	s := &clusterSite{db: db, repo: cloud.NewRepo(db), fake: map[string]*rowsPVE{}}
	esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))
	h := project.NewHandler(project.NewService(project.NewRepo(db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
		org.NewService(orgRepo, billingRepo, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), billingRepo, s.repo, esSvc, nil, nil, "r")
	services, bindings := map[string]*pve.Service{}, []any{}
	h.SetProxmox(func(es *externalservice.ExternalService) (*pve.Service, error) { return services[es.ID], nil })
	router := chi.NewRouter()
	h.Routes(router)
	s.router = router
	mustInsert(t, db, "users", pgdoc.M{"sub": "owner-sub", "email": "o@example.org"})
	mustInsert(t, db, "organization", pgdoc.M{"_id": "o1", "name": "o"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "o1", "sub": "owner-sub", "roles": []string{"OWNER"}})
	for _, id := range providers {
		f := &rowsPVE{}
		s.fake[id], services[id] = f, f.service(t)
		services[id].ServiceID = id
		f.set(map[int]map[string]string{
			101: {"scsi0": "local-zfs:vm-101-disk-0,size=10G", "unused0": twoClustersVolume + ",size=5G"},
			102: {"scsi0": "local-zfs:vm-102-disk-0,size=10G"},
		})
		mustInsert(t, db, "externalService", pgdoc.M{"_id": id, "name": "pve-" + id, "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
			"config": pgdoc.M{"provider": "proxmox", "regions": pgdoc.M{"r-" + id: pgdoc.M{"displayName": "City " + id}},
				"defaultStorageProfile": "standard", "storageProfiles": pgdoc.M{"standard": pgdoc.M{"storages": pgdoc.M{"pve1": "local-zfs"}}}}})
		bindings = append(bindings, pgdoc.M{"serviceId": id, "provider": "proxmox", "region": "r-" + id, "pool": "pc-p1"})
		h.ReconcileVolumeRows(ctx, services[id], &externalservice.ExternalService{ID: id}, &project.Project{ID: "p1"})
		s.insert(t, id, cloud.TypeServer, "101", map[string]any{"server": map[string]any{"name": "web-" + id}})
		s.insert(t, id, cloud.TypeServer, "102", map[string]any{"server": map[string]any{"name": "db-" + id}})
	}
	mustInsert(t, db, "project", pgdoc.M{"_id": "p1", "name": "p", "status": project.StatusEnabled, "organizationId": "o1",
		"memberships": []pgdoc.M{{"sub": "owner-sub", "role": project.RoleOwner}}, "services": bindings})
	return s
}

func (s *clusterSite) insert(t *testing.T, provider, typ, externalID string, data map[string]any) string {
	t.Helper()
	row, err := s.repo.Insert(context.Background(), &cloud.CloudResource{ServiceID: provider, ProjectID: "p1", Region: "r-" + provider, Type: typ, ExternalID: externalID, Data: data})
	if err != nil {
		t.Fatal(err)
	}
	return row.ID
}

// id is the id of the row a cluster's resource has.
func (s *clusterSite) id(t *testing.T, provider, externalID string) string {
	t.Helper()
	row, err := s.repo.FindByServiceIDAndExternalID(context.Background(), provider, externalID)
	if err != nil || row == nil {
		t.Fatalf("no row for %s on %s: %v", externalID, provider, err)
	}
	return row.ID
}

// post sends a request that names service, or none when it is empty.
func (s *clusterSite) post(path, body, service string) (int, string) {
	req := httptest.NewRequest(http.MethodPost, "/project/p1"+path, strings.NewReader(body))
	if service != "" {
		req.Header.Set("x-service-id", service)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "owner-sub"})))
	return w.Code, strings.TrimSpace(w.Body.String())
}

// wrote fails unless exactly the clusters named got a write.
func (s *clusterSite) wrote(t *testing.T, want ...string) {
	t.Helper()
	for id, f := range s.fake {
		f.mu.Lock()
		writes := slices.Clone(f.writes)
		f.mu.Unlock()
		if (len(writes) > 0) != slices.Contains(want, id) {
			t.Errorf("cluster %s got the writes %v, want writes on %v alone", id, writes, want)
		}
	}
}

// Two clusters number their VMs from 100 alike. What a request does to a server lands on the cluster that server is on,
// or nowhere: a volume for server 101 of b was made on server 101 of a, and an image of b's 101 was a copy of a's.
func TestTwoClustersNeverTouchEachOthersServers(t *testing.T) {
	create := map[string]string{
		"volume": `{"type":"VOLUME","data":{"sizeGiB":1,"serverId":"%s"}}`,
		"image":  `{"type":"IMAGE","data":{"name":"img1","serverId":"%s"}}`,
	}
	for name, body := range create {
		for _, service := range []string{"", "a", "b"} {
			t.Run(name+" create for a server by its id, service "+strconv.Quote(service), func(t *testing.T) {
				s := newClusterSite(t, "a", "b")
				code, answer := s.post("/cloud", strings.Replace(body, "%s", s.id(t, "b", "101"), 1), service)
				if code != http.StatusOK || !strings.Contains(answer, `"serviceId":"b"`) || !strings.Contains(answer, `"region":"r-b"`) {
					t.Errorf("answer = %d %s, want 200 and a resource of b", code, answer)
				}
				s.wrote(t, "b")
			})
		}
		t.Run(name+" create for a VM number", func(t *testing.T) {
			s := newClusterSite(t, "a", "b")
			number := strings.Replace(body, "%s", "101", 1)
			if code, answer := s.post("/cloud", number, ""); code != http.StatusBadRequest || !strings.Contains(answer, "more than one location") {
				t.Errorf("no service named: %d %s, want 400", code, answer)
			}
			s.wrote(t)
			if code, answer := s.post("/cloud", number, "b"); code != http.StatusOK {
				t.Errorf("service b named: %d %s, want 200", code, answer)
			}
			s.wrote(t, "b")
		})
	}

	// The data volume of a, detached from its 101.
	for _, action := range []string{"ATTACH", "DETACH"} {
		for _, tt := range []struct {
			name, server, service string // server: "b/102" is the id of its row, "102" the number
			code                  int
			says                  string
		}{
			{"to the other cluster's server, by its id", "b/102", "", 409, "Server db-b is in another location (City b)"},
			{"to the other cluster's server, by its id, its service named", "b/102", "b", 409, "Server db-b is in another location (City b)"},
			{"by a VM number, no service named", "102", "", 400, "more than one location"},
			{"by a VM number, the other service named", "102", "b", 400, "more than one location"},
		} {
			t.Run(action+" "+tt.name, func(t *testing.T) {
				s := newClusterSite(t, "a", "b")
				if provider, number, ok := strings.Cut(tt.server, "/"); ok {
					tt.server = s.id(t, provider, number)
				}
				code, answer := s.post("/cloud/"+s.id(t, "a", twoClustersVolume)+"/action", `{"action":"`+action+`","data":{"serverId":"`+tt.server+`"}}`, tt.service)
				if code != tt.code || !strings.Contains(answer, tt.says) {
					t.Errorf("answer = %d %s, want %d and %q", code, answer, tt.code, tt.says)
				}
				s.wrote(t)
			})
		}
	}
	// A bare number, and what the site says of its other provider.
	for name, tt := range map[string]struct {
		change pgdoc.M // of the row of b
		code   int
	}{
		"the other provider cannot be read": {pgdoc.M{"config": "not an object"}, http.StatusServiceUnavailable},
		"the other provider was removed":    {nil, http.StatusOK},
	} {
		for what, req := range map[string]struct{ path, body string }{
			"volume create": {"/cloud", strings.Replace(create["volume"], "%s", "101", 1)},
			"image create":  {"/cloud", strings.Replace(create["image"], "%s", "101", 1)},
			"ATTACH":        {"/cloud/VOL/action", `{"action":"ATTACH","data":{"serverId":"102"}}`},
			"DETACH":        {"/cloud/VOL/action", `{"action":"DETACH","data":{"serverId":"101"}}`},
		} {
			t.Run(what+" for a VM number, "+name, func(t *testing.T) {
				s := newClusterSite(t, "a", "b")
				var err error
				if services := s.db.C("externalService"); tt.change == nil {
					_, err = services.DeleteByID(context.Background(), "b")
				} else {
					_, err = services.SetByID(context.Background(), "b", tt.change, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				if what == "DETACH" && tt.code == http.StatusOK {
					s.fake["a"].set(map[int]map[string]string{101: {"scsi1": twoClustersVolume + ",size=5G"}})
				}
				code, answer := s.post(strings.Replace(req.path, "VOL", s.id(t, "a", twoClustersVolume), 1), req.body, "")
				if code != tt.code || (code != http.StatusOK && !strings.Contains(answer, "locations of this project cannot be read")) {
					t.Errorf("answer = %d %s, want %d", code, answer, tt.code)
				}
				if code == http.StatusOK {
					s.wrote(t, "a")
				} else {
					s.wrote(t)
				}
			})
		}
	}
	for _, server := range []string{"b/102", "102", ""} {
		t.Run("ATTACH in one cluster, server "+strconv.Quote(server), func(t *testing.T) {
			s := newClusterSite(t, "a", "b")
			if provider, number, ok := strings.Cut(server, "/"); ok {
				server = s.id(t, provider, number)
			}
			if code, answer := s.post("/cloud/"+s.id(t, "b", twoClustersVolume)+"/action", `{"action":"ATTACH","data":{"serverId":"`+server+`"}}`, "b"); code != http.StatusOK {
				t.Errorf("answer = %d %s, want 200", code, answer)
			}
			s.wrote(t, "b")
		})
	}

	// A security group's row of the other cluster.
	for _, action := range []string{"ADD_SECURITY_GROUP", "REMOVE_SECURITY_GROUP"} {
		t.Run(action+" of the other cluster", func(t *testing.T) {
			s := newClusterSite(t, "a", "b")
			group := s.insert(t, "b", cloud.TypeSecurityGroup, "g0000001", map[string]any{"securityGroup": map[string]any{"name": "web"}})
			code, answer := s.post("/cloud/"+s.id(t, "a", "101")+"/action", `{"action":"`+action+`","data":{"securityGroup":"`+group+`"}}`, "")
			if code != http.StatusConflict || !strings.Contains(answer, "Security group web is in another location (City b)") {
				t.Errorf("answer = %d %s, want 409", code, answer)
			}
			s.wrote(t)
		})
	}
	t.Run("a rule that names a group of the other cluster", func(t *testing.T) {
		s := newClusterSite(t, "a", "b")
		own := s.insert(t, "a", cloud.TypeSecurityGroup, "g0000001", map[string]any{"securityGroup": map[string]any{"name": "web"}})
		theirs := s.insert(t, "b", cloud.TypeSecurityGroup, "g0000001", map[string]any{"securityGroup": map[string]any{"name": "db"}})
		code, answer := s.post("/cloud/"+own+"/action", `{"action":"ADD_RULE","data":{"direction":"ingress","protocol":"tcp","portRangeMin":22,"portRangeMax":22,"remoteGroupId":"`+theirs+`"}}`, "")
		if code != http.StatusConflict || !strings.Contains(answer, "Security group db is in another location (City b)") {
			t.Errorf("answer = %d %s, want 409", code, answer)
		}
		s.wrote(t)
	})
}

// A site with one cluster is as it was: a server is named by its id or its number, with or without the service, and a
// row that was stored without a provider is one of that cluster.
func TestOneClusterNamesServersAsBefore(t *testing.T) {
	for _, server := range []string{"number", "id", "id of a row without a provider"} {
		for _, service := range []string{"", "a"} {
			for name, req := range map[string]struct{ path, body string }{
				"volume create": {"/cloud", `{"type":"VOLUME","data":{"sizeGiB":1,"serverId":"%s"}}`},
				"image create":  {"/cloud", `{"type":"IMAGE","data":{"name":"img1","serverId":"%s"}}`},
				"ATTACH":        {"/cloud/VOL/action", `{"action":"ATTACH","data":{"serverId":"%s"}}`},
			} {
				t.Run(name+" by "+server+", service "+strconv.Quote(service), func(t *testing.T) {
					s := newClusterSite(t, "a")
					ref := map[string]string{"number": "102", "id": s.id(t, "a", "102")}[server]
					if ref == "" {
						ref = s.insert(t, "", cloud.TypeServer, "102", map[string]any{"server": map[string]any{"name": "old"}})
					}
					path := strings.Replace(req.path, "VOL", s.id(t, "a", twoClustersVolume), 1)
					if code, answer := s.post(path, strings.Replace(req.body, "%s", ref, 1), service); code != http.StatusOK {
						t.Errorf("answer = %d %s, want 200", code, answer)
					}
					s.wrote(t, "a")
				})
			}
		}
	}
}

// A row that is left of another project's server with the number of one here is not offered: an attach by its id is a 404.
func TestAttachTargetsNameTheProjectsOwnRows(t *testing.T) {
	s := newClusterSite(t, "a")
	if _, err := s.db.C("cloudResource").SetByID(context.Background(), s.id(t, "a", "102"), pgdoc.M{"projectId": "p2"}, nil); err != nil {
		t.Fatal(err)
	}
	code, answer := s.post("/cloud/"+s.id(t, "a", twoClustersVolume)+"/action", `{"action":"LIST_ATTACH_TARGETS"}`, "")
	if code != http.StatusOK || !strings.Contains(answer, `"externalId":"102","id":""`) || !strings.Contains(answer, `"externalId":"101","id":"`+s.id(t, "a", "101")+`"`) {
		t.Errorf("answer = %d %s, want 102 without an id and 101 with its own", code, answer)
	}
}
