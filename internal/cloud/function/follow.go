package function

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	distref "github.com/distribution/reference"
)

// ImageFollow is the opt-in choice for image.follow. The tag is a name within
// the image's repository, never a second image reference.
type ImageFollow struct {
	Tag string `json:"tag"`
}

// TagFollowState is input to one sync, not part of an immutable Snapshot.
// Image is the serving snapshot's image; ImageDigest is the manifest digest
// recorded for that deployment, if known. A nil Follow leaves any image alone.
type TagFollowState struct {
	Image       string
	ImageDigest string
	Follow      *ImageFollow
	Paused      bool
}

// PauseOnRollback keeps the choice but stops following until explicitly resumed.
// Apply it to the rolled-back state, not to a failed rollback attempt.
func (s TagFollowState) PauseOnRollback() TagFollowState {
	if s.Follow != nil {
		s.Paused = true
	}
	return s
}

// DigestResolver reads a manifest digest for a fully qualified repository and
// a separate tag. The core has no registry client.
type DigestResolver interface {
	Resolve(ctx context.Context, repository, tag string) (string, error)
}

// TagSync plans one image change. AllowedHosts lets the operator narrow the
// default public registries (nil: all three, an empty list: none).
type TagSync struct {
	AllowedHosts []string
	Resolver     DigestResolver
}

func (sync TagSync) allowed(host string) bool {
	switch host {
	case "ghcr.io", "docker.io", "quay.io":
		return sync.AllowedHosts == nil || slices.Contains(sync.AllowedHosts, host)
	}
	return false
}

var manifestDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Reconcile returns a proposed digest-pinned image, or "" for no change.
// Only a successful rollout should change the serving state: a rejected
// proposal remains eligible on the next read. Never cache a failed read.
func (sync TagSync) Reconcile(ctx context.Context, s TagFollowState) (string, error) {
	if s.Follow == nil || s.Paused {
		return "", nil
	}
	// Require an explicit host, even for Docker Hub. Check before normalizing
	// so neither a short name nor an alias can opt into the allow-list.
	host, _, ok := strings.Cut(s.Image, "/")
	if !ok || !sync.allowed(host) {
		return "", errors.New("image.follow requires an allowed registry host")
	}
	named, err := distref.ParseNormalizedNamed(s.Image)
	if err != nil || distref.Domain(named) != host {
		return "", errors.New("invalid image for image.follow")
	}
	repo := distref.TrimNamed(named)
	if _, err := distref.WithTag(repo, s.Follow.Tag); err != nil {
		return "", errors.New("invalid image.follow tag")
	}
	// A pin can name a multi-platform index while the runtime reports the
	// selected platform's manifest. Compare the pin first to avoid churn.
	current := s.ImageDigest
	if pin, ok := named.(distref.Canonical); ok {
		current = pin.Digest().String()
	}
	if current != "" && !manifestDigestRe.MatchString(current) {
		return "", errors.New("invalid current manifest digest")
	}
	if sync.Resolver == nil {
		return "", errors.New("image.follow has no digest resolver")
	}
	digest, err := sync.Resolver.Resolve(ctx, repo.Name(), s.Follow.Tag)
	if err != nil {
		return "", err
	}
	if !manifestDigestRe.MatchString(digest) {
		return "", errors.New("invalid resolved manifest digest")
	}
	if digest == current {
		return "", nil
	}
	return repo.Name() + "@" + digest, nil
}
