package function

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	distref "github.com/distribution/reference"
)

// ImageFollow is the opt-in choice for imageFollow. The tag is a name within
// the image's repository, never a second image reference.
type ImageFollow struct {
	Tag string `json:"tag"`
}

// TagFollowState is input to one sync, not part of an immutable Snapshot.
// Image is the serving snapshot's image. A nil Follow leaves any image alone.
type TagFollowState struct {
	Image  string
	Follow *ImageFollow
	Paused bool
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

var (
	manifestDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	followTagRe      = regexp.MustCompile(`^(?:` + distref.TagRegexp.String() + `)$`)
)

// CheckFollowTag refuses what is no tag. The message is the caller's to read.
func CheckFollowTag(tag string) error {
	if !followTagRe.MatchString(tag) {
		return errors.New("imageFollow.tag must be a tag of the image's repository: letters, digits, '_', '.' and '-', at most 128")
	}
	return nil
}

// CheckFollowImage refuses an image whose repository has no tag that can be followed. The message is the caller's to
// read.
func CheckFollowImage(image string) error {
	_, err := TagSync{}.repository(image)
	return err
}

// repository is image, parsed, when a tag of its repository can be followed.
func (sync TagSync) repository(image string) (distref.Named, error) {
	// Require an explicit host, even for Docker Hub. Check before normalizing
	// so neither a short name nor an alias can opt into the allow-list.
	host, _, ok := strings.Cut(image, "/")
	if !ok || !sync.allowed(host) {
		return nil, fmt.Errorf("imageFollow: a tag can be followed for an image that names %s as its registry (docker.io/library/nginx, not nginx)", strings.Join(FollowRegistries, ", "))
	}
	named, err := distref.ParseNormalizedNamed(image)
	if err != nil || distref.Domain(named) != host {
		return nil, errors.New("imageFollow: the function's image is no valid image reference")
	}
	return named, nil
}

// Reconcile returns a proposed digest-pinned image, or "" for no change.
// Only a successful rollout should change the serving state: a rejected
// proposal remains eligible on the next read. Never cache a failed read.
func (sync TagSync) Reconcile(ctx context.Context, s TagFollowState) (string, error) {
	if s.Follow == nil || s.Paused {
		return "", nil
	}
	named, err := sync.repository(s.Image)
	if err != nil {
		return "", err
	}
	if err := CheckFollowTag(s.Follow.Tag); err != nil {
		return "", err
	}
	repo := distref.TrimNamed(named)
	if sync.Resolver == nil {
		return "", errors.New("imageFollow has no digest resolver")
	}
	digest, err := sync.Resolver.Resolve(ctx, repo.Name(), s.Follow.Tag)
	if err != nil {
		return "", err
	}
	if !manifestDigestRe.MatchString(digest) {
		return "", errors.New("invalid resolved manifest digest")
	}
	// Only a pin is what it was. An image by tag is pulled again at each start,
	// by a tag that need not be the followed one: it is pinned once, also where
	// both tags name the same digest now.
	if pin, ok := named.(distref.Canonical); ok && pin.Digest().String() == digest {
		return "", nil
	}
	return repo.Name() + "@" + digest, nil
}
