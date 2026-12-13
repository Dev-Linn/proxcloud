package kamajik8s

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	inventoryClassPath = "/apis/storage.k8s.io/v1/storageclasses/std"
	inventoryFirstPath = "/api/v1/namespaces/tenant-z/persistentvolumeclaims"
	inventoryOtherPath = "/api/v1/namespaces/tenant-a/persistentvolumeclaims"
	inventoryPVPath    = "/api/v1/persistentvolumes"
	inventoryCursor    = "cursor-private+/=&?#% two"

	inventoryClass = `{"kind":"StorageClass","apiVersion":"storage.k8s.io/v1","metadata":{"name":"std","uid":"class-id","resourceVersion":"1"}}`
	inventoryClaim = `{"metadata":{"name":"data","uid":"claim-id","resourceVersion":"2","namespace":"tenant-z"}}`
	inventoryPV    = `{"metadata":{"name":"pv-one","uid":"pv-id","resourceVersion":"3"},"status":{"phase":"Available"},"spec":{"csi":{"driver":"driver.example.org","volumeHandle":"one"}}}`
)

var inventoryNamespaces = [2]string{"tenant-z", "tenant-a"}

type inventoryReply struct {
	path, cursor string
	status       int
	body         string
}

func inventoryPage(path, cursor, next, rv string, items ...string) inventoryReply {
	kind := "PersistentVolumeClaimList"
	if path == inventoryPVPath {
		kind = "PersistentVolumeList"
	}
	body := fmt.Sprintf(`{"kind":%q,"apiVersion":"v1","metadata":{"resourceVersion":%q,"continue":%q},"items":[%s]}`,
		kind, rv, next, strings.Join(items, ","))
	return inventoryReply{path, cursor, http.StatusOK, body}
}

func inventoryServer(t *testing.T, replies ...inventoryReply) *Client {
	t.Helper()
	var calls atomic.Int32
	t.Cleanup(func() {
		if got := int(calls.Load()); got != len(replies) {
			t.Errorf("got %d requests, want %d", got, len(replies))
		}
	})
	return testServer(t, func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(replies) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		want := replies[i]
		query := url.Values{}
		if want.path != inventoryClassPath {
			query.Set("limit", "100")
		}
		if want.cursor != "" {
			query.Set("continue", want.cursor)
		}
		got, err := url.ParseQuery(r.URL.RawQuery)
		if r.Method != http.MethodGet || r.URL.EscapedPath() != want.path || err != nil || !reflect.DeepEqual(got, query) {
			t.Errorf("request %d: got %s %s, want GET %s query %v", i, r.Method, r.URL, want.path, query)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(want.status)
		_, _ = w.Write([]byte(want.body))
	})
}

func TestReadVolumeInventoryPages(t *testing.T) {
	// Reuse the cursor across lists, not within one list. The first namespace
	// and the second may each contain a claim called data.
	c := inventoryServer(t,
		inventoryReply{inventoryClassPath, "", 200, inventoryClass},
		inventoryPage(inventoryFirstPath, "", inventoryCursor, "11", inventoryClaim),
		inventoryPage(inventoryFirstPath, inventoryCursor, "", "11",
			`{"kind":"PersistentVolumeClaim","apiVersion":"v1","metadata":{"name":"logs","uid":"logs-id","resourceVersion":"4","namespace":"tenant-z"}}`),
		inventoryPage(inventoryOtherPath, "", inventoryCursor, "22"),
		inventoryPage(inventoryOtherPath, inventoryCursor, "", "22",
			`{"metadata":{"name":"data","uid":"other-id","resourceVersion":"5","namespace":"tenant-a"}}`),
		inventoryPage(inventoryPVPath, "", inventoryCursor, "33", inventoryPV),
		inventoryPage(inventoryPVPath, inventoryCursor, "", "33",
			`{"kind":"PersistentVolume","apiVersion":"v1","metadata":{"name":"pv-two","uid":"second-id","resourceVersion":"6"},"status":{"phase":"Available"},"spec":{"csi":{"driver":"driver.example.org","volumeHandle":"two"},"claimRef":{"namespace":"another","name":"prebound"}}}`),
	)
	got, err := c.ReadVolumeInventory(context.Background(), inventoryNamespaces)
	if err != nil || got == nil {
		t.Fatalf("ReadVolumeInventory: got %v, err %v", got, err)
	}
	check := func(obj map[string]any, ns, name, uid, rv string) {
		t.Helper()
		meta, _ := obj["metadata"].(map[string]any)
		namespace, _ := meta["namespace"].(string)
		if namespace != ns || meta["name"] != name || meta["uid"] != uid || meta["resourceVersion"] != rv {
			t.Errorf("got metadata %v, want %s/%s uid=%s rv=%s", meta, ns, name, uid, rv)
		}
	}
	if len(got.Claims) != 3 || len(got.PVs) != 2 {
		t.Fatalf("got %d claims, %d PVs; want 3, 2", len(got.Claims), len(got.PVs))
	}
	check(got.Class, "", "std", "class-id", "1")
	check(got.Claims[0], "tenant-z", "data", "claim-id", "2")
	check(got.Claims[1], "tenant-z", "logs", "logs-id", "4")
	check(got.Claims[2], "tenant-a", "data", "other-id", "5")
	check(got.PVs[0], "", "pv-one", "pv-id", "3")
	check(got.PVs[1], "", "pv-two", "second-id", "6")
}

func TestReadVolumeInventoryEmpty(t *testing.T) {
	c := inventoryServer(t,
		inventoryReply{inventoryClassPath, "", 200, inventoryClass},
		inventoryPage(inventoryFirstPath, "", "", "11"),
		inventoryPage(inventoryOtherPath, "", "", "22"),
		inventoryReply{inventoryPVPath, "", 200, `{"kind":"PersistentVolumeList","apiVersion":"v1","metadata":{"resourceVersion":"33"},"items":[]}`},
	)
	got, err := c.ReadVolumeInventory(context.Background(), inventoryNamespaces)
	if err != nil || got == nil || got.Class == nil || got.Claims == nil || got.PVs == nil || len(got.Claims)+len(got.PVs) != 0 {
		t.Fatalf("want class and non-nil empty lists, got %#v, err %v", got, err)
	}
}

func checkInventoryFailure(t *testing.T, ctx context.Context, ns [2]string, replies ...inventoryReply) {
	t.Helper()
	c := inventoryServer(t, replies...)
	got, err := c.ReadVolumeInventory(ctx, ns)
	if got != nil || err == nil {
		t.Fatalf("want nil inventory and error, got %#v, %v", got, err)
	}
	for _, marker := range []string{"body-private", "cursor-private", c.rc.server, "/api/v1/", "/apis/", "continue="} {
		if strings.Contains(err.Error(), marker) {
			t.Errorf("error exposed response or request detail %q", marker)
		}
	}
}

func TestReadVolumeInventoryRejectsInvalidResponses(t *testing.T) {
	class := inventoryReply{inventoryClassPath, "", 200, inventoryClass}
	first := inventoryPage(inventoryFirstPath, "", "", "11", inventoryClaim)
	other := inventoryPage(inventoryOtherPath, "", "", "22")
	pv := inventoryPage(inventoryPVPath, "", "", "33", inventoryPV)
	// Mutate one field of a valid response while keeping its context intact.
	for _, tc := range []struct {
		name, from, to string
		replies        []inventoryReply
	}{
		{"class kind", `"StorageClass"`, `"List"`, []inventoryReply{class}},
		{"class version", `"storage.k8s.io/v1"`, `"v1"`, []inventoryReply{class}},
		{"class missing version", `"apiVersion":"storage.k8s.io/v1",`, ``, []inventoryReply{class}},
		{"class name", `"std"`, `"other"`, []inventoryReply{class}},
		{"class namespace", `"std"`, `"std","namespace":"tenant-z"`, []inventoryReply{class}},
		{"class uid", `"uid":"class-id",`, ``, []inventoryReply{class}},
		{"class rv", `"1"`, `""`, []inventoryReply{class}},
		{"list missing kind", `"kind":"PersistentVolumeClaimList",`, ``, []inventoryReply{class, first}},
		{"list wrong kind", `"PersistentVolumeList"`, `"PersistentVolumeClaimList"`, []inventoryReply{class, first, other, pv}},
		{"list missing version", `"apiVersion":"v1",`, ``, []inventoryReply{class, first}},
		{"list wrong version", `"v1"`, `"v2"`, []inventoryReply{class, first}},
		{"list missing metadata", `"metadata"`, `"notMetadata"`, []inventoryReply{class, first}},
		{"list missing rv", `"resourceVersion":"11",`, ``, []inventoryReply{class, first}},
		{"list empty rv", `"11"`, `""`, []inventoryReply{class, first}},
		{"list numeric rv", `"33"`, `33`, []inventoryReply{class, first, other, pv}},
		{"invalid continue", `"continue":""`, `"continue":true`, []inventoryReply{class, first}},
		{"missing items", `"items"`, `"notItems"`, []inventoryReply{class, first}},
		{"object items", `[` + inventoryClaim + `]`, `{}`, []inventoryReply{class, first}},
		{"null items", `[` + inventoryPV + `]`, `null`, []inventoryReply{class, first, other, pv}},
		{"null item", inventoryClaim, `null`, []inventoryReply{class, first}},
		{"non-object item", inventoryPV, `"body-private"`, []inventoryReply{class, first, other, pv}},
		{"invalid item metadata", inventoryClaim, `{"metadata":[]}`, []inventoryReply{class, first}},
		{"claim name", `"data"`, `""`, []inventoryReply{class, first}},
		{"claim uid", `"claim-id"`, `null`, []inventoryReply{class, first}},
		{"claim rv", `"resourceVersion":"2",`, ``, []inventoryReply{class, first}},
		{"claim missing namespace", `,"namespace":"tenant-z"`, ``, []inventoryReply{class, first}},
		{"claim wrong namespace", `"tenant-z"`, `"tenant-a"`, []inventoryReply{class, first}},
		{"claim kind", inventoryClaim, `{"kind":"PersistentVolume",` + inventoryClaim[1:], []inventoryReply{class, first}},
		{"claim version", inventoryClaim, `{"apiVersion":"v2",` + inventoryClaim[1:], []inventoryReply{class, first}},
		{"pv namespace", `"pv-one"`, `"pv-one","namespace":"tenant-z"`, []inventoryReply{class, first, other, pv}},
		{"pv uid", `"uid":"pv-id",`, ``, []inventoryReply{class, first, other, pv}},
		{"pv rv", `"3"`, `false`, []inventoryReply{class, first, other, pv}},
		{"pv kind", inventoryPV, `{"kind":"PersistentVolumeClaim",` + inventoryPV[1:], []inventoryReply{class, first, other, pv}},
		{"pv version", inventoryPV, `{"apiVersion":"v2",` + inventoryPV[1:], []inventoryReply{class, first, other, pv}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := &tc.replies[len(tc.replies)-1]
			if !strings.Contains(last.body, tc.from) {
				t.Fatal("fixture does not contain field to mutate")
			}
			last.body = strings.Replace(last.body, tc.from, tc.to, 1)
			checkInventoryFailure(t, context.Background(), inventoryNamespaces, tc.replies...)
		})
	}
}

func TestReadVolumeInventoryRejectsInconsistentPages(t *testing.T) {
	class := inventoryReply{inventoryClassPath, "", 200, inventoryClass}
	first := inventoryPage(inventoryFirstPath, "", inventoryCursor, "11", inventoryClaim)
	last := inventoryPage(inventoryFirstPath, inventoryCursor, "", "11")
	other := inventoryPage(inventoryOtherPath, "", "", "22")
	pv := inventoryPage(inventoryPVPath, "", inventoryCursor, "33", inventoryPV)
	for name, replies := range map[string][]inventoryReply{
		"claim rv changed": {class, first, inventoryPage(inventoryFirstPath, inventoryCursor, "", "12")},
		"pv rv changed":    {class, first, last, other, pv, inventoryPage(inventoryPVPath, inventoryCursor, "", "34")},
		"cursor cycle": {class, first,
			inventoryPage(inventoryFirstPath, inventoryCursor, "next", "11"),
			inventoryPage(inventoryFirstPath, "next", inventoryCursor, "11")},
		"duplicate claim name": {class, first, inventoryPage(inventoryFirstPath, inventoryCursor, "", "11",
			strings.Replace(inventoryClaim, "claim-id", "new-id", 1))},
		"duplicate claim uid": {class, first, last, inventoryPage(inventoryOtherPath, "", "", "22",
			strings.Replace(inventoryClaim, "tenant-z", "tenant-a", 1))},
		"duplicate pv name": {class, first, last, other, pv, inventoryPage(inventoryPVPath, inventoryCursor, "", "33",
			strings.Replace(inventoryPV, "pv-id", "new-id", 1))},
		"duplicate pv uid": {class, first, last, other, pv, inventoryPage(inventoryPVPath, inventoryCursor, "", "33",
			strings.Replace(inventoryPV, "pv-one", "pv-two", 1))},
	} {
		t.Run(name, func(t *testing.T) {
			checkInventoryFailure(t, context.Background(), inventoryNamespaces, replies...)
		})
	}
}

func TestReadVolumeInventoryAPIErrors(t *testing.T) {
	const body = `{"kind":"Status","message":"body-private"}`
	class := inventoryReply{inventoryClassPath, "", 200, inventoryClass}
	first := inventoryPage(inventoryFirstPath, "", "", "11", inventoryClaim)
	other := inventoryPage(inventoryOtherPath, "", "", "22")
	pv := inventoryPage(inventoryPVPath, "", inventoryCursor, "33", inventoryPV)
	for _, code := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusGone} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			ctx := context.Background()
			checkInventoryFailure(t, ctx, inventoryNamespaces, inventoryReply{inventoryClassPath, "", code, body})
			checkInventoryFailure(t, ctx, inventoryNamespaces, class, first, inventoryReply{inventoryOtherPath, "", code, body})
			checkInventoryFailure(t, ctx, inventoryNamespaces, class, first, other, pv, inventoryReply{inventoryPVPath, inventoryCursor, code, body})
		})
	}
}

func TestReadVolumeInventoryRejectsBeforeRequests(t *testing.T) {
	for _, ns := range [][2]string{
		{"", "tenant-a"}, {"tenant-z", ""}, {"same", "same"}, {"tenant-z", "../tenant-a"},
		{"Tenant", "tenant-a"}, {"tenant-z", "name.with.dots"}, {strings.Repeat("x", 64), "tenant-a"},
	} {
		t.Run(fmt.Sprint(ns), func(t *testing.T) {
			checkInventoryFailure(t, context.Background(), ns)
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		checkInventoryFailure(t, ctx, inventoryNamespaces)
	})
}
