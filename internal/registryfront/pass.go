package registryfront

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"time"
)

// issuer is the `iss` of every pass, and the one Zot is set to take.
const issuer = "proxcloud"

// Kinds of login that the front treats apart (the claim proxcloud.kind). Every other kind is a customer's.
const (
	kindPortal = "portal" // the portal itself: pins, deletes, the list of repositories, the usage
	kindBuild  = "build"  // one build attempt: one repository, one tag
)

// pass is what the portal signs for a pull or a push: a JWT, EdDSA with an Ed25519 key. Zot reads the standard claims
// and `access`; `proxcloud` is for the front.
type pass struct {
	Issuer   string `json:"iss"`
	Audience string `json:"aud"` // the registry's host
	Expires  int64  `json:"exp"`
	Access   []struct {
		Type    string   `json:"type"`
		Name    string   `json:"name"`
		Actions []string `json:"actions"`
	} `json:"access"`
	Portal struct {
		Project    string `json:"project"`    // whose quota an upload counts against
		Kind       string `json:"kind"`       //
		QuotaBytes int64  `json:"quotaBytes"` // what the project may hold; none means nothing
		Tag        string `json:"tag"`        // the one tag a build may write its manifest under
	} `json:"proxcloud"`
}

// allows reports that the pass names exactly this repository with this action.
func (p *pass) allows(repository, action string) bool {
	for _, a := range p.Access {
		if a.Type == "repository" && a.Name == repository && slices.Contains(a.Actions, action) {
			return true
		}
	}
	return false
}

// readPass verifies the bearer of an Authorization header. nil: no pass, or not one for this registry and this moment.
func readPass(key ed25519.PublicKey, host, authorization string, now time.Time) (*pass, string) {
	scheme, token, _ := strings.Cut(authorization, " ")
	part := strings.Split(token, ".")
	if !strings.EqualFold(scheme, "bearer") || len(part) != 3 {
		return nil, ""
	}
	var raw [3][]byte
	for i := range part {
		var err error
		if raw[i], err = base64.RawURLEncoding.Strict().DecodeString(part[i]); err != nil {
			return nil, ""
		}
	}
	var head struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(raw[0], &head) != nil || head.Alg != "EdDSA" || !ed25519.Verify(key, []byte(part[0]+"."+part[1]), raw[2]) {
		return nil, ""
	}
	var p pass
	if json.Unmarshal(raw[1], &p) != nil || p.Issuer != issuer || p.Audience != host || now.Unix() >= p.Expires {
		return nil, ""
	}
	return &p, token
}

// ParseKey reads the public key the passes are verified with: PEM, "PUBLIC KEY", Ed25519.
func ParseKey(b []byte) (ed25519.PublicKey, error) {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("no PEM block")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("not an Ed25519 key")
	}
	return key, nil
}
