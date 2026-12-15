package templateupdates

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

func catalogTestManifest(t *testing.T, doc []byte) []byte {
	t.Helper()
	m := Manifest{SchemaVersion: 2, MediaType: MediaOCIManifest, Config: &Descriptor{MediaType: catalogArtifactType, Size: 2, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("{}")))}, Layers: []Descriptor{layer("catalog.json", catalogLayerType, doc)}}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCatalogOCILayer(t *testing.T) {
	doc := catalogFixture(t)
	raw := catalogTestManifest(t, doc)
	check := func(b []byte) error {
		desc, err := catalogLayer(b, catalogArtifactType, "catalog.json", catalogLayerType, maxCatalogBytes)
		if err == nil && (desc.Size != int64(len(doc)) || desc.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(doc))) {
			t.Fatal("descriptor mismatch")
		}
		return err
	}
	if err := check(raw); err != nil {
		t.Fatal(err)
	}
	v11 := mutate(t, raw, func(m map[string]any) {
		m["artifactType"] = catalogArtifactType
		m["config"].(map[string]any)["mediaType"] = "application/vnd.oci.empty.v1+json"
	})
	if err := check(v11); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){
		"index":          func(m map[string]any) { m["mediaType"] = MediaOCIIndex },
		"wrong artifact": func(m map[string]any) { m["artifactType"] = catalogBundleType },
		"no config":      func(m map[string]any) { delete(m, "config") },
		"extra layer":    func(m map[string]any) { ls := m["layers"].([]any); m["layers"] = append(ls, ls[0]) },
		"title": func(m map[string]any) {
			m["layers"].([]any)[0].(map[string]any)["annotations"] = map[string]string{annotationTitle: "bundle.json"}
		},
		"size":   func(m map[string]any) { m["layers"].([]any)[0].(map[string]any)["size"] = maxCatalogBytes + 1 },
		"digest": func(m map[string]any) { m["layers"].([]any)[0].(map[string]any)["digest"] = "invalid" },
	} {
		t.Run(name, func(t *testing.T) {
			if check(mutate(t, raw, change)) == nil {
				t.Fatal("invalid layer accepted")
			}
		})
	}
}

func TestCatalogCertificateBinding(t *testing.T) {
	doc, err := parseCatalogDocument(catalogFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	c := certificate.Summary{SubjectAlternativeName: catalogIdentity, Extensions: certificate.Extensions{Issuer: catalogIssuer, BuildSignerURI: catalogIdentity, BuildConfigURI: catalogIdentity, SourceRepositoryURI: catalogRepoURL, SourceRepositoryRef: catalogRef, SourceRepositoryIdentifier: "1429848902", SourceRepositoryOwnerIdentifier: "341487370", RunnerEnvironment: "github-hosted", BuildTrigger: "workflow_dispatch", SourceRepositoryDigest: doc.Commit, RunInvocationURI: doc.RunRef + "/attempts/1"}}
	if err := checkCatalogCertificate(&c, doc); err != nil {
		t.Fatal(err)
	}
	c.BuildTrigger = "schedule"
	if err := checkCatalogCertificate(&c, doc); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*certificate.Summary){
		"issuer":        func(c *certificate.Summary) { c.Issuer = "https://example.org" },
		"identity":      func(c *certificate.Summary) { c.SubjectAlternativeName = "other" },
		"signer":        func(c *certificate.Summary) { c.BuildSignerURI = "other" },
		"config":        func(c *certificate.Summary) { c.BuildConfigURI = "other" },
		"repository":    func(c *certificate.Summary) { c.SourceRepositoryURI = "other" },
		"repository id": func(c *certificate.Summary) { c.SourceRepositoryIdentifier = "2" },
		"owner id":      func(c *certificate.Summary) { c.SourceRepositoryOwnerIdentifier = "1" },
		"ref":           func(c *certificate.Summary) { c.SourceRepositoryRef = "refs/heads/dev" },
		"runner":        func(c *certificate.Summary) { c.RunnerEnvironment = "self-hosted" },
		"push":          func(c *certificate.Summary) { c.BuildTrigger = "push" },
		"pull request":  func(c *certificate.Summary) { c.BuildTrigger = "pull_request" },
		"workflow run":  func(c *certificate.Summary) { c.BuildTrigger = "workflow_run" },
		"commit":        func(c *certificate.Summary) { c.SourceRepositoryDigest = strings.Repeat("a", 40) },
		"attempt":       func(c *certificate.Summary) { c.RunInvocationURI = doc.RunRef + "/attempts/2" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := c
			change(&bad)
			if checkCatalogCertificate(&bad, doc) == nil {
				t.Fatal("mismatched certificate accepted")
			}
		})
	}
}

func catalogTestStatement(t *testing.T, manifest []byte, doc *catalogDocument) []byte {
	t.Helper()
	return []byte(fmt.Sprintf(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"name":%q,"digest":{"sha256":"%x"}}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{"buildDefinition":{"externalParameters":{"workflow":{"path":%q,"repository":%q,"ref":%q}},"resolvedDependencies":[{"uri":"git+%s@%s","digest":{"gitCommit":%q}}]},"runDetails":{"metadata":{"invocationId":"%s/attempts/1"}}}}`, catalogSubject, sha256.Sum256(manifest), catalogWorkflow, catalogRepoURL, catalogRef, catalogRepoURL, catalogRef, doc.Commit, doc.RunRef))
}

func TestCatalogStatementBinding(t *testing.T) {
	raw := catalogFixture(t)
	doc, err := parseCatalogDocument(raw)
	if err != nil {
		t.Fatal(err)
	}
	manifest := catalogTestManifest(t, raw)
	payload := catalogTestStatement(t, manifest, doc)
	if err := checkCatalogStatement(payload, manifest, doc); err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{"https://slsa.dev/provenance/v1", catalogSubject, catalogWorkflow, catalogRef, doc.Commit, doc.RunRef, "attempts/1", "gitCommit", "sha256"} {
		t.Run(from, func(t *testing.T) {
			changed := bytes.Replace(payload, []byte(from), []byte("wrong"), 1)
			if checkCatalogStatement(changed, manifest, doc) == nil {
				t.Fatal("wrong provenance accepted")
			}
		})
	}
	if checkCatalogStatement(payload, []byte("other"), doc) == nil {
		t.Fatal("wrong manifest accepted")
	}
	double := mutate(t, payload, func(m map[string]any) { s := m["subject"].([]any); m["subject"] = append(s, s[0]) })
	if checkCatalogStatement(double, manifest, doc) == nil {
		t.Fatal("two subjects accepted")
	}
}

// The virtual CA supplies the SAN and issuer, not GitHub's custom extensions.
// Test its real DSSE/tlog/timestamp path separately from the claims above.
func TestCatalogVirtualSignature(t *testing.T) {
	tr, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := verify.NewVerifier(tr, verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))
	if err != nil {
		t.Fatal(err)
	}
	raw := catalogFixture(t)
	doc, err := parseCatalogDocument(raw)
	if err != nil {
		t.Fatal(err)
	}
	manifest := catalogTestManifest(t, raw)
	stmt := catalogTestStatement(t, manifest, doc)
	identity, err := verify.NewShortCertificateIdentity(catalogIssuer, "", catalogIdentity, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"rekor-v1", "rekor-v2"} {
		t.Run(version, func(t *testing.T) {
			attest := tr.Attest
			if version == "rekor-v2" {
				attest = tr.AttestHashedRekordV2
			}
			entity, err := attest(catalogIdentity, catalogIssuer, stmt)
			if err != nil {
				t.Fatal(err)
			}
			policy := func(b []byte) verify.PolicyBuilder {
				return verify.NewPolicy(verify.WithArtifact(bytes.NewReader(b)), verify.WithCertificateIdentity(identity))
			}
			result, err := verifier.Verify(entity, policy(manifest))
			if err != nil {
				t.Fatal(err)
			}
			if result.VerifiedIdentity == nil || len(result.VerifiedTimestamps) == 0 {
				t.Fatal("missing verified identity or time")
			}
			if _, err = verifier.Verify(entity, policy([]byte("other"))); err == nil {
				t.Fatal("wrong manifest accepted")
			}
		})
	}
}

// Public export run 48656411980. First prove it verifies as an export against
// the embedded root. The same bundle is not a catalog signature.
func TestCatalogRejectsPublishedExportIdentity(t *testing.T) {
	v, err := newCatalogVerifier()
	if err != nil {
		t.Fatal(err)
	}
	read := func(s string) []byte {
		b, err := os.ReadFile("testdata/catalog-export-example." + s + ".json")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	raw := catalogBytes{Manifest: read("oci"), Bundle: read("bundle"), Document: catalogFixture(t)}
	var b bundle.Bundle
	if err = b.UnmarshalJSON(raw.Bundle); err != nil {
		t.Fatal(err)
	}
	export := catalogRepoURL + "/.github/workflows/vm-artifact-export.yml@" + catalogRef
	identity, err := verify.NewShortCertificateIdentity(catalogIssuer, "", export, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = v.current.Load().Verify(&b, verify.NewPolicy(verify.WithArtifact(bytes.NewReader(raw.Manifest)), verify.WithCertificateIdentity(identity))); err != nil {
		t.Fatal(err)
	}
	if _, _, err = v.verifyCatalog(t.Context(), raw); err == nil || err.Error() != "catalog_wrong_identity" {
		t.Fatalf("export accepted or wrong reason: %v", err)
	}
}
