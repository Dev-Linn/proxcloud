package templateupdates

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

const (
	catalogRepoURL         = "https://github.com/mutex-solutions/proxcloud"
	catalogRef             = "refs/heads/main"
	catalogWorkflow        = ".github/workflows/vm-catalog.yml"
	catalogIdentity        = catalogRepoURL + "/" + catalogWorkflow + "@" + catalogRef
	catalogIssuer          = "https://token.actions.githubusercontent.com"
	catalogSubject         = "ghcr.io/mutex-solutions/proxcloud-vm-catalog"
	catalogArtifactType    = "application/vnd.proxcloud.vm-catalog.v1+json"
	catalogLayerType       = "application/vnd.proxcloud.vm-catalog.catalog.v1+json"
	catalogBundleType      = "application/vnd.proxcloud.vm-catalog.bundle.v1+json"
	catalogBundleLayerType = "application/vnd.dev.sigstore.bundle.v0.3+json"
)

// Snapshot of the public-good TUF target, not a trust root supplied by a mirror.
//
//go:embed sigstore_trusted_root.json
var embeddedCatalogRoot []byte

type signedCatalogVerifier struct {
	current atomic.Pointer[verify.Verifier]
	// LastRefresh reports when the embedded root was last successfully
	// refreshed from the Sigstore TUF CDN; zero when it never was (offline,
	// `off` mode, or only a failed refresh so far).
	LastRefresh atomic.Int64
}

func newCatalogVerifier() (*signedCatalogVerifier, error) {
	tr, err := root.NewTrustedRootFromJSON(embeddedCatalogRoot)
	if err != nil {
		return nil, err
	}
	v := new(signedCatalogVerifier)
	if err = v.install(tr); err != nil {
		return nil, err
	}
	return v, nil
}

func (v *signedCatalogVerifier) install(tr root.TrustedMaterial) error {
	// Design 6.2: one verified tlog entry and one verified observer timestamp
	// are required; certificate timestamps (CT logs, not the Rekor path this
	// design binds to) are not demanded.
	verifier, err := verify.NewVerifier(tr, verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))
	if err != nil {
		return err
	}
	v.current.Store(verifier)
	return nil
}

// Only the online refresh worker calls this. Verification of saved catalogs
// and offline uploads never initiates a TUF request or writes a cache file.
func (v *signedCatalogVerifier) refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	tr, err := root.FetchTrustedRootWithOptions(tuf.DefaultOptions().WithDisableLocalCache().WithContext(ctx))
	if err != nil {
		return err
	}
	if err = v.install(tr); err != nil {
		return err
	}
	v.LastRefresh.Store(time.Now().Unix())
	return nil
}

// Both artifacts have a single titled layer. The producer writes OCI 1.0
// (artifact type in config.mediaType); also accept the OCI 1.1 representation.
func catalogLayer(raw []byte, artifactType, title, media string, limit int64) (Descriptor, error) {
	invalid := catalogCode("catalog_invalid_manifest")
	if len(raw) == 0 || len(raw) > catalogManifestLimit {
		return Descriptor{}, invalid
	}
	m, err := strictObject(raw)
	if err != nil {
		return Descriptor{}, invalid
	}
	schema, _ := intOf(m["schemaVersion"])
	cfg, _ := m["config"].(map[string]any)
	kind, explicit := m["artifactType"]
	if !explicit {
		kind = cfg["mediaType"]
	}
	layers, _ := m["layers"].([]any)
	if schema != 2 || m["mediaType"] != MediaOCIManifest || kind != artifactType || len(layers) != 1 || cfg == nil {
		return Descriptor{}, invalid
	}
	layer, _ := layers[0].(map[string]any)
	annotations, _ := layer["annotations"].(map[string]any)
	size, _ := intOf(layer["size"])
	if annotations[annotationTitle] != title || layer["mediaType"] != media || size <= 0 || size > limit || !match(digestRE, layer["digest"]) {
		return Descriptor{}, invalid
	}
	return Descriptor{Digest: layer["digest"].(string), Size: size, MediaType: media}, nil
}

// checkCatalogManifest is the registry fetch path's manifest read: the bytes
// must hash to the reference they were fetched under (a tag pointer or an
// explicit digest) and be bounded like any other manifest read. The offline
// upload reuses it instead of re-implementing the check.
func checkCatalogManifest(raw []byte, reference string) error {
	if len(raw) == 0 || len(raw) > catalogManifestLimit {
		return catalogCode("catalog_invalid_size")
	}
	if catalogDigest(raw) != reference {
		return catalogCode("catalog_digest_mismatch")
	}
	return nil
}

// catalogLayerShape is the fetch path's manifest read for an upload whose
// manifest IS the reference: the bytes must be the bounded catalog manifest
// shape (the checkCatalogManifest bounds, then the manifest's own shape via
// catalogLayer) so a malformed upload keeps the shared checks' own refusal
// code instead of the binding's generic one.
func catalogLayerShape(manifest []byte) error {
	if len(manifest) == 0 || len(manifest) > catalogManifestLimit {
		return catalogCode("catalog_invalid_size")
	}
	_, err := catalogLayer(manifest, catalogArtifactType, "catalog.json", catalogLayerType, maxCatalogBytes)
	return err
}

// checkCatalogLayer binds one of the two artifacts to its blob: the single
// titled layer of the given artifact type, with the blob's digest and size
// equal to the bytes the path actually holds (a registry blob response or an
// uploaded catalog.json).
func checkCatalogLayer(manifest, blob []byte, artifactType, title, media string, limit int64) error {
	d, err := catalogLayer(manifest, artifactType, title, media, limit)
	if err != nil {
		return err
	}
	if d.Size != int64(len(blob)) || d.Digest != catalogDigest(blob) {
		return catalogCode("catalog_document_mismatch")
	}
	return nil
}

func checkCatalogCertificate(c *certificate.Summary, doc *catalogDocument) error {
	if c == nil || c.Issuer != catalogIssuer || c.SubjectAlternativeName != catalogIdentity || c.BuildSignerURI != catalogIdentity || c.BuildConfigURI != catalogIdentity ||
		c.SourceRepositoryURI != catalogRepoURL || c.SourceRepositoryRef != catalogRef || c.SourceRepositoryIdentifier != "1429848902" || c.SourceRepositoryOwnerIdentifier != "341487370" ||
		c.RunnerEnvironment != "github-hosted" || (c.BuildTrigger != "workflow_dispatch" && c.BuildTrigger != "schedule") {
		return catalogCode("catalog_wrong_identity")
	}
	if c.SourceRepositoryDigest != doc.Commit {
		return catalogCode("catalog_source_mismatch")
	}
	if c.RunInvocationURI != doc.RunRef+"/attempts/1" {
		return catalogCode("catalog_rerun")
	}
	return nil
}

// Decode the exact signed DSSE bytes with the same duplicate-key rejection as
// catalog.json. The cryptographic verification must precede this comparison.
func checkCatalogStatement(payload []byte, manifest []byte, doc *catalogDocument) error {
	m, err := strictObject(payload)
	if err != nil || m["_type"] != "https://in-toto.io/Statement/v1" || m["predicateType"] != "https://slsa.dev/provenance/v1" {
		return catalogCode("catalog_invalid_statement")
	}
	subjects, _ := m["subject"].([]any)
	if len(subjects) != 1 {
		return catalogCode("catalog_subject_mismatch")
	}
	sub, _ := subjects[0].(map[string]any)
	digests, _ := sub["digest"].(map[string]any)
	if !keysExact(sub, []string{"name", "digest"}) || sub["name"] != catalogSubject || len(digests) != 1 || digests["sha256"] != fmt.Sprintf("%x", sha256.Sum256(manifest)) {
		return catalogCode("catalog_subject_mismatch")
	}
	pred, _ := m["predicate"].(map[string]any)
	build, _ := pred["buildDefinition"].(map[string]any)
	external, _ := build["externalParameters"].(map[string]any)
	wf, _ := external["workflow"].(map[string]any)
	if wf["repository"] != catalogRepoURL || wf["path"] != catalogWorkflow || wf["ref"] != catalogRef {
		return catalogCode("catalog_wrong_workflow")
	}
	run, _ := pred["runDetails"].(map[string]any)
	metadata, _ := run["metadata"].(map[string]any)
	if metadata["invocationId"] != doc.RunRef+"/attempts/1" {
		return catalogCode("catalog_rerun")
	}
	deps, _ := build["resolvedDependencies"].([]any)
	matches := 0
	for _, value := range deps {
		dep, _ := value.(map[string]any)
		if dep["uri"] != "git+"+catalogRepoURL+"@"+catalogRef {
			continue
		}
		digest, _ := dep["digest"].(map[string]any)
		if digest["gitCommit"] != doc.Commit {
			return catalogCode("catalog_source_mismatch")
		}
		matches++
	}
	if matches != 1 {
		return catalogCode("catalog_source_mismatch")
	}
	return nil
}

func (v *signedCatalogVerifier) verifyCatalog(ctx context.Context, raw catalogBytes) (*catalogDocument, catalogSigningTimes, error) {
	var times catalogSigningTimes
	if err := ctx.Err(); err != nil {
		return nil, times, err
	}
	verifier := v.current.Load()
	if verifier == nil {
		return nil, times, catalogCode("catalog_verifier_unavailable")
	}
	if len(raw.Document) > maxCatalogBytes || len(raw.Bundle) > catalogBundleLimit || len(raw.Manifest) > catalogManifestLimit {
		return nil, times, catalogCode("catalog_invalid_size")
	}
	var b bundle.Bundle
	if err := b.UnmarshalJSON(raw.Bundle); err != nil || b.GetDsseEnvelope() == nil || b.GetDsseEnvelope().GetPayloadType() != "application/vnd.in-toto+json" {
		return nil, times, catalogCode("catalog_invalid_bundle")
	}
	identity, err := verify.NewShortCertificateIdentity(catalogIssuer, "", catalogIdentity, "")
	if err != nil {
		return nil, times, err
	}
	result, err := verifier.Verify(&b, verify.NewPolicy(verify.WithArtifact(bytes.NewReader(raw.Manifest)), verify.WithCertificateIdentity(identity)))
	var wrongIdentity *verify.ErrNoMatchingCertificateIdentity
	if errors.As(err, &wrongIdentity) {
		return nil, times, catalogCode("catalog_wrong_identity")
	}
	if err != nil || result == nil || result.Signature == nil || result.Statement == nil || result.VerifiedIdentity == nil {
		return nil, times, catalogCode("catalog_signature_invalid")
	}
	if err := checkCatalogLayer(raw.Manifest, raw.Document, catalogArtifactType, "catalog.json", catalogLayerType, maxCatalogBytes); err != nil {
		return nil, times, err
	}
	doc, err := parseCatalogDocument(raw.Document)
	if err != nil {
		return nil, times, fmt.Errorf("%w: %v", catalogCode("catalog_invalid_document"), err)
	}
	if err := checkCatalogCertificate(result.Signature.Certificate, doc); err != nil {
		return nil, times, err
	}
	if err := checkCatalogStatement(b.GetDsseEnvelope().GetPayload(), raw.Manifest, doc); err != nil {
		return nil, times, err
	}
	material, err := b.VerificationContent()
	if err != nil || material.Certificate() == nil {
		return nil, times, catalogCode("catalog_wrong_identity")
	}
	times.NotBefore = material.Certificate().NotBefore
	for _, ts := range result.VerifiedTimestamps {
		times.Verified = append(times.Verified, ts.Timestamp)
	}
	if err := times.check(doc.GeneratedAt); err != nil {
		return nil, catalogSigningTimes{}, err
	}
	return doc, times, nil
}
