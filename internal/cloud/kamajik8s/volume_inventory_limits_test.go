package kamajik8s

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestReadVolumeInventoryBounds(t *testing.T) {
	class := inventoryReply{inventoryClassPath, "", 200, inventoryClass}
	first := inventoryPage(inventoryFirstPath, "", "", "11", inventoryClaim)
	for name, body := range map[string]string{
		"duplicate list field":                 strings.Replace(first.body, `"items":`, `"items":[],"items":`, 1),
		"duplicate nested field":               strings.Replace(first.body, `"uid":`, `"u\u0069d":"old","uid":`, 1),
		"extra JSON":                           first.body + ` {}`,
		"truncated":                            first.body[:len(first.body)-2],
		"empty body":                           "",
		"too deep":                             strings.Replace(first.body, `"items":`, `"extra":`+strings.Repeat("[", 75)+strings.Repeat("]", 75)+`,"items":`, 1),
		"oversize valid prefix":                first.body + strings.Repeat(" ", volumePageBytes),
		"remaining count missing continuation": strings.Replace(first.body, `"continue":`, `"remainingItemCount":1,"continue":`, 1),
		"remaining count malformed":            strings.Replace(first.body, `"continue":`, `"remainingItemCount":"0","continue":`, 1),
		"oversized token":                      inventoryPage(inventoryFirstPath, "", strings.Repeat("x", 4097), "11").body,
		"invalid utf8":                         strings.Replace(first.body, "claim-id", "bad\xff", 1),
	} {
		t.Run(name, func(t *testing.T) {
			checkInventoryFailure(t, t.Context(), inventoryNamespaces, class, inventoryReply{inventoryFirstPath, "", 200, body})
		})
	}
	t.Run("short final page", func(t *testing.T) {
		p := inventoryPage(inventoryFirstPath, "", "next", "11", inventoryClaim)
		p.body = strings.Replace(p.body, `"continue":`, `"remainingItemCount":1,"continue":`, 1)
		checkInventoryFailure(t, t.Context(), inventoryNamespaces, class, p, inventoryPage(inventoryFirstPath, "next", "", "11"))
	})
	t.Run("pagination budget", func(t *testing.T) {
		replies := []inventoryReply{class}
		cursor := ""
		for i := 1; i < volumeInventoryPages; i++ {
			next := fmt.Sprint(i)
			replies = append(replies, inventoryPage(inventoryFirstPath, cursor, next, "11"))
			cursor = next
		}
		checkInventoryFailure(t, t.Context(), inventoryNamespaces, replies...)
	})
	t.Run("response budget", func(t *testing.T) {
		c := inventoryServer(t, class)
		r := volumeReader{client: c, pagesLeft: 1, bytesLeft: len(inventoryClass) - 1}
		if obj, err := r.get(t.Context(), inventoryClassPath, nil); err == nil || obj != nil {
			t.Fatal("byte limit ignored")
		}
	})
	t.Run("no redirect", func(t *testing.T) {
		c := testServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != inventoryClassPath {
				t.Error("followed a redirect")
			}
			http.Redirect(w, r, "/unexpected", 302)
		})
		if result, err := c.ReadVolumeInventory(t.Context(), inventoryNamespaces); err == nil || result != nil {
			t.Fatal("redirect accepted")
		}
	})
}

func TestReadVolumeInventoryMinimizesData(t *testing.T) {
	pv := strings.Replace(inventoryPV, `"phase":`, `"conditions":[{"message":"private-marker"}],"phase":`, 1)
	pv = strings.Replace(pv, `"volumeHandle":"one"`, `"volumeHandle":"fixture","volumeAttributes":{"opaque":"private-marker"},"nodePublishSecretRef":{"name":"private-marker"}`, 1)
	claim := strings.Replace(inventoryClaim, `"namespace":`, `"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"private-marker","proxcloud.io/component":"objectstore"},"namespace":`, 1)
	claim = strings.Replace(claim, `"metadata":`, `"status":{"conditions":[{"message":"private-marker"}],"allocatedResources":{"storage":"1Gi","unused":"private-marker"}},"metadata":`, 1)
	c := inventoryServer(t, inventoryReply{inventoryClassPath, "", 200, inventoryClass}, inventoryPage(inventoryFirstPath, "", "", "11", claim), inventoryPage(inventoryOtherPath, "", "", "22"), inventoryPage(inventoryPVPath, "", "", "33", pv))
	got, err := c.ReadVolumeInventory(t.Context(), inventoryNamespaces)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(got)
	if len(got.Claims[0]["status"].(map[string]any)["conditions"].([]any)) == 0 {
		t.Fatal("lost pending condition")
	}
	if err != nil || strings.Contains(string(encoded), "private-marker") || !strings.Contains(string(encoded), "objectstore") || !strings.Contains(string(encoded), "fixture") {
		t.Fatal("inventory projection failed")
	}
}

func TestReadVolumeInventoryRejectsAmbiguousInput(t *testing.T) {
	for _, tc := range []struct{ name, server string }{
		{"server query", "?scope=other"}, {"server fragment", "#unexpected"}, {"server path traversal", "/../different"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
				t.Error("contacted an invalid server path")
				w.WriteHeader(400)
			})
			c.rc.server += tc.server
			if got, err := c.ReadVolumeInventory(t.Context(), inventoryNamespaces); err == nil || got != nil {
				t.Fatal("accepted invalid server")
			}
		})
	}
	class := inventoryReply{inventoryClassPath, "", 200, inventoryClass}
	for name, body := range map[string]string{
		"unpaired surrogate": strings.Replace(inventoryClaim, "claim-id", `bad\uD800`, 1),
		"whitespace UID":     strings.Replace(inventoryClaim, "claim-id", " claim-id", 1),
		"bad name":           strings.Replace(inventoryClaim, `"data"`, `"name/other"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			checkInventoryFailure(t, t.Context(), inventoryNamespaces, class, inventoryPage(inventoryFirstPath, "", "", "11", body))
		})
	}
}

func TestReadVolumeInventoryBoundReference(t *testing.T) {
	pv := strings.Replace(inventoryPV, `"Available"`, `"Bound"`, 1)
	pv = strings.Replace(pv, `"csi":`, `"claimRef":{"namespace":"tenant-z","name":"data","uid":"claim-id"},"csi":`, 1)
	c := inventoryServer(t, inventoryReply{inventoryClassPath, "", 200, inventoryClass}, inventoryPage(inventoryFirstPath, "", "", "11", inventoryClaim), inventoryPage(inventoryOtherPath, "", "", "22"), inventoryPage(inventoryPVPath, "", "", "33", pv))
	got, err := c.ReadVolumeInventory(t.Context(), inventoryNamespaces)
	if err != nil || len(got.PVs) != 1 || len(got.Claims) != 1 {
		t.Fatal("expected one bound volume", err)
	}
	ref := got.PVs[0]["spec"].(map[string]any)["claimRef"].(map[string]any)
	if ref["namespace"] != "tenant-z" || ref["name"] != "data" || ref["uid"] != "claim-id" {
		t.Fatal("claim identity lost")
	}
}

func TestReadVolumeInventoryRejectsCompetingSourcesBeforeProjection(t *testing.T) {
	class := inventoryReply{inventoryClassPath, "", 200, inventoryClass}
	first := inventoryPage(inventoryFirstPath, "", "", "11")
	other := inventoryPage(inventoryOtherPath, "", "", "22")
	for name, field := range map[string]string{
		"local":  `"local":{"path":"/fixture"}`,
		"nfs":    `"nfs":{"server":"fixture.invalid","path":"/fixture"}`,
		"legacy": `"awsElasticBlockStore":{"volumeID":"test-only"}`,
		"future": `"newVolumeSource":{"volume":"test-only"}`,
		"empty":  `"hostPath":{}`,
		"null":   `"local":null`,
	} {
		t.Run(name, func(t *testing.T) {
			pv := strings.Replace(inventoryPV, `"csi":`, field+`,"csi":`, 1)
			checkInventoryFailure(t, t.Context(), inventoryNamespaces, class, first, other,
				inventoryPage(inventoryPVPath, "", "", "33", pv))
		})
	}
}

func TestReadVolumeInventoryAcceptsCSIVolumeOptions(t *testing.T) {
	// These fields are not alternate volume sources. The reader can ignore
	// options it does not need, but must retain the accounting fields.
	options := `"accessModes":["ReadWriteOnce"],"capacity":{"storage":"100Gi"},` +
		`"storageClassName":"std","volumeMode":"Filesystem","persistentVolumeReclaimPolicy":"Retain",` +
		`"mountOptions":["noatime"],"nodeAffinity":{},"volumeAttributesClassName":"fixture",`
	pv := strings.Replace(inventoryPV, `"csi":`, options+`"csi":`, 1)
	c := inventoryServer(t, inventoryReply{inventoryClassPath, "", 200, inventoryClass},
		inventoryPage(inventoryFirstPath, "", "", "11"), inventoryPage(inventoryOtherPath, "", "", "22"),
		inventoryPage(inventoryPVPath, "", "", "33", pv))
	got, err := c.ReadVolumeInventory(t.Context(), inventoryNamespaces)
	if err != nil || got == nil || len(got.PVs) != 1 {
		t.Fatal("expected a CSI volume with ordinary options", err)
	}
	spec := got.PVs[0]["spec"].(map[string]any)
	csi := spec["csi"].(map[string]any)
	if spec["capacity"].(map[string]any)["storage"] != "100Gi" || csi["volumeHandle"] != "one" || csi["driver"] != "driver.example.org" ||
		spec["storageClassName"] != "std" || spec["volumeMode"] != "Filesystem" || spec["nodeAffinity"] == nil {
		t.Fatal("lost capacity, placement or CSI identity")
	}
}

func TestReadVolumeInventoryRejectsUnknownVolumeSource(t *testing.T) {
	class := inventoryReply{inventoryClassPath, "", 200, inventoryClass}
	first := inventoryPage(inventoryFirstPath, "", "", "11")
	other := inventoryPage(inventoryOtherPath, "", "", "22")
	for _, phase := range []string{"Bound", "Released", "Failed", "", "unknown"} {
		for _, ref := range []string{"", `,"claimRef":{"namespace":"other","name":"data"}`} {
			pv := `{"metadata":{"name":"pv-a","uid":"pv-uid","resourceVersion":"4"},"status":{"phase":"` + phase + `"},"spec":{"csi":{"driver":"driver.example.org","volumeHandle":"one"}` + ref + `}}`
			t.Run(phase+fmt.Sprint(len(ref)), func(t *testing.T) {
				checkInventoryFailure(t, t.Context(), inventoryNamespaces, class, first, other, inventoryPage(inventoryPVPath, "", "", "33", pv))
			})
		}
	}
	for name, spec := range map[string]string{
		"missing source":   `{}`,
		"empty source":     `{"local":{}}`,
		"null CSI":         `{"csi":null}`,
		"two sources":      `{"local":{"path":"/fixture"},"nfs":{"server":"fixture.invalid","path":"/fixture"}}`,
		"numeric class":    `{"local":{"path":"/fixture"},"storageClassName":1}`,
		"non-CSI, bad ref": `{"nfs":{"server":"fixture.invalid","path":"/fixture"},"claimRef":{"name":"data"}}`,
		"empty driver":     `{"csi":{"driver":"","volumeHandle":"one"}}`,
		"missing driver":   `{"csi":{"volumeHandle":"one"}}`,
		"missing handle":   `{"csi":{"driver":"example.org"}}`,
		"invalid ref":      `{"csi":{"driver":"example.org","volumeHandle":"one"},"claimRef":"bad"}`,
		"incomplete ref":   `{"csi":{"driver":"example.org","volumeHandle":"one"},"claimRef":{"name":"data"}}`,
		"invalid UID":      `{"csi":{"driver":"example.org","volumeHandle":"one"},"claimRef":{"namespace":"tenant-a","name":"data","uid":123}}`,
	} {
		t.Run(name, func(t *testing.T) {
			pv := `{"metadata":{"name":"pv-one","uid":"pv-id","resourceVersion":"3"},"status":{"phase":"Available"},"spec":` + spec + `}`
			checkInventoryFailure(t, t.Context(), inventoryNamespaces, class, first, other, inventoryPage(inventoryPVPath, "", "", "33", pv))
		})
	}
}

// A volume with one non-CSI source is listed with what says whose it is and which claims it can bind, and without its
// source: the caller decides whether it is in the way.
func TestReadVolumeInventoryListsNonCSIVolumes(t *testing.T) {
	const pv = `{"metadata":{"name":"pv-one","uid":"pv-id","resourceVersion":"3","annotations":{"volume.beta.kubernetes.io/storage-class":"old"}},"status":{"phase":"Bound"},` +
		`"spec":{"storageClassName":"manual","claimRef":{"namespace":"media","name":"data","uid":"claim-id"},"nfs":{"server":"private-marker","path":"/x"}}}`
	c := inventoryServer(t, inventoryReply{inventoryClassPath, "", 200, inventoryClass},
		inventoryPage(inventoryFirstPath, "", "", "11"), inventoryPage(inventoryOtherPath, "", "", "22"), inventoryPage(inventoryPVPath, "", "", "33", pv))
	got, err := c.ReadVolumeInventory(t.Context(), inventoryNamespaces)
	if err != nil || len(got.PVs) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	spec := got.PVs[0]["spec"].(map[string]any)
	if spec["storageClassName"] != "old" || spec["claimRef"].(map[string]any)["namespace"] != "media" || len(spec["csi"].(map[string]any)) != 0 || strings.Contains(fmt.Sprint(spec), "private-marker") {
		t.Fatalf("projection %+v", spec)
	}
}
