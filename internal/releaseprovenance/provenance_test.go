package releaseprovenance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testBaseArchiveSHA = "231df284269fb655489635de17f29e3b142f9f1a502f5faab1e595cb2127f46f"
	testBaseCommit     = "04dfcbb7128982d78b63a2ecb15f6d20c7305f44"
)

func TestPinnedUpstreamBaseMatchesApprovedGitObject(t *testing.T) {
	repo := filepath.Clean(filepath.Join("..", ".."))
	skipShallowCheckoutWithoutPinnedBase(t, repo)

	manifest, err := VerifyPinnedUpstream(context.Background(), repo)
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/QuantumNous/new-api", manifest.CanonicalURL)
	assert.Equal(t, testBaseCommit, manifest.Commit)
	assert.Equal(t, "38cb6ab1d0b025ac4ed4968cee8691787e0c816b", manifest.GitTree)
	assert.Equal(t, testBaseArchiveSHA, manifest.SourceArchiveSHA256)
	assert.Equal(t, "8486a10c4393cee1c25392769ddd3b2d6c242d6ec7928e1414efff7dfb2f07ef", manifest.LicenseSHA256)
	assert.Equal(t, "528067fcdf4f9d7e3fdb489d02cbdd36a0efa63fc2eb1686340612c26beb9f33", manifest.NoticeSHA256)
	assert.Equal(t, "7c653bfa672402ad1600d233ed3236f10f5e63cffdf954b65ab88dbc4c30d408", manifest.ThirdPartySHA256)
}

func TestGenerateSourceProvenanceBindsCleanExactRevision(t *testing.T) {
	fixture := newGitFixture(t)
	revision := fixture.releaseCommit(t)
	sourceSBOM := fixture.externalFile(t, "source-sbom.spdx.json", []byte(`{"spdxVersion":"SPDX-2.3"}`))
	archivePath := filepath.Join(t.TempDir(), "new-api-"+revision+".tar.gz")
	stages := make([]string, 0, 8)

	provenance, err := GenerateSource(context.Background(), SourceRequest{
		RepoDir:        fixture.dir,
		Revision:       revision,
		SourceURI:      "https://github.com/mlhjyx/new-api/tree/" + revision,
		ArchiveURI:     "https://github.com/mlhjyx/new-api/releases/download/source-" + revision + "/new-api-" + revision + ".tar.gz",
		ArchivePath:    archivePath,
		SourceSBOMPath: sourceSBOM,
		Progress:       func(stage string) { stages = append(stages, stage) },
	})
	require.NoError(t, err)

	assert.Equal(t, "new-api-source-provenance/v1", provenance.SchemaVersion)
	assert.Equal(t, fixture.baseCommit, provenance.Upstream.Commit)
	assert.Equal(t, revision, provenance.Fork.Commit)
	assert.Equal(t, fixture.git(t, "rev-parse", revision+"^{tree}"), provenance.Fork.GitTree)
	assert.Equal(t, sha256File(t, archivePath), provenance.CorrespondingSource.ArchiveSHA256)
	assert.Equal(t, sha256File(t, sourceSBOM), provenance.SBOM.SourceDependencySHA256)
	assert.Equal(t, fixture.gitObjectFileSHA(t, revision, "LICENSE"), provenance.License.LicenseSHA256)
	assert.Equal(t, fixture.gitObjectFileSHA(t, revision, "NOTICE"), provenance.License.NoticeSHA256)
	assert.Equal(t, fixture.gitObjectFileSHA(t, revision, "THIRD-PARTY-LICENSES.md"), provenance.License.ThirdPartySHA256)
	assert.Regexp(t, `^[0-9a-f]{64}$`, provenance.Fork.PatchSeriesSHA256)
	assert.Regexp(t, `^[0-9a-f]{64}$`, provenance.Fork.PatchedTreeSHA256)
	assert.Regexp(t, `^[0-9a-f]{64}$`, provenance.Build.RecipeSHA256)
	assert.Regexp(t, `^[0-9a-f]{64}$`, provenance.Build.ModuleGraphSHA256)
	assert.Equal(t, []string{
		"validate-inputs",
		"verify-upstream",
		"compute-fork",
		"compute-module-graph",
		"digest-source-sbom",
		"archive-corresponding-source",
		"bind-release-licenses",
		"complete",
	}, stages)

	bytesOne, err := MarshalSourceProvenance(provenance)
	require.NoError(t, err)
	bytesTwo, err := MarshalSourceProvenance(provenance)
	require.NoError(t, err)
	assert.Equal(t, bytesOne, bytesTwo)

	decoded, err := DecodeSourceProvenance(bytesOne)
	require.NoError(t, err)
	assert.Equal(t, provenance, decoded)
}

func TestSourceRecoveryReproducesOriginalBytesAndRejectsChangedSBOMIdentity(t *testing.T) {
	fixture := newGitFixture(t)
	revision := fixture.releaseCommit(t)
	originalSBOM := fixture.externalFile(t, "original.spdx.json", []byte(`{"spdxVersion":"SPDX-2.3","creationInfo":{"created":"2026-09-05T00:00:00Z"}}`))
	newSBOM := fixture.externalFile(t, "new.spdx.json", []byte(`{"spdxVersion":"SPDX-2.3","creationInfo":{"created":"2026-09-05T00:01:00Z"}}`))
	generate := func(sbom string) ([]byte, []byte) {
		t.Helper()
		archive := filepath.Join(t.TempDir(), "source.tar.gz")
		provenance, err := GenerateSource(context.Background(), SourceRequest{
			RepoDir: fixture.dir, Revision: revision,
			SourceURI:   "https://github.com/mlhjyx/new-api/tree/" + revision,
			ArchiveURI:  "https://github.com/mlhjyx/new-api/releases/download/source-" + revision + "/new-api-" + revision + ".tar.gz",
			ArchivePath: archive, SourceSBOMPath: sbom,
		})
		require.NoError(t, err)
		encoded, err := MarshalSourceProvenance(provenance)
		require.NoError(t, err)
		archiveBytes, err := os.ReadFile(archive)
		require.NoError(t, err)
		return encoded, archiveBytes
	}
	original, archive := generate(originalSBOM)
	recovered, recoveredArchive := generate(originalSBOM)
	assert.Equal(t, original, recovered)
	assert.Equal(t, archive, recoveredArchive)
	changed, changedArchive := generate(newSBOM)
	assert.NotEqual(t, original, changed, "a fresh scanner timestamp must not replace published provenance")
	assert.Equal(t, archive, changedArchive)
}

func TestGenerateSourceProvenanceFailsClosedForDirtyOrIncompleteInputs(t *testing.T) {
	fixture := newGitFixture(t)
	revision := fixture.releaseCommit(t)
	sourceSBOM := fixture.externalFile(t, "source-sbom.spdx.json", []byte(`{"spdxVersion":"SPDX-2.3"}`))
	request := SourceRequest{
		RepoDir:        fixture.dir,
		Revision:       revision,
		SourceURI:      "https://github.com/mlhjyx/new-api/tree/" + revision,
		ArchiveURI:     "https://github.com/mlhjyx/new-api/releases/download/source-" + revision + "/new-api-" + revision + ".tar.gz",
		ArchivePath:    filepath.Join(t.TempDir(), "source.tar.gz"),
		SourceSBOMPath: sourceSBOM,
	}

	require.NoError(t, os.WriteFile(filepath.Join(fixture.dir, "Dockerfile"), []byte("dirty\n"), 0o644))
	_, err := GenerateSource(context.Background(), request)
	assert.ErrorContains(t, err, "clean")

	fixture.git(t, "checkout", "--", "Dockerfile")
	require.NoError(t, os.Remove(filepath.Join(fixture.dir, "go.sum")))
	fixture.git(t, "add", "go.sum")
	fixture.git(t, "commit", "-m", "test: omit locked build input")
	request.Revision = fixture.git(t, "rev-parse", "HEAD")
	request.SourceURI = "https://github.com/mlhjyx/new-api/tree/" + request.Revision
	request.ArchiveURI = "https://github.com/mlhjyx/new-api/releases/download/source-" + request.Revision + "/new-api-" + request.Revision + ".tar.gz"
	request.ArchivePath = filepath.Join(t.TempDir(), "missing-lock.tar.gz")
	_, err = GenerateSource(context.Background(), request)
	assert.ErrorContains(t, err, "go.sum")
}

func TestBuildRecipeDigestCoversTheForkReleaseWorkflow(t *testing.T) {
	fixture := newGitFixture(t)
	firstRevision := fixture.releaseCommit(t)
	firstSBOM := fixture.externalFile(t, "first.spdx.json", []byte(`{"spdxVersion":"SPDX-2.3"}`))
	first, err := GenerateSource(context.Background(), SourceRequest{
		RepoDir:        fixture.dir,
		Revision:       firstRevision,
		SourceURI:      "https://github.com/mlhjyx/new-api/tree/" + firstRevision,
		ArchiveURI:     "https://github.com/mlhjyx/new-api/releases/download/source-" + firstRevision + "/new-api-" + firstRevision + ".tar.gz",
		ArchivePath:    filepath.Join(t.TempDir(), "first.tar.gz"),
		SourceSBOMPath: firstSBOM,
	})
	require.NoError(t, err)

	fixture.write(t, ".github/workflows/growthos-new-api-release.yml", "name: changed release recipe\n")
	fixture.git(t, "add", ".github/workflows/growthos-new-api-release.yml")
	fixture.git(t, "commit", "-q", "-m", "ci: change release recipe")
	secondRevision := fixture.git(t, "rev-parse", "HEAD")
	secondSBOM := fixture.externalFile(t, "second.spdx.json", []byte(`{"spdxVersion":"SPDX-2.3"}`))
	second, err := GenerateSource(context.Background(), SourceRequest{
		RepoDir:        fixture.dir,
		Revision:       secondRevision,
		SourceURI:      "https://github.com/mlhjyx/new-api/tree/" + secondRevision,
		ArchiveURI:     "https://github.com/mlhjyx/new-api/releases/download/source-" + secondRevision + "/new-api-" + secondRevision + ".tar.gz",
		ArchivePath:    filepath.Join(t.TempDir(), "second.tar.gz"),
		SourceSBOMPath: secondSBOM,
	})
	require.NoError(t, err)
	assert.NotEqual(t, first.Build.RecipeSHA256, second.Build.RecipeSHA256)
}

func TestGenerateSourceProvenanceRejectsNonDescendantRevision(t *testing.T) {
	fixture := newGitFixture(t)
	fixture.releaseCommit(t)
	fixture.git(t, "checkout", "--orphan", "unrelated")
	require.NoError(t, os.RemoveAll(filepath.Join(fixture.dir, "release")))
	fixture.writeRequiredBuildFiles(t)
	fixture.writeManifest(t)
	fixture.git(t, "add", ".")
	fixture.git(t, "commit", "-m", "test: unrelated release")
	revision := fixture.git(t, "rev-parse", "HEAD")
	sourceSBOM := fixture.externalFile(t, "source-sbom.spdx.json", []byte(`{"spdxVersion":"SPDX-2.3"}`))

	_, err := GenerateSource(context.Background(), SourceRequest{
		RepoDir:        fixture.dir,
		Revision:       revision,
		SourceURI:      "https://github.com/mlhjyx/new-api/tree/" + revision,
		ArchiveURI:     "https://github.com/mlhjyx/new-api/releases/download/source-" + revision + "/new-api-" + revision + ".tar.gz",
		ArchivePath:    filepath.Join(t.TempDir(), "source.tar.gz"),
		SourceSBOMPath: sourceSBOM,
	})
	assert.ErrorContains(t, err, "descendant")
}

func TestSourceIdentityRejectsMutableOrUnsafeURIs(t *testing.T) {
	revision := strings.Repeat("a", 40)
	validArchive := "https://github.com/mlhjyx/new-api/releases/download/source-" + revision + "/new-api-" + revision + ".tar.gz"
	tests := []struct {
		name       string
		sourceURI  string
		archiveURI string
	}{
		{name: "main", sourceURI: "https://github.com/mlhjyx/new-api/tree/main", archiveURI: validArchive},
		{name: "tag", sourceURI: "https://github.com/mlhjyx/new-api/tree/v1", archiveURI: validArchive},
		{name: "latest", sourceURI: "https://github.com/mlhjyx/new-api/tree/latest", archiveURI: validArchive},
		{name: "wrong repository", sourceURI: "https://github.com/QuantumNous/new-api/tree/" + revision, archiveURI: validArchive},
		{name: "http", sourceURI: "http://github.com/mlhjyx/new-api/tree/" + revision, archiveURI: validArchive},
		{name: "header injection", sourceURI: "https://github.com/mlhjyx/new-api/tree/" + revision + "\r\nX-Evil: 1", archiveURI: validArchive},
		{name: "mutable archive", sourceURI: "https://github.com/mlhjyx/new-api/tree/" + revision, archiveURI: "https://github.com/mlhjyx/new-api/archive/main.tar.gz"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Error(t, ValidateSourceURIs(revision, test.sourceURI, test.archiveURI))
		})
	}
	assert.NoError(t, ValidateSourceURIs(revision, "https://github.com/mlhjyx/new-api/tree/"+revision, validArchive))
}

func TestClosedProvenanceAndReceiptRejectUnknownOrMissingFields(t *testing.T) {
	assert.Error(t, func() error {
		_, err := DecodeSourceProvenance([]byte(`{"schema_version":"new-api-source-provenance/v1","unexpected":true}`))
		return err
	}())

	assert.Error(t, func() error {
		_, err := DecodeReleaseReceipt([]byte(`{"schema_version":"new-api-release-receipt/v1","source":{},"oci":{},"unexpected":true}`))
		return err
	}())

	duplicate := []byte(`{"schema_version":"new-api-upstream-base/v1","canonical_url":"https://github.com/QuantumNous/new-api","canonical_url":"https://github.com/QuantumNous/new-api","commit":"04dfcbb7128982d78b63a2ecb15f6d20c7305f44","git_tree":"38cb6ab1d0b025ac4ed4968cee8691787e0c816b","tree_archive_sha256":"c3174d71c529c665250b7459106ca5f8b0eef73ec4b5ea4ab3fcaf95e1a333e4","source_archive_sha256":"231df284269fb655489635de17f29e3b142f9f1a502f5faab1e595cb2127f46f","license_sha256":"8486a10c4393cee1c25392769ddd3b2d6c242d6ec7928e1414efff7dfb2f07ef","notice_sha256":"528067fcdf4f9d7e3fdb489d02cbdd36a0efa63fc2eb1686340612c26beb9f33","third_party_sha256":"7c653bfa672402ad1600d233ed3236f10f5e63cffdf954b65ab88dbc4c30d408"}`)
	_, err := DecodeUpstreamBase(duplicate)
	assert.ErrorContains(t, err, "duplicate")
}

func TestFinalizeReleaseReceiptAcceptsOnlyExactForkDigestAndAttestation(t *testing.T) {
	source := validSourceProvenanceFixture()
	imageDigest := "sha256:" + strings.Repeat("1", 64)
	imageSBOMDigest := "sha256:" + strings.Repeat("2", 64)
	receipt, err := FinalizeReleaseReceipt(source, OCIRelease{
		Repository:                 "ghcr.io/mlhjyx/new-api",
		Digest:                     imageDigest,
		ImageSBOMReference:         "ghcr.io/mlhjyx/new-api@" + imageDigest,
		ImageSBOMAttestationSHA256: strings.Repeat("3", 64),
	})
	require.NoError(t, err)
	assert.Equal(t, "new-api-release-receipt/v1", receipt.SchemaVersion)
	assert.Equal(t, imageDigest, receipt.OCI.Digest)

	encoded, err := MarshalReleaseReceipt(receipt)
	require.NoError(t, err)
	decoded, err := DecodeReleaseReceipt(encoded)
	require.NoError(t, err)
	assert.Equal(t, receipt, decoded)

	invalid := []OCIRelease{
		{Repository: "calciumion/new-api", Digest: imageDigest, ImageSBOMReference: "calciumion/new-api@" + imageSBOMDigest, ImageSBOMAttestationSHA256: strings.Repeat("3", 64)},
		{Repository: "ghcr.io/mlhjyx/new-api:latest", Digest: imageDigest, ImageSBOMReference: "ghcr.io/mlhjyx/new-api@" + imageSBOMDigest, ImageSBOMAttestationSHA256: strings.Repeat("3", 64)},
		{Repository: "ghcr.io/mlhjyx/new-api", Digest: "latest", ImageSBOMReference: "ghcr.io/mlhjyx/new-api@" + imageSBOMDigest, ImageSBOMAttestationSHA256: strings.Repeat("3", 64)},
		{Repository: "ghcr.io/mlhjyx/new-api", Digest: imageDigest, ImageSBOMReference: "ghcr.io/mlhjyx/new-api:latest", ImageSBOMAttestationSHA256: strings.Repeat("3", 64)},
	}
	for _, input := range invalid {
		_, err := FinalizeReleaseReceipt(source, input)
		assert.Error(t, err)
	}
}

func TestOCIReleaseRejectsAnImageSBOMReferenceForAnotherDigestAtEveryBoundary(t *testing.T) {
	source := validSourceProvenanceFixture()
	imageDigest := "sha256:" + strings.Repeat("1", 64)
	otherDigest := "sha256:" + strings.Repeat("2", 64)
	mismatchedOCI := OCIRelease{
		Repository:                 CanonicalOCIRepo,
		Digest:                     imageDigest,
		ImageSBOMReference:         CanonicalOCIRepo + "@" + otherDigest,
		ImageSBOMAttestationSHA256: strings.Repeat("3", 64),
	}

	_, err := FinalizeReleaseReceipt(source, mismatchedOCI)
	assert.ErrorContains(t, err, "same exact image digest")

	mismatchedReceipt := ReleaseReceipt{
		SchemaVersion: "new-api-release-receipt/v1",
		Source:        source,
		OCI:           mismatchedOCI,
	}
	_, err = MarshalReleaseReceipt(mismatchedReceipt)
	assert.ErrorContains(t, err, "same exact image digest")

	validReceipt, err := FinalizeReleaseReceipt(source, OCIRelease{
		Repository:                 CanonicalOCIRepo,
		Digest:                     imageDigest,
		ImageSBOMReference:         CanonicalOCIRepo + "@" + imageDigest,
		ImageSBOMAttestationSHA256: strings.Repeat("3", 64),
	})
	require.NoError(t, err)
	encoded, err := MarshalReleaseReceipt(validReceipt)
	require.NoError(t, err)
	encoded = bytes.Replace(
		encoded,
		[]byte(CanonicalOCIRepo+"@"+imageDigest),
		[]byte(CanonicalOCIRepo+"@"+otherDigest),
		1,
	)
	_, err = DecodeReleaseReceipt(encoded)
	assert.ErrorContains(t, err, "same exact image digest")

	err = VerifyReleaseReceipt(context.Background(), ".", mismatchedReceipt, "unused-source-sbom")
	assert.ErrorContains(t, err, "same exact image digest")
}

func validSourceProvenanceFixture() SourceProvenance {
	revision := strings.Repeat("a", 40)
	digest := strings.Repeat("b", 64)
	return SourceProvenance{
		SchemaVersion: "new-api-source-provenance/v1",
		Upstream: UpstreamBase{
			SchemaVersion:       "new-api-upstream-base/v1",
			CanonicalURL:        "https://github.com/QuantumNous/new-api",
			Commit:              testBaseCommit,
			GitTree:             strings.Repeat("c", 40),
			TreeArchiveSHA256:   digest,
			SourceArchiveSHA256: testBaseArchiveSHA,
			LicenseSHA256:       digest,
			NoticeSHA256:        digest,
			ThirdPartySHA256:    digest,
		},
		Fork: ForkIdentity{
			CanonicalURL:      "https://github.com/mlhjyx/new-api",
			Commit:            revision,
			GitTree:           strings.Repeat("d", 40),
			PatchedTreeSHA256: digest,
			PatchSeriesSHA256: digest,
		},
		Build: BuildIdentity{RecipeSHA256: digest, ModuleGraphSHA256: digest},
		CorrespondingSource: CorrespondingSourceIdentity{
			URI:           "https://github.com/mlhjyx/new-api/tree/" + revision,
			ArchiveURI:    "https://github.com/mlhjyx/new-api/releases/download/source-" + revision + "/new-api-" + revision + ".tar.gz",
			ArchiveSHA256: digest,
		},
		License: LicenseIdentity{SPDX: "AGPL-3.0-only", LicenseSHA256: digest, NoticeSHA256: digest, ThirdPartySHA256: digest},
		SBOM:    SourceSBOMIdentity{SourceDependencySHA256: digest},
	}
}

type gitFixture struct {
	dir        string
	baseCommit string
}

func newGitFixture(t *testing.T) *gitFixture {
	t.Helper()
	fixture := &gitFixture{dir: t.TempDir()}
	fixture.git(t, "init", "-q")
	fixture.git(t, "config", "user.name", "Release Test")
	fixture.git(t, "config", "user.email", "release-test@example.invalid")
	fixture.writeRequiredBuildFiles(t)
	fixture.write(t, "LICENSE", "test license\n")
	fixture.write(t, "NOTICE", "test notice\n")
	fixture.write(t, "THIRD-PARTY-LICENSES.md", "test third-party\n")
	fixture.git(t, "add", ".")
	fixture.git(t, "commit", "-q", "-m", "test: base")
	fixture.baseCommit = fixture.git(t, "rev-parse", "HEAD")
	return fixture
}

func (fixture *gitFixture) releaseCommit(t *testing.T) string {
	t.Helper()
	fixture.writeManifest(t)
	fixture.write(t, "feature.go", "package feature\n")
	fixture.write(t, "NOTICE", "test notice\n\nfork modification\n")
	fixture.write(t, "THIRD-PARTY-LICENSES.md", "test third-party\n\nupdated fork inventory\n")
	fixture.git(t, "add", ".")
	fixture.git(t, "commit", "-q", "-m", "feat: release fixture")
	return fixture.git(t, "rev-parse", "HEAD")
}

func (fixture *gitFixture) writeRequiredBuildFiles(t *testing.T) {
	t.Helper()
	fixture.write(t, "Dockerfile", "FROM scratch\n")
	fixture.write(t, ".dockerignore", ".git\n")
	fixture.write(t, ".github/workflows/growthos-new-api-release.yml", "name: release recipe\n")
	fixture.write(t, "go.mod", "module example.invalid/release-fixture\n\ngo 1.25.1\n")
	fixture.write(t, "go.sum", "")
	fixture.write(t, "relaykit/go.mod", "module example.invalid/release-fixture/relaykit\n\ngo 1.25.1\n")
	fixture.write(t, "relaykit/go.sum", "")
	fixture.write(t, "tokenkit/go.mod", "module example.invalid/release-fixture/tokenkit\n\ngo 1.25.1\n")
	fixture.write(t, "tokenkit/go.sum", "")
	fixture.write(t, "pluginkit/go.mod", "module example.invalid/release-fixture/pluginkit\n\ngo 1.25.1\n")
	fixture.write(t, "pluginkit/go.sum", "")
	fixture.write(t, "web/package.json", "{}\n")
	fixture.write(t, "web/shared/lobe-ui-adapter/package.json", "{}\n")
	fixture.write(t, "web/bun.lock", "{}\n")
}

func (fixture *gitFixture) writeManifest(t *testing.T) {
	t.Helper()
	tree := fixture.git(t, "rev-parse", fixture.baseCommit+"^{tree}")
	treeArchive := fixture.gitArchiveSHA(t, fixture.baseCommit, "")
	sourceArchive := fixture.gitArchiveSHA(t, fixture.baseCommit, "new-api-"+fixture.baseCommit+"/")
	manifest := fmt.Sprintf(`{
  "schema_version": "new-api-upstream-base/v1",
  "canonical_url": "https://github.com/QuantumNous/new-api",
  "commit": %q,
  "git_tree": %q,
  "tree_archive_sha256": %q,
  "source_archive_sha256": %q,
  "license_sha256": %q,
  "notice_sha256": %q,
  "third_party_sha256": %q
}
`, fixture.baseCommit, tree, treeArchive, sourceArchive,
		fixture.gitObjectFileSHA(t, fixture.baseCommit, "LICENSE"),
		fixture.gitObjectFileSHA(t, fixture.baseCommit, "NOTICE"),
		fixture.gitObjectFileSHA(t, fixture.baseCommit, "THIRD-PARTY-LICENSES.md"))
	fixture.write(t, "release/upstream-base.json", manifest)
}

func (fixture *gitFixture) write(t *testing.T, name string, content string) {
	t.Helper()
	path := filepath.Join(fixture.dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func (fixture *gitFixture) externalFile(t *testing.T, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, content, 0o644))
	return path
}

func (fixture *gitFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = fixture.dir
	output, err := command.CombinedOutput()
	require.NoError(t, err, "%s: %s", strings.Join(command.Args, " "), output)
	return strings.TrimSpace(string(output))
}

func (fixture *gitFixture) gitArchiveSHA(t *testing.T, revision string, prefix string) string {
	t.Helper()
	arguments := []string{"archive", "--format=tar"}
	if prefix != "" {
		arguments = append(arguments, "--prefix="+prefix)
	}
	arguments = append(arguments, revision)
	archive := exec.Command("git", arguments...)
	archive.Dir = fixture.dir
	if prefix == "" {
		output, err := archive.Output()
		require.NoError(t, err)
		digest := sha256.Sum256(output)
		return hex.EncodeToString(digest[:])
	}
	gzip := exec.Command("gzip", "-n")
	pipe, err := archive.StdoutPipe()
	require.NoError(t, err)
	gzip.Stdin = pipe
	var output bytes.Buffer
	gzip.Stdout = &output
	require.NoError(t, archive.Start())
	require.NoError(t, gzip.Run())
	require.NoError(t, archive.Wait())
	digest := sha256.Sum256(output.Bytes())
	return hex.EncodeToString(digest[:])
}

func (fixture *gitFixture) gitObjectFileSHA(t *testing.T, revision string, name string) string {
	t.Helper()
	command := exec.Command("git", "show", revision+":"+name)
	command.Dir = fixture.dir
	output, err := command.Output()
	require.NoError(t, err)
	digest := sha256.Sum256(output)
	return hex.EncodeToString(digest[:])
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// skipShallowCheckoutWithoutPinnedBase lets upstream's shallow CI checkout
// (actions/checkout fetch-depth: 1 in ci.yml) run the suite. The fork release
// workflows check out full history, where the pinned base must resolve, so
// this never skips there and the gate stays fail-closed.
func skipShallowCheckoutWithoutPinnedBase(t *testing.T, repo string) {
	t.Helper()
	shallow, err := exec.Command("git", "-C", repo, "rev-parse", "--is-shallow-repository").Output()
	if err != nil || strings.TrimSpace(string(shallow)) != "true" {
		return
	}
	if exec.Command("git", "-C", repo, "cat-file", "-e", PinnedUpstreamCommit+"^{commit}").Run() == nil {
		return
	}
	t.Skip("shallow checkout lacks the pinned upstream base; the fork release workflow verifies it with full history")
}
