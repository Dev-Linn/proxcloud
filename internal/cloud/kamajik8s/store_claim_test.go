package kamajik8s

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	storeClaimTestUID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	storeClaimTestRV  = "opaque:a/B+9="
	storeClaimTestOp  = "11111111-2222-4333-8444-5555555555ab"
	storeClaimTestNil = "00000000-0000-0000-0000-000000000000"
)

func storeClaimTestRequest() StoreClaimRequest {
	return StoreClaimRequest{
		Namespace: "tenant-store", Component: "objectstore", InstallationID: "pi-0123abcd",
		Operation: storeClaimTestOp, SizeGiB: 100,
	}
}

// Independent wire fixture: the POST has no status, generated metadata or
// caller-controlled spec fields. New PVCs may have server-managed metadata.
func storeClaimTestJSON(r StoreClaimRequest, storage string, created bool) string {
	var metadata, status string
	if created {
		metadata = fmt.Sprintf(`,"uid":%q,"resourceVersion":%q,
			"finalizers":["kubernetes.io/pvc-protection"],"managedFields":[{"manager":"private-details"}]`, storeClaimTestUID, storeClaimTestRV)
		status = `,"status":{"phase":"Pending"}`
	}
	return fmt.Sprintf(`{"apiVersion":"v1","kind":"PersistentVolumeClaim",
		"metadata":{"name":"%s-data","namespace":%q,"annotations":{
			"helm.sh/resource-policy":"keep","proxcloud.io/platform-installation":%q,
			"proxcloud.io/component":%q,"proxcloud.io/store-operation":%q}%s},
		"spec":{"accessModes":["ReadWriteOnce"],"volumeMode":"Filesystem","storageClassName":"std",
			"resources":{"requests":{"storage":%q}}}%s}`,
		r.Component, r.Namespace, r.InstallationID, r.Component, r.Operation, metadata, storage, status)
}

func storeClaimTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			t.Errorf("unexpected follow-up request %s %s", r.Method, r.RequestURI)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.TLS == nil || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-token" ||
			r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("expected a single authenticated TLS JSON POST")
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	// srv.Client follows redirects by default. The primitive must not rely on
	// a shared client policy or mutate it to prevent redirects.
	return &Client{rc: &restConfig{server: srv.URL, token: "fixture-token"}, http: srv.Client()}, &calls
}

func TestCreateStoreClaim(t *testing.T) {
	for _, tc := range []struct {
		component, namespace string
		size                 int
		responseSize         string
	}{
		{"objectstore", "a", 1, "1Gi"},
		{"objectstore-internal", "private-store", 1024, "1Ti"},
		{"objectstore", "tenant-store", 1024, "1024Gi"},
		{"objectstore-internal", strings.Repeat("a", 63), 65536, "64Ti"},
	} {
		t.Run(tc.responseSize, func(t *testing.T) {
			in := storeClaimTestRequest()
			in.Component, in.Namespace, in.SizeGiB = tc.component, tc.namespace, tc.size
			c, calls := storeClaimTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.RequestURI != "/api/v1/namespaces/"+in.Namespace+"/persistentvolumeclaims" {
					t.Errorf("unexpected URI: %q", r.RequestURI)
				}
				body, err := io.ReadAll(r.Body)
				var got, want map[string]any
				fixture := storeClaimTestJSON(in, strconv.Itoa(in.SizeGiB)+"Gi", false)
				if err != nil || json.Unmarshal(body, &got) != nil || json.Unmarshal([]byte(fixture), &want) != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("unexpected claim body: %s", body)
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, storeClaimTestJSON(in, tc.responseSize, true))
			})
			c.rc.server += "/"
			got, err := c.CreateStoreClaim(t.Context(), in)
			if err != nil || got != (StoreClaimCreated{UID: storeClaimTestUID, ResourceVersion: storeClaimTestRV}) || calls.Load() != 1 {
				t.Fatalf("got %+v, err %v, calls %d", got, err, calls.Load())
			}
		})
	}
}

func TestCreateStoreClaimInvalidNoIO(t *testing.T) {
	c, calls := storeClaimTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("invalid request sent") })
	check := func(client *Client, in StoreClaimRequest) {
		t.Helper()
		got, err := client.CreateStoreClaim(t.Context(), in)
		if !errors.Is(err, errStoreClaimRequest) || got != (StoreClaimCreated{}) {
			t.Errorf("invalid input: got %+v, %v", got, err)
		}
	}
	in := storeClaimTestRequest()
	for _, ns := range []string{"", "-a", "a-", "UPPER", "a.b", "a_b", "a/b", "../b", "a%2fb", "a?b", "a#b", "a\n", strings.Repeat("a", 64), "default", "kube-system", "kube-custom", "openshift"} {
		bad := in
		bad.Namespace = ns
		check(c, bad)
	}
	for _, component := range []string{"", "Objectstore", "objectstore-data", "objectstore/other"} {
		bad := in
		bad.Component = component
		check(c, bad)
	}
	for _, id := range []string{"", "pi-abcdefg1", "pi-0123ABCD", "pi-0123456", "pi-012345678", "ab-12345678"} {
		bad := in
		bad.InstallationID = id
		check(c, bad)
	}
	for _, op := range []string{"", "abc", storeClaimTestNil, strings.ToUpper(in.Operation), "{" + in.Operation + "}", strings.ReplaceAll(in.Operation, "-", "")} {
		bad := in
		bad.Operation = op
		check(c, bad)
	}
	for _, size := range []int{-1, 0, 65537} {
		bad := in
		bad.SizeGiB = size
		check(c, bad)
	}
	check(nil, in)
	check(&Client{}, in)
	check(&Client{rc: c.rc}, in)
	check(&Client{rc: c.rc, http: &http.Client{}}, in)
	check(&Client{rc: &restConfig{server: c.rc.server}, http: c.http}, in)
	check(&Client{rc: c.rc, http: &http.Client{Transport: storeClaimUnknownTransport{}}}, in)
	dialer := c.http.Transport.(*http.Transport).Clone()
	dialer.DialTLSContext = (&tls.Dialer{}).DialContext
	check(&Client{rc: c.rc, http: &http.Client{Transport: dialer}}, in)
	for _, server := range []string{"", "https://", "https://:123", "https://%", "https://127.0.0.1:", "https://127.0.0.1:0", "https://127.0.0.1:65536",
		strings.Replace(c.rc.server, "https:", "http:", 1),
		strings.Replace(c.rc.server, "//", "//private-details@", 1), c.rc.server + "?", c.rc.server + "?q=private-details", c.rc.server + "#",
		c.rc.server + "#private-details", c.rc.server + "/prefix", c.rc.server + "//", c.rc.server + "/../", c.rc.server + "/%2e", c.rc.server + "%2f"} {
		check(&Client{rc: &restConfig{server: server, token: "fixture-token"}, http: c.http}, in)
	}
	insecure := &tls.Config{InsecureSkipVerify: true}
	check(&Client{rc: &restConfig{server: c.rc.server, token: "fixture-token", tlsCfg: insecure}, http: c.http}, in)
	check(&Client{rc: c.rc, http: &http.Client{Transport: &http.Transport{TLSClientConfig: insecure}}}, in)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := c.CreateStoreClaim(ctx, in); !errors.Is(err, context.Canceled) || got != (StoreClaimCreated{}) || calls.Load() != 0 {
		t.Fatalf("canceled request: got %+v, %v, calls %d", got, err, calls.Load())
	}
}

type storeClaimUnknownTransport struct{}

func (storeClaimUnknownTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected transport call")
}

func TestCreateStoreClaimRefusesStatus(t *testing.T) {
	for _, code := range []int{200, 202, 204, 301, 302, 303, 307, 308, 401, 403, 404, 409, 422, 429, 500, 503} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			in := storeClaimTestRequest()
			c, calls := storeClaimTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "/private-details")
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(code)
				if code < 300 {
					_, _ = io.WriteString(w, storeClaimTestJSON(in, "100Gi", true))
				} else {
					_, _ = io.WriteString(w, `{"message":"private-details fixture-token"}`)
				}
			})
			got, err := c.CreateStoreClaim(t.Context(), in)
			if err != ErrStoreClaimUnconfirmed || NotFound(err) || got != (StoreClaimCreated{}) || calls.Load() != 1 {
				t.Fatalf("got %+v, err %v, calls %d", got, err, calls.Load())
			}
			if c.http.CheckRedirect != nil {
				t.Error("changed shared redirect policy")
			}
		})
	}
}

func TestCreateStoreClaimUnconfirmed(t *testing.T) {
	in := storeClaimTestRequest()
	valid := storeClaimTestJSON(in, "100Gi", true)
	for name, change := range map[string][2]string{
		"wrong version":      {`"v1"`, `"v2"`},
		"wrong kind":         {`"PersistentVolumeClaim"`, `"PersistentVolume"`},
		"namespace":          {`"tenant-store"`, `"other"`},
		"name":               {`"objectstore-data"`, `"objectstore-internal-data"`},
		"bad UID":            {storeClaimTestUID, "not-a-uid"},
		"zero UID":           {storeClaimTestUID, storeClaimTestNil},
		"uppercase UID":      {storeClaimTestUID, strings.ToUpper(storeClaimTestUID)},
		"operation as UID":   {storeClaimTestUID, in.Operation},
		"missing UID":        {`"uid"`, `"UID"`},
		"missing revision":   {`"resourceVersion"`, `"other"`},
		"empty revision":     {storeClaimTestRV, ""},
		"padded revision":    {storeClaimTestRV, " rv"},
		"control revision":   {storeClaimTestRV, `rv\u0000a`},
		"revision type":      {`"` + storeClaimTestRV + `"`, `1`},
		"long revision":      {storeClaimTestRV, strings.Repeat("a", 1025)},
		"component":          {`"objectstore"`, `"objectstore-internal"`},
		"installation":       {in.InstallationID, "pi-11111111"},
		"operation":          {in.Operation, storeClaimTestUID},
		"retention":          {`"keep"`, `"delete"`},
		"binding annotation": {`"annotations":{`, `"annotations":{"pv.kubernetes.io/bind-completed":"yes",`},
		"owner":              {`"metadata":{`, `"metadata":{"ownerReferences":[{}],`},
		"deletion":           {`"metadata":{`, `"metadata":{"deletionTimestamp":"private-details",`},
		"deletion grace":     {`"metadata":{`, `"metadata":{"deletionGracePeriodSeconds":0,`},
		"prebound":           {`"spec":{`, `"spec":{"volumeName":"pv",`},
		"volume attributes":  {`"spec":{`, `"spec":{"volumeAttributesClassName":"other",`},
		"selector":           {`"spec":{`, `"spec":{"selector":{},`},
		"clone":              {`"spec":{`, `"spec":{"dataSource":{"name":"other"},`},
		"source ref":         {`"spec":{`, `"spec":{"dataSourceRef":null,`},
		"storage class":      {`"std"`, `"other"`},
		"block":              {`"Filesystem"`, `"Block"`},
		"extra mode":         {`"ReadWriteOnce"`, `"ReadWriteOnce","ReadWriteMany"`},
		"wrong size":         {"100Gi", "101Gi"},
		"fraction":           {"100Gi", "100.0Gi"},
		"unit":               {"100Gi", "1Ti"},
		"bound":              {`"Pending"`, `"Bound"`},
		"missing phase":      {`"phase"`, `"other"`},
		"capacity":           {`"status":{`, `"status":{"capacity":{"storage":"100Gi"},`},
		"allocated":          {`"status":{`, `"status":{"allocatedResources":{},`},
		"conditions":         {`"status":{`, `"status":{"conditions":[{}],`},
		"duplicate root":     {`"apiVersion":`, `"apiVersion":"v1","apiVersion":`},
		"duplicate UID":      {`"uid":`, `"\u0075id":"bad","uid":`},
		"duplicate storage":  {`"storage":`, `"storage":"1Gi","storage":`},
		"duplicate ignored":  {`"manager":`, `"manager":"bad","manager":`},
		"invalid UTF8":       {"private-details", "\xff"},
		"invalid surrogate":  {"private-details", `\ud800`},
		"deep metadata":      {`"private-details"`, strings.Repeat("[", 65) + strings.Repeat("]", 65)},
	} {
		t.Run(name, func(t *testing.T) {
			body := strings.Replace(valid, change[0], change[1], 1)
			if body == valid || (name != "invalid UTF8" && !json.Valid([]byte(body))) {
				t.Fatal("broken test fixture")
			}
			storeClaimTestReject(t, in, body, false)
		})
	}
	for name, body := range map[string]string{
		"empty": "", "null": "null", "array": "[]", "truncated": valid[:len(valid)-1],
		"trailing object": valid + `{}`, "trailing junk": valid + "!", "trailing null": valid + "null",
		"too large": valid + strings.Repeat(" ", storeClaimResponseBytes+1-len(valid)),
		"chunked":   valid + strings.Repeat(" ", storeClaimResponseBytes+1-len(valid)),
	} {
		t.Run(name, func(t *testing.T) { storeClaimTestReject(t, in, body, name == "chunked") })
	}
}

func storeClaimTestReject(t *testing.T, in StoreClaimRequest, body string, chunked bool) {
	t.Helper()
	c, calls := storeClaimTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !chunked {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, body)
	})
	got, err := c.CreateStoreClaim(t.Context(), in)
	if err != ErrStoreClaimUnconfirmed || got != (StoreClaimCreated{}) || calls.Load() != 1 {
		t.Fatalf("got %+v, err %v, calls %d", got, err, calls.Load())
	}
}

func TestCreateStoreClaimCanceledInFlight(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in := storeClaimTestRequest()
	c, calls := storeClaimTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.(http.Flusher).Flush()
		cancel()
		_, _ = io.WriteString(w, storeClaimTestJSON(in, "100Gi", true))
	})
	got, err := c.CreateStoreClaim(ctx, in)
	if err != ErrStoreClaimUnconfirmed || got != (StoreClaimCreated{}) || calls.Load() != 1 {
		t.Fatalf("got %+v, err %v, calls %d", got, err, calls.Load())
	}
}

func TestCreateStoreClaimLostResponse(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) {
			in := storeClaimTestRequest()
			c, calls := storeClaimTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if !partial {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Length", "4096")
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, storeClaimTestJSON(in, "100Gi", true))
			})
			got, err := c.CreateStoreClaim(t.Context(), in)
			if got != (StoreClaimCreated{}) || calls.Load() != 1 || err != ErrStoreClaimUnconfirmed {
				t.Fatalf("got %+v, err %v, calls %d", got, err, calls.Load())
			}
		})
	}
}

func TestCreateStoreClaimResponseType(t *testing.T) {
	for _, tc := range []struct {
		mime  string
		valid bool
	}{
		{"application/json; charset=utf-8", true}, {"text/plain", false}, {"application/json; charset=iso-8859-1", false}, {"", false}, {"multiple", false},
	} {
		t.Run(tc.mime, func(t *testing.T) {
			in := storeClaimTestRequest()
			c, calls := storeClaimTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.mime == "multiple" {
					w.Header().Add("Content-Type", "text/plain")
				} else {
					w.Header().Set("Content-Type", tc.mime)
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, storeClaimTestJSON(in, "100Gi", true))
			})
			got, err := c.CreateStoreClaim(t.Context(), in)
			if calls.Load() != 1 || (tc.valid && (err != nil || got.UID != storeClaimTestUID)) || (!tc.valid && (err != ErrStoreClaimUnconfirmed || got != (StoreClaimCreated{}))) {
				t.Fatal("unexpected response type decision")
			}
		})
	}
}

func TestCreateStoreClaimUntrustedTLS(t *testing.T) {
	for _, name := range []string{"untrusted CA", "wrong hostname"} {
		t.Run(name, func(t *testing.T) {
			c, calls := storeClaimTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
			transport := c.http.Transport.(*http.Transport).Clone()
			if name == "untrusted CA" {
				transport.TLSClientConfig.RootCAs = x509.NewCertPool()
			} else {
				transport.TLSClientConfig.ServerName = "wrong.invalid"
			}
			c.http.Transport = transport
			got, err := c.CreateStoreClaim(t.Context(), storeClaimTestRequest())
			if calls.Load() != 0 || got != (StoreClaimCreated{}) || err != ErrStoreClaimUnconfirmed {
				t.Fatal("TLS failure must not confirm creation or leak diagnostics")
			}
		})
	}
}

func TestCreateStoreClaimTimeout(t *testing.T) {
	for _, headers := range []bool{false, true} {
		t.Run(fmt.Sprintf("headers=%t", headers), func(t *testing.T) {
			release := make(chan struct{})
			c, calls := storeClaimTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if headers {
					w.WriteHeader(http.StatusCreated)
					w.(http.Flusher).Flush()
				}
				<-release
			})
			defer close(release)
			c.http.Timeout = time.Second
			got, err := c.CreateStoreClaim(t.Context(), storeClaimTestRequest())
			if calls.Load() != 1 || err != ErrStoreClaimUnconfirmed || got != (StoreClaimCreated{}) {
				t.Fatal("timeout was not classified as uncertain")
			}
		})
	}
}
