package function

// resolve.go is the registry client behind image.follow: it reads the manifest digest of a public tag. The repository
// and the tag are a customer's words, so this is a security boundary:
//
//   - it connects only to the endpoints of publicRegistries. A repository picks one of them by its host and adds a
//     path to it, never a host of its own. Redirects are not followed, and the token endpoint is the one in the table:
//     the realm of a WWW-Authenticate challenge is not even read;
//   - it is anonymous. It takes no credentials, so none can be sent;
//   - a read is bounded in time and in every body it reads, and anything but the answer it expects is an error. An
//     error says nothing about the image: the caller changes nothing on it.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	distref "github.com/distribution/reference"
)

// registryEndpoint is where one registry is reached: the origin of its API, its token endpoint, and the service name
// a token is asked for.
type registryEndpoint struct{ api, token, service string }

var publicRegistries = map[string]registryEndpoint{
	"docker.io": {"https://registry-1.docker.io", "https://auth.docker.io/token", "registry.docker.io"},
	"ghcr.io":   {"https://ghcr.io", "https://ghcr.io/token", "ghcr.io"},
	"quay.io":   {"https://quay.io", "https://quay.io/v2/auth", "quay.io"},
}

// FollowRegistries are the hosts an image can be followed on, as an image reference names them.
var FollowRegistries = []string{"docker.io", "ghcr.io", "quay.io"}

const (
	// registryReadTime bounds one Resolve: the token and the manifest, bodies included.
	registryReadTime = 10 * time.Second
	// A token answer is about 4 KiB at most in practice; 4 MiB is the manifest size registries commit to.
	maxTokenAnswer    = 64 << 10
	maxRegistryToken  = 16 << 10
	maxManifestAnswer = 4 << 20
	// maxRetryAfter bounds how long a registry can ask to be left alone.
	maxRetryAfter = time.Hour
)

// manifestTypes are the manifests an image can be pinned to. The indexes are asked for with the rest, so a
// multi-platform tag resolves to its index and not to the manifest of a platform the registry picks: the pin names
// the index, and each machine pulls its own platform from it (TagSync.Reconcile compares pin with pin). The old
// schema 1 is not here: its digest is not the digest of the bytes served.
var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// RegistryUnavailable is a registry that cannot be asked now: it did not answer in time, answered 429 or a 5xx. It is
// about the registry and not about the image, so the caller leaves the registry alone for a while: RetryAfter at
// least, when the registry named a time.
type RegistryUnavailable struct {
	RetryAfter time.Duration
	Reason     string
}

func (e *RegistryUnavailable) Error() string { return "registry unavailable: " + e.Reason }

// errTagNotReadable: the registries answer 401, 403 or 404 for a private image and for one that does not exist.
var errTagNotReadable = errors.New("the tag does not exist or cannot be read without credentials")

// RegistryResolver is the DigestResolver of the public registries.
type RegistryResolver struct {
	endpoints map[string]registryEndpoint
	timeout   time.Duration
	client    *http.Client
}

func NewRegistryResolver() *RegistryResolver {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil               // as every registry client of the portal: the fixed hosts and nothing between
	tr.DisableCompression = true // a manifest is hashed as served
	tr.MaxResponseHeaderBytes = 64 << 10
	return &RegistryResolver{endpoints: publicRegistries, timeout: registryReadTime, client: &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Resolve is the digest repository:tag points at now. repository is fully qualified, as the planner passes it
// (docker.io/library/nginx). It asks with a HEAD, which Docker Hub does not count against the pull limit of the
// portal's address, and reads the manifest only where the registry names no digest.
func (r *RegistryResolver) Resolve(ctx context.Context, repository, tag string) (string, error) {
	host, path, _ := strings.Cut(repository, "/")
	ep, known := r.endpoints[host]
	named, err := distref.ParseNormalizedNamed(repository)
	if !known || err != nil || named.Name() != repository {
		return "", errors.New("not a repository of a public registry that can be followed")
	}
	if _, err := distref.WithTag(named, tag); err != nil {
		return "", errors.New("invalid tag")
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	_, body, err := r.ask(ctx, http.MethodGet, ep.token+"?"+url.Values{
		"service": {ep.service}, "scope": {"repository:" + path + ":pull"},
	}.Encode(), "", maxTokenAnswer)
	if err != nil {
		return "", err
	}
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return "", errors.New("the registry's token answer is not valid")
	}
	token := answer.Token
	if token == "" {
		token = answer.AccessToken
	}
	if token == "" || len(token) > maxRegistryToken || strings.ContainsFunc(token, func(c rune) bool { return c <= ' ' || c > '~' }) {
		return "", errors.New("the registry's token answer is not valid")
	}

	manifest := ep.api + "/v2/" + path + "/manifests/" + tag
	h, _, err := r.ask(ctx, http.MethodHead, manifest, token, 0)
	if err != nil {
		return "", err
	}
	digest, err := manifestDigest(h)
	if err != nil || digest != "" {
		return digest, err
	}
	h, body, err = r.ask(ctx, http.MethodGet, manifest, token, maxManifestAnswer)
	if err != nil {
		return "", err
	}
	if !json.Valid(body) { // cut off on the way: its hash would name an image that does not exist
		return "", errors.New("the registry's manifest is not valid")
	}
	served := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	if digest, err = manifestDigest(h); err != nil {
		return "", err
	}
	if digest != "" && digest != served {
		return "", errors.New("the registry names another digest than the manifest it served")
	}
	return served, nil
}

// manifestDigest is the digest a manifest answer names, "" when it names none. An answer that is no image manifest is
// an error whatever it names.
func manifestDigest(h http.Header) (string, error) {
	kind, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	known := false
	for _, t := range manifestTypes {
		known = known || t == kind
	}
	if err != nil || !known {
		return "", errors.New("the registry's answer is not an image manifest")
	}
	digest := h.Get("Docker-Content-Digest")
	if digest != "" && !manifestDigestRe.MatchString(digest) {
		return "", errors.New("the registry named an invalid manifest digest")
	}
	return digest, nil
}

// ask makes one request and returns the header and the body (at most limit bytes) of a 200. token is the anonymous
// pull token, "" when asking for one.
func (r *RegistryResolver) ask(ctx context.Context, method, target, token string, limit int64) (http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, nil, errors.New("invalid registry request")
	}
	req.Header.Set("User-Agent", "proxcloud-function-follow")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Accept", strings.Join(manifestTypes, ", "))
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := r.client.Do(req)
	if err != nil {
		return nil, nil, &RegistryUnavailable{Reason: err.Error()}
	}
	defer res.Body.Close()
	switch code := res.StatusCode; {
	case code == http.StatusOK:
	case code == http.StatusTooManyRequests || code >= 500:
		return nil, nil, &RegistryUnavailable{RetryAfter: retryAfter(res.Header.Get("Retry-After"), time.Now()), Reason: "status " + strconv.Itoa(code)}
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusNotFound:
		return nil, nil, errTagNotReadable
	default: // a redirect too
		return nil, nil, fmt.Errorf("the registry answered with status %d", code)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err == nil {
		// When the time is up the client hangs up, and the server may still end the body cleanly: a part of it then
		// reads like all of it.
		err = ctx.Err()
	}
	if err != nil {
		return nil, nil, &RegistryUnavailable{Reason: "the answer broke off: " + err.Error()}
	}
	if int64(len(body)) > limit {
		return nil, nil, errors.New("the registry's answer is too large")
	}
	return res.Header, body, nil
}

// retryAfter is a Retry-After header (seconds, or a date) as a time to wait from now: 0 for none or a bad one, and
// maxRetryAfter at most.
func retryAfter(v string, now time.Time) time.Duration {
	if s, err := strconv.Atoi(v); err == nil {
		return time.Duration(min(max(s, 0), int(maxRetryAfter/time.Second))) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		return min(max(at.Sub(now), 0), maxRetryAfter)
	}
	return 0
}
