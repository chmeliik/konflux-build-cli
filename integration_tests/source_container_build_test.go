package integration_tests

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	. "github.com/konflux-ci/konflux-build-cli/integration_tests/framework"
)

const (
	sourceDirInContainer     = "/tmp/scb/source"
	baseSourceDirInContainer = "/tmp/scb/base-source"

	workspaceDirInContainer     = "/tmp/scb/workspace"
	baseWorkspaceDirInContainer = "/tmp/scb/base-workspace"

	resultsDirInContainer = "/tmp/scb/results"

	pulledImageDirInContainer    = "/tmp/scb/pulled"
	pulledContentsDirInContainer = "/tmp/scb/pulled-contents"
)

// sourceContainerBuildResult mirrors the JSON the command reports.
type sourceContainerBuildResult struct {
	Status                  string `json:"status"`
	Message                 string `json:"message"`
	DependenciesIncluded    bool   `json:"dependencies_included"`
	BaseImageSourceIncluded bool   `json:"base_image_source_included"`
	ImageURL                string `json:"image_url"`
	ImageDigest             string `json:"image_digest"`
}

func setupSourceContainerBuildContainer(t *testing.T, imageRegistry ImageRegistry) *TestRunnerContainer {
	t.Helper()

	container := NewBuildCliRunnerContainer(
		"kbc-source-container-build",
		TaskRunnerImageRef,
		// The task-runner image has no gobsi, the released Build CLI image does.
		WithGobsi(),
		// The source build task runs as root, and git has to write to the
		// source repository to stash.
		WithUser("root"),
	)
	t.Cleanup(func() { container.DeleteIfExists() })

	Expect(container.StartWithRegistryIntegration(imageRegistry)).To(Succeed())

	return container
}

// createSourceRepo makes a git repository at sourceDir in the container for
// the build to take its sources from.
func createSourceRepo(t *testing.T, container *TestRunnerContainer, sourceDir, remoteUrl string, files map[string]string) {
	t.Helper()
	g := NewWithT(t)

	g.Expect(container.ExecuteCommand("mkdir", "-p", sourceDir)).To(Succeed())

	for name, content := range files {
		path := filepath.Join(sourceDir, name)
		g.Expect(container.ExecuteCommand("mkdir", "-p", filepath.Dir(path))).To(Succeed())
		g.Expect(container.CreateFileInContainer(path, content)).To(Succeed())
	}

	script := strings.Join([]string{
		"cd " + sourceDir,
		"git init -q .",
		"git config user.email test@example.com",
		"git config user.name Test",
		"git remote add origin " + remoteUrl,
		"git add -A",
		"git commit -qm 'initial commit'",
	}, " && ")
	g.Expect(container.ExecuteCommand("bash", "-c", script)).To(Succeed())
}

// runSourceContainerBuild runs the command on the repository at sourceDir, in
// the given workspace, and returns the reported result together with the
// error, which is expected when the build fails.
func runSourceContainerBuild(
	t *testing.T, container *TestRunnerContainer, sourceDir, workspaceDir string, extraArgs ...string,
) (sourceContainerBuildResult, error) {
	t.Helper()
	g := NewWithT(t)

	g.Expect(container.ExecuteCommand("mkdir", "-p", resultsDirInContainer)).To(Succeed())

	args := append([]string{
		"image", "source-container-build",
		"--source-dir", sourceDir,
		"--workspace-dir", workspaceDir,
		"--result-path-build-result", filepath.Join(resultsDirInContainer, "build_result"),
		"--result-path-source-image-url", filepath.Join(resultsDirInContainer, "url"),
		"--result-path-source-image-digest", filepath.Join(resultsDirInContainer, "digest"),
		"--result-path-image-ref", filepath.Join(resultsDirInContainer, "image_ref"),
	}, extraArgs...)

	runErr := container.ExecuteBuildCli(args...)

	raw, _, err := container.ExecuteCommandWithOutput(
		"cat", filepath.Join(resultsDirInContainer, "build_result"))
	g.Expect(err).ToNot(HaveOccurred(), "the build result is written whatever the outcome")

	result := sourceContainerBuildResult{}
	g.Expect(json.Unmarshal([]byte(raw), &result)).To(Succeed())

	return result, runErr
}

// readResult returns the content of one of the written result files.
func readResult(t *testing.T, container *TestRunnerContainer, name string) string {
	t.Helper()

	stdout, _, err := container.ExecuteCommandWithOutput("cat", filepath.Join(resultsDirInContainer, name))
	NewWithT(t).Expect(err).ToNot(HaveOccurred())

	return strings.TrimSpace(stdout)
}

// commitSha returns the SHA of the commit at HEAD of the repository at sourceDir.
func commitSha(t *testing.T, container *TestRunnerContainer, sourceDir string) string {
	t.Helper()
	g := NewWithT(t)

	sha, _, err := container.ExecuteCommandWithOutput("git", "-C", sourceDir, "rev-parse", "HEAD")
	g.Expect(err).ToNot(HaveOccurred())

	return strings.TrimSpace(sha)
}

// extractSourceImage pulls the image by its reference and unpacks its layers
// and the sources they carry in the container, so a test can assert on what
// was published. It returns the directory the sources were unpacked into.
func extractSourceImage(t *testing.T, container *TestRunnerContainer, imageRef string) string {
	t.Helper()
	g := NewWithT(t)

	g.Expect(container.ExecuteCommand(
		"rm", "-rf", pulledImageDirInContainer, pulledContentsDirInContainer)).To(Succeed())
	g.Expect(container.ExecuteCommand("mkdir", "-p", pulledImageDirInContainer)).To(Succeed())
	g.Expect(container.ExecuteCommand(
		"skopeo", "copy", "docker://"+imageRef, "oci:"+pulledImageDirInContainer+":pulled")).
		To(Succeed())
	g.Expect(container.ExecuteCommand("mkdir", "-p", pulledContentsDirInContainer)).To(Succeed())

	// Unpack the layers into one tree of source contents; the manifest and
	// config blobs are not tars and are skipped.
	script := fmt.Sprintf(
		"for blob in %s/blobs/sha256/*; do tar -xf \"$blob\" -C %s 2>/dev/null || true; done",
		pulledImageDirInContainer, pulledContentsDirInContainer)
	g.Expect(container.ExecuteCommand("bash", "-c", script)).To(Succeed())

	// Unpack the artifacts the layers carry, so the files inside them are in
	// the tree as well; an SRPM is not a tar and keeps only its name.
	script = fmt.Sprintf(
		"for artifact in %s/blobs/sha256/*; do tar -xf \"$artifact\" -C %s 2>/dev/null || true; done",
		pulledContentsDirInContainer, pulledContentsDirInContainer)
	g.Expect(container.ExecuteCommand("bash", "-c", script)).To(Succeed())

	return pulledContentsDirInContainer
}

// imageCarriesArtifact asserts that the extracted image carries a file of
// the given name.
func imageCarriesArtifact(t *testing.T, container *TestRunnerContainer, contentsDir, fileName string) {
	t.Helper()
	g := NewWithT(t)

	found, _, err := container.ExecuteCommandWithOutput("find", contentsDir, "-name", fileName)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(found).ToNot(BeEmpty(), "expected the image to carry %s", fileName)
}

// buildTestSrpm builds an SRPM of the package foo on the host.
// The test is skipped when the tools to build one are not available.
func buildTestSrpm(t *testing.T) string {
	t.Helper()
	g := NewWithT(t)

	for _, tool := range []string{"rpmbuild", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available, skipping integration test", tool)
		}
	}

	topDir := t.TempDir()
	for _, sub := range []string{"SOURCES", "SPECS", "SRPMS", "BUILD", "RPMS"} {
		g.Expect(os.MkdirAll(filepath.Join(topDir, sub), 0o755)).To(Succeed())
	}

	srcDir := filepath.Join(topDir, "SOURCES", "foo-1.0")
	g.Expect(os.MkdirAll(srcDir, 0o755)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(srcDir, "README"), []byte("test"), 0o644)).To(Succeed())

	tarCmd := exec.Command("tar", "czf",
		filepath.Join(topDir, "SOURCES", "foo-1.0.tar.gz"),
		"-C", filepath.Join(topDir, "SOURCES"),
		"foo-1.0",
	)
	output, err := tarCmd.CombinedOutput()
	g.Expect(err).To(Succeed(), "creating the source tarball: %s", output)

	spec := `Name: foo
Version: 1.0
Release: 1
Summary: A test package
License: MIT
Source0: foo-1.0.tar.gz

%description
A minimal package, built to be packed into a source image by the integration
tests of konflux-build-cli.
`
	specPath := filepath.Join(topDir, "SPECS", "foo.spec")
	g.Expect(os.WriteFile(specPath, []byte(spec), 0o644)).To(Succeed())

	rpmbuild := exec.Command("rpmbuild",
		"--define", fmt.Sprintf("_topdir %s", topDir),
		"-bs", specPath,
	)
	output, err = rpmbuild.CombinedOutput()
	g.Expect(err).To(Succeed(), "building the SRPM: %s", output)

	matches, err := filepath.Glob(filepath.Join(topDir, "SRPMS", "*.src.rpm"))
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(matches).To(HaveLen(1))

	return matches[0]
}

// pushBinaryImage creates and pushes an image to build the sources for.
func pushBinaryImage(t *testing.T, imageRepoUrl string) string {
	t.Helper()
	g := NewWithT(t)

	g.Expect(CreateTestImage(TestImageConfig{
		ImageRef:       imageRepoUrl,
		RandomDataSize: 1024,
	})).To(Succeed())
	t.Cleanup(func() { DeleteLocalImage(imageRepoUrl) }) //nolint:errcheck // best effort cleanup

	digest, err := PushImage(imageRepoUrl)
	g.Expect(err).ToNot(HaveOccurred())

	return digest
}

func TestSourceContainerBuild(t *testing.T) {
	SetupGomega(t)
	g := NewWithT(t)

	imageRegistry := SetupImageRegistry(t)
	imageRepoUrl := imageRegistry.GetTestNamespace() + "source-build-test"
	binaryImageDigest := pushBinaryImage(t, imageRepoUrl)

	container := setupSourceContainerBuildContainer(t, imageRegistry)
	createSourceRepo(t, container, sourceDirInContainer, "https://github.com/namespace/myapp.git",
		map[string]string{
			"main.go":        "package main\n",
			"pkg/helper.go":  "package pkg\n",
			"docs/README.md": "docs\n",
		})

	result, err := runSourceContainerBuild(t, container, sourceDirInContainer, workspaceDirInContainer,
		"--binary-image-url", imageRepoUrl,
		"--binary-image-digest", binaryImageDigest,
	)
	g.Expect(err).ToNot(HaveOccurred())

	// The source image is published next to the binary image, named after its
	// digest.
	wantSourceImage := imageRepoUrl + ":" + strings.ReplaceAll(binaryImageDigest, ":", "-") + ".src"
	g.Expect(result.Status).To(Equal("success"))
	g.Expect(result.ImageURL).To(Equal(wantSourceImage))
	g.Expect(result.ImageDigest).To(HavePrefix("sha256:"))
	g.Expect(result.BaseImageSourceIncluded).To(BeFalse())
	g.Expect(result.DependenciesIncluded).To(BeFalse())

	// The results are reported for the task to pick up.
	g.Expect(readResult(t, container, "url")).To(Equal(result.ImageURL))
	g.Expect(readResult(t, container, "digest")).To(Equal(result.ImageDigest))
	g.Expect(readResult(t, container, "image_ref")).To(Equal(result.ImageURL + "@" + result.ImageDigest))

	// The source image really is in the registry, under the expected tag.
	sourceImageTag := strings.ReplaceAll(binaryImageDigest, ":", "-") + ".src"
	exists, err := CheckManifestExistence(imageRegistry, imageRepoUrl, sourceImageTag)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(exists).To(BeTrue(), "expected the source image to be pushed")

	// Check the reported digest against the registry.
	exists, err = CheckManifestExistence(imageRegistry, imageRepoUrl, result.ImageDigest)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(exists).To(BeTrue(), "expected the reported digest to resolve to the pushed image")

	// It carries the source archive of the repository at HEAD.
	sha := commitSha(t, container, sourceDirInContainer)
	archive := fmt.Sprintf("myapp-%s.tar.gz", sha)
	contentsDir := extractSourceImage(t, container, result.ImageURL)
	imageCarriesArtifact(t, container, contentsDir, archive)

	// The archive holds the committed file itself.
	archived, _, err := container.ExecuteCommandWithOutput(
		"tar", "-xzOf", filepath.Join(contentsDir, archive), fmt.Sprintf("myapp-%s/main.go", sha))
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(archived).To(Equal("package main\n"))
}

func TestSourceContainerBuildWithPrefetchedDependencies(t *testing.T) {
	SetupGomega(t)
	g := NewWithT(t)

	srpm := buildTestSrpm(t)

	imageRegistry := SetupImageRegistry(t)
	imageRepoUrl := imageRegistry.GetTestNamespace() + "source-build-prefetch-test"
	binaryImageDigest := pushBinaryImage(t, imageRepoUrl)

	container := setupSourceContainerBuildContainer(t, imageRegistry)
	createSourceRepo(t, container, sourceDirInContainer, "https://github.com/namespace/myapp.git",
		map[string]string{"main.go": "package main\n"})

	// A prefetch output holding one archived dependency and the environment
	// file.
	prefetchDir := "/tmp/scb/prefetch"
	depsDir := filepath.Join(prefetchDir, "output", "deps", "pip")
	script := strings.Join([]string{
		"mkdir -p " + depsDir,
		fmt.Sprintf("printf 'source' | gzip >%s/requests-2.0.tar.gz", depsDir),
		fmt.Sprintf("printf 'export PIP_INDEX_URL=off\\n' >%s/prefetch.env", prefetchDir),
	}, " && ")
	g.Expect(container.ExecuteCommand("bash", "-c", script)).To(Succeed())

	// The command gathers SRPMs from the prefetch output, so the SRPM is
	// placed there.
	g.Expect(container.CopyFileIntoContainer(srpm,
		filepath.Join(prefetchDir, "output", filepath.Base(srpm)))).To(Succeed())

	result, err := runSourceContainerBuild(t, container, sourceDirInContainer, workspaceDirInContainer,
		"--binary-image-url", imageRepoUrl,
		"--binary-image-digest", binaryImageDigest,
		"--prefetch-artifacts-dir", prefetchDir,
	)

	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.Status).To(Equal("success"))
	g.Expect(result.DependenciesIncluded).To(BeTrue())

	// The archived dependency, the environment file and the SRPM are all
	// collected.
	g.Expect(container.ExecuteCommand("test", "-f", filepath.Join(workspaceDirInContainer,
		"source-build", "prefetched_sources", "src-0", "deps", "pip", "requests-2.0.tar.gz"))).To(Succeed())
	g.Expect(container.ExecuteCommand("test", "-f", filepath.Join(workspaceDirInContainer,
		"source-build", "prefetch_env", "prefetch.env"))).To(Succeed())
	g.Expect(container.ExecuteCommand("test", "-f", filepath.Join(workspaceDirInContainer,
		"source-build", "rpm_dir", filepath.Base(srpm)))).To(Succeed())

	// And all of them reach the published image.
	contentsDir := extractSourceImage(t, container, result.ImageURL)
	imageCarriesArtifact(t, container, contentsDir, "requests-2.0.tar.gz")
	imageCarriesArtifact(t, container, contentsDir, "prefetch.env")
	imageCarriesArtifact(t, container, contentsDir, filepath.Base(srpm))

	// The dependency arrives with its content.
	dependency, _, err := container.ExecuteCommandWithOutput(
		"gzip", "-dc", filepath.Join(contentsDir, "deps", "pip", "requests-2.0.tar.gz"))
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(dependency).To(Equal("source"))

	// The SRPM in the image is readable as the package it was built as.
	srpmName, _, err := container.ExecuteCommandWithOutput(
		"rpm", "-qp", "--qf", "%{name}-%{version}-%{release}",
		filepath.Join(contentsDir, "rpm_dir", filepath.Base(srpm)))
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(strings.TrimSpace(srpmName)).
		To(Equal(strings.TrimSuffix(filepath.Base(srpm), ".src.rpm")))
}

// TestSourceContainerBuildMergesBaseImageSources checks that the source image
// of a binary image merges in the sources of its base image
func TestSourceContainerBuildMergesBaseImageSources(t *testing.T) {
	SetupGomega(t)
	g := NewWithT(t)

	imageRegistry := SetupImageRegistry(t)

	baseRepoUrl := imageRegistry.GetTestNamespace() + "source-build-merge-base-test"
	baseImageDigest := pushBinaryImage(t, baseRepoUrl)

	binaryRepoUrl := imageRegistry.GetTestNamespace() + "source-build-merge-binary-test"
	binaryImageDigest := pushBinaryImage(t, binaryRepoUrl)

	container := setupSourceContainerBuildContainer(t, imageRegistry)

	createSourceRepo(t, container, baseSourceDirInContainer,
		"https://github.com/namespace/baseapp.git",
		map[string]string{"main.go": "package main\n"})
	baseResult, err := runSourceContainerBuild(t, container,
		baseSourceDirInContainer, baseWorkspaceDirInContainer,
		"--binary-image-url", baseRepoUrl,
		"--binary-image-digest", baseImageDigest,
	)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(baseResult.Status).To(Equal("success"))

	// The SBOM of the binary image names the base image, for the build to
	// discover it the way the task does.
	sbom := fmt.Sprintf(`{
		"bomFormat": "CycloneDX",
		"specVersion": "1.5",
		"formulation": [{
			"components": [{
				"name": "baseapp",
				"purl": "pkg:oci/baseapp@%s?repository_url=%s",
				"properties": [{"name": "konflux:container:is_base_image", "value": "true"}]
			}]
		}]
	}`, baseImageDigest, baseRepoUrl)
	g.Expect(container.CreateFileInContainer("/tmp/scb/sbom.json", sbom)).To(Succeed())
	g.Expect(container.ExecuteCommand("cosign", "attach", "sbom",
		"--type", "cyclonedx", "--input-format", "json",
		"--sbom", "/tmp/scb/sbom.json",
		binaryRepoUrl+"@"+binaryImageDigest)).To(Succeed())
	downloaded, _, err := container.ExecuteCommandWithOutput(
		"cosign", "download", "sbom", binaryRepoUrl+"@"+binaryImageDigest)
	g.Expect(err).ToNot(HaveOccurred(), "the SBOM should be readable the way the build reads it")
	g.Expect(downloaded).To(ContainSubstring("konflux:container:is_base_image"))

	createSourceRepo(t, container, sourceDirInContainer,
		"https://github.com/namespace/myapp.git",
		map[string]string{"main.go": "package main\n"})

	result, err := runSourceContainerBuild(t, container, sourceDirInContainer, workspaceDirInContainer,
		"--binary-image-url", binaryRepoUrl,
		"--binary-image-digest", binaryImageDigest,
	)

	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.Status).To(Equal("success"))
	g.Expect(result.BaseImageSourceIncluded).To(BeTrue())

	contentsDir := extractSourceImage(t, container, result.ImageURL)
	imageCarriesArtifact(t, container, contentsDir,
		fmt.Sprintf("baseapp-%s.tar.gz", commitSha(t, container, baseSourceDirInContainer)))
	imageCarriesArtifact(t, container, contentsDir,
		fmt.Sprintf("myapp-%s.tar.gz", commitSha(t, container, sourceDirInContainer)))
}

// TestSourceContainerBuildArchivesTheCommittedTree builds from a repository
// with uncommitted changes, and checks that the archive holds the committed
// tree while the working tree is restored once the build is done.
func TestSourceContainerBuildArchivesTheCommittedTree(t *testing.T) {
	SetupGomega(t)
	g := NewWithT(t)

	imageRegistry := SetupImageRegistry(t)
	imageRepoUrl := imageRegistry.GetTestNamespace() + "source-build-unclean-test"
	binaryImageDigest := pushBinaryImage(t, imageRepoUrl)

	container := setupSourceContainerBuildContainer(t, imageRegistry)
	createSourceRepo(t, container, sourceDirInContainer, "https://github.com/namespace/myapp.git",
		map[string]string{"main.go": "package main\n"})

	// Changes the repository has not committed: a tracked file modified, and
	// an untracked one added.
	script := strings.Join([]string{
		"cd " + sourceDirInContainer,
		"printf 'uncommitted' > main.go",
		"printf 'untracked' > untracked.txt",
	}, " && ")
	g.Expect(container.ExecuteCommand("bash", "-c", script)).To(Succeed())

	result, err := runSourceContainerBuild(t, container, sourceDirInContainer, workspaceDirInContainer,
		"--binary-image-url", imageRepoUrl,
		"--binary-image-digest", binaryImageDigest,
	)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.Status).To(Equal("success"))

	sha := commitSha(t, container, sourceDirInContainer)

	// The archive holds the committed tree: the modification is not in it,
	// and neither is the untracked file.
	archive := filepath.Join(workspaceDirInContainer, "source-build", "source_archive",
		fmt.Sprintf("myapp-%s.tar.gz", sha))
	archived, _, err := container.ExecuteCommandWithOutput(
		"tar", "-xzOf", archive, fmt.Sprintf("myapp-%s/main.go", sha))
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(archived).To(Equal("package main\n"))
	g.Expect(container.ExecuteCommand("bash", "-c",
		"! tar -tzf "+archive+" | grep -q untracked.txt")).
		To(Succeed(), "the untracked file must not be archived")

	// The working tree is restored to how it was found, and the stash created
	// on the way is emptied again.
	restored, err := container.GetFileContent(filepath.Join(sourceDirInContainer, "main.go"))
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(restored).To(Equal("uncommitted"))
	untracked, err := container.GetFileContent(filepath.Join(sourceDirInContainer, "untracked.txt"))
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(untracked).To(Equal("untracked"))
	status, _, err := container.ExecuteCommandWithOutput(
		"git", "-C", sourceDirInContainer, "status", "--porcelain")
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(status).To(ContainSubstring("M main.go"))
	g.Expect(status).To(ContainSubstring("?? untracked.txt"))
	stashes, _, err := container.ExecuteCommandWithOutput(
		"git", "-C", sourceDirInContainer, "stash", "list")
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(stashes).To(BeEmpty(), "the stash must be popped, not left behind")
}

func TestSourceContainerBuildDropsWhenBinaryImageIsGone(t *testing.T) {
	SetupGomega(t)
	g := NewWithT(t)

	imageRegistry := SetupImageRegistry(t)
	imageRepoUrl := imageRegistry.GetTestNamespace() + "source-build-drop-test"

	container := setupSourceContainerBuildContainer(t, imageRegistry)
	createSourceRepo(t, container, sourceDirInContainer, "https://github.com/namespace/myapp.git",
		map[string]string{"main.go": "package main\n"})

	// An arbitrary, well-formed digest: nothing was ever pushed to this
	// repository, so there is nothing left for a source image to describe.
	digest := "sha256:5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03"
	result, err := runSourceContainerBuild(t, container, sourceDirInContainer, workspaceDirInContainer,
		"--binary-image-url", imageRepoUrl,
		"--binary-image-digest", digest,
	)

	// A dropped build is not a failure.
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.Status).To(Equal("drop"))
	g.Expect(result.Message).To(ContainSubstring("no longer exists"))
	g.Expect(result.ImageURL).To(BeEmpty())
	g.Expect(result.ImageDigest).To(BeEmpty())
	g.Expect(readResult(t, container, "image_ref")).To(BeEmpty())

	// And nothing is pushed for it: the repository holds no image at all.
	tags, err := ListImageTags(imageRegistry, imageRepoUrl)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(tags).To(BeEmpty(), "expected no source image to be pushed for a dropped build")
}
