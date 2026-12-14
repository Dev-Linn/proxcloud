package kamajik8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// StoreClaimRequest describes one new object store data claim. The caller must
// establish the dedicated namespace and persist the operation before the POST.
type StoreClaimRequest struct {
	Namespace, Component, InstallationID, Operation string
	SizeGiB                                         int
}

// StoreClaimCreated identifies a newly created Pending claim, not a bound disk.
type StoreClaimCreated struct {
	UID, ResourceVersion string
}

const storeClaimResponseBytes = 1 << 20

var (
	storeClaimNamespace    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	storeClaimInstallation = regexp.MustCompile(`^pi-[0-9a-f]{8}$`)
	errStoreClaimRequest   = errors.New("kubernetes api: invalid store claim request")
	// ErrStoreClaimUnconfirmed is the only failure after dispatch. Do not
	// classify it as a missing resource, a retryable read or a known rollback.
	ErrStoreClaimUnconfirmed = errors.New("kubernetes api: store claim creation not confirmed")
)

func storeClaimUUID(raw string) bool {
	id, err := uuid.Parse(raw)
	return err == nil && id != uuid.Nil && id.String() == raw
}

func (r StoreClaimRequest) valid() bool {
	return storeClaimNamespace.MatchString(r.Namespace) && !strings.HasPrefix(r.Namespace, "kube-") &&
		r.Namespace != "default" && r.Namespace != "openshift" &&
		(r.Component == "objectstore" || r.Component == "objectstore-internal") &&
		storeClaimInstallation.MatchString(r.InstallationID) && storeClaimUUID(r.Operation) &&
		r.SizeGiB >= 1 && r.SizeGiB <= 65536
}

func (r StoreClaimRequest) annotations() map[string]any {
	return map[string]any{
		"helm.sh/resource-policy":            "keep",
		"proxcloud.io/platform-installation": r.InstallationID,
		"proxcloud.io/component":             r.Component,
		"proxcloud.io/store-operation":       r.Operation,
	}
}

func storeClaimSpec(storage string) map[string]any {
	return map[string]any{
		"storageClassName": "std",
		"volumeMode":       "Filesystem",
		"accessModes":      []any{"ReadWriteOnce"},
		"resources":        map[string]any{"requests": map[string]any{"storage": storage}},
	}
}

// Only an HTTPS origin is supported: no inherited proxy path, query or userinfo.
func (c *Client) storeClaimURL(ns string) (string, error) {
	if c == nil || c.rc == nil || c.http == nil || c.http.Transport == nil {
		return "", errStoreClaimRequest
	}
	server, err := url.Parse(c.rc.server)
	if err != nil || server.Scheme != "https" || server.Hostname() == "" || server.User != nil ||
		strings.HasSuffix(server.Host, ":") || strings.ContainsAny(c.rc.server, "?#") ||
		server.RawPath != "" || (server.Path != "" && server.Path != "/") ||
		(c.rc.tlsCfg != nil && c.rc.tlsCfg.InsecureSkipVerify) {
		return "", errStoreClaimRequest
	}
	if port := server.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", errStoreClaimRequest
		}
	}
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok || tr == nil || tr.DialTLSContext != nil || tr.DialTLS != nil || tr.TLSClientConfig == nil || tr.TLSClientConfig.InsecureSkipVerify {
		return "", errStoreClaimRequest
	}
	server.Path = corePath("persistentvolumeclaims", ns)
	return server.String(), nil
}

// CreateStoreClaim sends one create-only request using the existing client.
// Its caller must fence and persist each send and its successful response.
// Even a conflict, cancellation, lost reply or unusable 201 is not permission
// to adopt, retry or clean up a claim. Only the returned UID identifies it.
func (c *Client) CreateStoreClaim(ctx context.Context, request StoreClaimRequest) (StoreClaimCreated, error) {
	if ctx == nil || !request.valid() {
		return StoreClaimCreated{}, errStoreClaimRequest
	}
	if err := ctx.Err(); err != nil {
		return StoreClaimCreated{}, err
	}
	endpoint, err := c.storeClaimURL(request.Namespace)
	if err != nil {
		return StoreClaimCreated{}, err
	}
	body, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"metadata": map[string]any{
			"name": request.Component + "-data", "namespace": request.Namespace,
			"annotations": request.annotations(),
		},
		"spec": storeClaimSpec(strconv.Itoa(request.SizeGiB) + "Gi"),
	})
	if err != nil {
		return StoreClaimCreated{}, errStoreClaimRequest
	}

	// RoundTrip does not follow redirects. Keep the client's timeout and TLS
	// transport, but do not expose a replayable body or change shared policy.
	timeout := c.http.Timeout
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return StoreClaimCreated{}, errStoreClaimRequest
	}
	req.GetBody = nil
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if token := c.rc.bearer(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else if c.rc.tlsCfg == nil || len(c.rc.tlsCfg.Certificates) == 0 {
		return StoreClaimCreated{}, errStoreClaimRequest
	}
	res, err := c.http.Transport.RoundTrip(req)
	if err != nil {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	defer res.Body.Close()
	media, params, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(res.Header.Values("Content-Type")) != 1 ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8"))) ||
		res.StatusCode != http.StatusCreated || res.ContentLength > storeClaimResponseBytes {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, storeClaimResponseBytes+1))
	if err != nil || ctx.Err() != nil || len(raw) > storeClaimResponseBytes || !utf8.Valid(raw) {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	created, err := request.confirm(raw)
	if ctx.Err() != nil {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	return created, err
}

func (r StoreClaimRequest) confirm(raw []byte) (StoreClaimCreated, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, ok := storeClaimValue(d, 0)
	obj, _ := value.(map[string]any)
	if !ok || len(obj) != 5 || obj["apiVersion"] != "v1" || obj["kind"] != "PersistentVolumeClaim" {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	if _, err := d.Token(); err != io.EOF {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	meta, _ := obj["metadata"].(map[string]any)
	uid, rv := strValue(meta["uid"]), strValue(meta["resourceVersion"])
	if meta["name"] != r.Component+"-data" || meta["namespace"] != r.Namespace || !storeClaimUUID(uid) || uid == r.Operation ||
		rv == "" || len(rv) > 1024 || strings.TrimSpace(rv) != rv || strings.IndexFunc(rv, unicode.IsControl) >= 0 ||
		!reflect.DeepEqual(meta["annotations"], r.annotations()) {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	for _, key := range []string{"ownerReferences", "deletionTimestamp", "deletionGracePeriodSeconds", "generateName"} {
		if _, present := meta[key]; present {
			return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
		}
	}
	// Exact spec/status exclude prebinding, selectors, clone sources, allocation
	// and other mutations. Kubernetes may canonicalize whole TiB quantities.
	status, _ := obj["status"].(map[string]any)
	if len(status) != 1 || status["phase"] != "Pending" {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	if !reflect.DeepEqual(obj["spec"], storeClaimSpec(strconv.Itoa(r.SizeGiB)+"Gi")) &&
		(r.SizeGiB%1024 != 0 || !reflect.DeepEqual(obj["spec"], storeClaimSpec(strconv.Itoa(r.SizeGiB/1024)+"Ti"))) {
		return StoreClaimCreated{}, ErrStoreClaimUnconfirmed
	}
	return StoreClaimCreated{UID: uid, ResourceVersion: rv}, nil
}

// Decode case-sensitive keys once, refusing duplicates even inside ignored
// server metadata. encoding/json's default map decoding is last-key-wins.
func storeClaimValue(d *json.Decoder, depth int) (any, bool) {
	if depth > 64 {
		return nil, false
	}
	tok, err := d.Token()
	if err != nil {
		return nil, false
	}
	switch tok {
	case json.Delim('{'):
		obj := make(map[string]any)
		for d.More() {
			k, err := d.Token()
			key, ok := k.(string)
			if _, dup := obj[key]; err != nil || !ok || dup || strings.ContainsRune(key, utf8.RuneError) {
				return nil, false
			}
			v, ok := storeClaimValue(d, depth+1)
			if !ok {
				return nil, false
			}
			obj[key] = v
		}
		end, err := d.Token()
		return obj, err == nil && end == json.Delim('}')
	case json.Delim('['):
		var items []any
		for d.More() {
			v, ok := storeClaimValue(d, depth+1)
			if !ok {
				return nil, false
			}
			items = append(items, v)
		}
		end, err := d.Token()
		return items, err == nil && end == json.Delim(']')
	default:
		return tok, !strings.ContainsRune(strValue(tok), utf8.RuneError)
	}
}
