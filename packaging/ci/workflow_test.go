package ci

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWorkflowUsesOneSharedQualityDefinition(t *testing.T) {
	root := repositoryRoot(t)
	ciWorkflow := readFile(t, filepath.Join(root, ".github/workflows/ci.yml"))
	releaseWorkflow := readFile(t, filepath.Join(root, ".github/workflows/release.yml"))
	qualityWorkflow := readFile(t, filepath.Join(root, ".github/workflows/quality.yml"))
	makefile := readFile(t, filepath.Join(root, "Makefile"))

	assertContains(t, ciWorkflow, "pull_request:")
	assertContains(t, ciWorkflow, "branches:\n      - main")
	assertContains(t, ciWorkflow, "uses: ./.github/workflows/quality.yml")
	assertContains(t, releaseWorkflow, "uses: ./.github/workflows/quality.yml")
	assertNotContains(t, releaseWorkflow, "go test -race")
	assertNotContains(t, releaseWorkflow, "golangci/golangci-lint-action")

	assertContains(t, qualityWorkflow, "workflow_call:")
	assertContains(t, qualityWorkflow, `CGO_ENABLED: "1"`)
	assertContains(t, qualityWorkflow, "go-version-file: go.mod")
	assertContains(t, qualityWorkflow, "sudo apt-get install --yes libpam0g-dev prometheus xz-utils")
	assertContains(t, qualityWorkflow, "make lint-install")
	assertContains(t, qualityWorkflow, `REQUIRE_SHELLCHECK: "1"`)
	assertContains(t, qualityWorkflow, `run: make ci-quality GOLANGCI_LINT="$(go env GOPATH)/bin/golangci-lint"`)

	qualityTarget := makeTarget(t, makefile, "ci-quality")
	for _, required := range []string{
		"verify-modules verify-format verify-promtool verify-shellcheck",
		"$(GO) build ./...",
		"$(GO) vet ./...",
		"$(MAKE) verify-contracts",
		"$(MAKE) ci-test",
		"$(MAKE) lint-required",
	} {
		assertContains(t, qualityTarget, required)
	}
	moduleTarget := makeTarget(t, makefile, "verify-modules")
	assertContains(t, moduleTarget, "git diff --exit-code -- go.mod go.sum")
	lintTarget := makeTarget(t, makefile, "lint-required")
	assertNotContains(t, lintTarget, "version --short")
}

func TestQualityWorkflowPinsVerifiedShellCheck(t *testing.T) {
	root := repositoryRoot(t)
	qualityWorkflow := readFile(t, filepath.Join(root, ".github/workflows/quality.yml"))
	makefile := readFile(t, filepath.Join(root, "Makefile"))

	for _, required := range []string{
		`SHELLCHECK_VERSION: "0.11.0"`,
		`SHELLCHECK_SHA256: "8c3be12b05d5c177a04c29e3c78ce89ac86f1595681cab149b65b97c4e227198"`,
		`https://github.com/koalaman/shellcheck/releases/download/v${SHELLCHECK_VERSION}/shellcheck-v${SHELLCHECK_VERSION}.linux.x86_64.tar.xz`,
		`sha256sum --check --strict -`,
		`test "$installed_version" = "$SHELLCHECK_VERSION"`,
	} {
		assertContains(t, qualityWorkflow, required)
	}
	assertNotContains(t, qualityWorkflow, "apt-get install --yes prometheus shellcheck")
	// v2.13.2 was built with go1.27.0 and cannot read the export data that
	// Go 1.27 emits, so it reported typecheck failures on untouched files and
	// the release gate could not run at all. v2.14.0 reads it and reports no
	// issue on this tree.
	assertContains(t, makefile, "GOLANGCI_LINT_VERSION = v2.14.0")
	assertContains(t, makeTarget(t, makefile, "lint-install"),
		"github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)")
}

func TestFuzzWorkflowGeneratesInputsAndPreservesFailureEvidence(t *testing.T) {
	root := repositoryRoot(t)
	fuzzWorkflow := readFile(t, filepath.Join(root, ".github/workflows/fuzz.yml"))
	ciWorkflow := readFile(t, filepath.Join(root, ".github/workflows/ci.yml"))
	qualityWorkflow := readFile(t, filepath.Join(root, ".github/workflows/quality.yml"))

	for _, required := range []string{
		"schedule:",
		"cron:",
		"workflow_dispatch:",
		"timeout-minutes: 30",
		"FUZZTIME: 2m",
		`make fuzz FUZZTIME="$FUZZTIME"`,
		"set -o pipefail",
		"if: failure()",
		"uses: actions/upload-artifact@v4",
		"fuzz.log",
		"**/testdata/fuzz/**",
		"resman-go-build/fuzz/**",
		`echo "GOCACHE=$RUNNER_TEMP/resman-go-build" >> "$GITHUB_ENV"`,
	} {
		assertContains(t, fuzzWorkflow, required)
	}
	// The runner context does not exist in a job-level env. Using it there made
	// the whole workflow file invalid, so GitHub refused to start it and every push
	// produced a failed run with no job at all.
	assertNotContains(t, fuzzWorkflow, "GOCACHE: ${{ runner.temp }}")
	assertNotContains(t, ciWorkflow, "make fuzz")
	assertNotContains(t, qualityWorkflow, "make fuzz")
}

// The node report needs the PAM headers wherever a workflow builds the module.
func TestWorkflowsInstallPAMHeaders(t *testing.T) {
	root := repositoryRoot(t)
	for _, tt := range []struct {
		workflow, job, before, required string
	}{
		{workflow: "quality.yml", job: "quality", before: "Run shared quality gates", required: "libpam0g-dev"},
		{workflow: "fuzz.yml", job: "fuzz", before: "Generate fuzz inputs", required: "libpam0g-dev"},
		{workflow: "release.yml", job: "deb", before: "Build Debian packages", required: "libpam0g-dev"},
		{workflow: "release.yml", job: "rpm", before: "Build RPM packages", required: "pam-devel"},
	} {
		t.Run(tt.workflow+" "+tt.job, func(t *testing.T) {
			var document releaseWorkflowDocument
			if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(root, ".github/workflows", tt.workflow))), &document); err != nil {
				t.Fatal(err)
			}
			for _, step := range document.Jobs[tt.job].Steps {
				if step.Name == tt.before {
					break
				}
				if strings.Contains(step.Run, "install --") && slices.Contains(strings.Fields(step.Run), tt.required) {
					return
				}
			}
			t.Fatalf("no step before %q installs %s", tt.before, tt.required)
		})
	}
}

// Without the macro the PAM binding does not compile on EL8 and EL9, which no
// Ubuntu job would notice. With osusergo the report would read /etc/group and
// ignore every directory service.
func TestReportBuildContract(t *testing.T) {
	root := repositoryRoot(t)
	builds := map[string]string{"packaging/rpm/resman.spec": readFile(t, filepath.Join(root, "packaging/rpm/resman.spec"))}
	for _, target := range []string{"build-report", "deb-report-binary"} {
		output, err := runMakeTarget(root, root, target, "--dry-run")
		if err != nil {
			t.Fatalf("make --dry-run %s: %v\n%s", target, err, output)
		}
		builds[target] = output
	}
	for name, build := range builds {
		t.Run(name, func(t *testing.T) {
			assertContains(t, build, "-D_GNU_SOURCE")
			assertContains(t, build, "./cmd/resman-report")
			assertNotContains(t, build, "osusergo")
		})
	}
	// The hardening of the resman binary applies to the report too.
	for _, flag := range []string{"-D_FORTIFY_SOURCE=2", "-fstack-protector-strong", "-buildmode=pie", "-Wl,-z,relro,-z,now"} {
		assertContains(t, builds["deb-report-binary"], flag)
	}
}

func TestWorkflowGateStepsCannotIgnoreFailures(t *testing.T) {
	root := repositoryRoot(t)
	workflowDir := filepath.Join(root, ".github/workflows")
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatalf("read workflow directory: %v", err)
	}

	workflowCount := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := filepath.Ext(entry.Name())
		if ext != ".yml" && ext != ".yaml" {
			continue
		}
		workflowCount++
		assertWorkflowHasNoContinueOnError(t, filepath.Join(workflowDir, entry.Name()))
	}
	if workflowCount == 0 {
		t.Fatal("no GitHub Actions workflows found")
	}
}

func TestWorkflowContinueOnErrorGuardParsesYAMLKeys(t *testing.T) {
	tests := []struct {
		name      string
		workflow  string
		wantLines []int
	}{
		{
			name: "normally formatted step key",
			workflow: "jobs:\n  test:\n    steps:\n      - continue-on-error: true\n" +
				"        run: make test\n",
			wantLines: []int{4},
		},
		{
			name: "space before colon at job and step levels",
			workflow: "jobs:\n  test:\n    continue-on-error : true\n    steps:\n" +
				"      - continue-on-error : false\n        run: make test\n",
			wantLines: []int{3, 5},
		},
		{
			name:     "value and comment are not keys",
			workflow: "name: \"continue-on-error:\"\n# continue-on-error: true\njobs: {}\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, err := workflowContinueOnErrorLines([]byte(tt.workflow))
			if err != nil {
				t.Fatalf("parse workflow: %v", err)
			}
			if !slices.Equal(lines, tt.wantLines) {
				t.Fatalf("continue-on-error lines = %v, want %v", lines, tt.wantLines)
			}
		})
	}
}

func TestWorkflowContinueOnErrorGuardRejectsMalformedYAML(t *testing.T) {
	if _, err := workflowContinueOnErrorLines([]byte("jobs: [unterminated\n")); err == nil {
		t.Fatal("workflow guard accepted malformed YAML")
	}
}

func TestReleaseRPMWorkflowUsesOneFreshAuthoritativeDirectory(t *testing.T) {
	root := repositoryRoot(t)
	releaseWorkflow := readFile(t, filepath.Join(root, ".github/workflows/release.yml"))

	for _, required := range []string{
		`RPMBUILD_DIR: /tmp/resman-rpmbuild-${{ matrix.dist }}-${{ github.run_id }}-${{ github.run_attempt }}`,
		`test ! -e "$RPMBUILD_DIR"`,
		`make RPMBUILD_DIR="$RPMBUILD_DIR" rpm`,
		`bash packaging/rpm/collect-release-artifacts.sh "$RPMBUILD_DIR" build/release`,
		"expected two DEBs, nine RPMs and SHA256SUMS",
	} {
		assertContains(t, releaseWorkflow, required)
	}
	assertNotContains(t, releaseWorkflow, `$HOME/rpmbuild`)
}

func TestReleaseRPMWorkflowBuildsEveryEnterpriseLinuxTarget(t *testing.T) {
	root := repositoryRoot(t)
	releaseWorkflow := readFile(t, filepath.Join(root, ".github/workflows/release.yml"))
	if err := validateReleaseRPMWorkflow(releaseWorkflow); err != nil {
		t.Fatalf("validate release RPM workflow: %v", err)
	}
}

func TestReleaseRPMWorkflowContractRejectsIncompleteOrDivergentMatrices(t *testing.T) {
	root := repositoryRoot(t)
	releaseWorkflow := readFile(t, filepath.Join(root, ".github/workflows/release.yml"))

	tests := []struct {
		name string
		old  string
		new  string
	}{
		{
			name: "missing platform",
			old: "          - major: \"10\"\n" +
				"            dist: el10\n" +
				"            image: quay.io/rockylinux/rockylinux:10.0\n" +
				"            repo_base: https://dl.rockylinux.org/pub/rocky/10\n" +
				"            max_glibc: \"2.39\"\n" +
				"            artifact: rpm-package-el10\n",
		},
		{
			name: "duplicate artifact name",
			old:  "artifact: rpm-package-el10",
			new:  "artifact: rpm-package-el9",
		},
		{
			name: "wrong glibc baseline",
			old:  `max_glibc: "2.34"`,
			new:  `max_glibc: "2.28"`,
		},
		{
			name: "obsolete asset count",
			old:  `${#rpm_assets[@]} != 9`,
			new:  `${#rpm_assets[@]} != 6`,
		},
		{
			name: "report package unchecked",
			old:  `expected_report="resman-report-${version}-${release}.${EXPECTED_DIST}.x86_64.rpm"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(releaseWorkflow, tt.old) {
				t.Fatalf("mutation source is absent: %q", tt.old)
			}
			mutated := strings.Replace(releaseWorkflow, tt.old, tt.new, 1)
			if err := validateReleaseRPMWorkflow(mutated); err == nil {
				t.Fatal("release RPM workflow contract accepted the mutation")
			}
		})
	}
}

func TestRPMArtifactCollectionRejectsDivergentOrStaleTrees(t *testing.T) {
	root := repositoryRoot(t)
	script := filepath.Join(root, "packaging/rpm/collect-release-artifacts.sh")

	t.Run("collects both current binary packages and the source package", func(t *testing.T) {
		buildDir := t.TempDir()
		binary := filepath.Join(buildDir, "RPMS/x86_64/resman-1.33.0-1.el8.x86_64.rpm")
		report := filepath.Join(buildDir, "RPMS/x86_64/resman-report-1.33.0-1.el8.x86_64.rpm")
		source := filepath.Join(buildDir, "SRPMS/resman-1.33.0-1.el8.src.rpm")
		writeFixtureFile(t, binary)
		writeFixtureFile(t, report)
		writeFixtureFile(t, source)
		outputDir := filepath.Join(t.TempDir(), "release")

		output, err := runRPMArtifactCollector(script, buildDir, outputDir, "")
		if err != nil {
			t.Fatalf("collector rejected the current RPMs: %v\n%s", err, output)
		}
		for _, name := range []string{filepath.Base(binary), filepath.Base(report), filepath.Base(source)} {
			if _, err := os.Stat(filepath.Join(outputDir, name)); err != nil {
				t.Errorf("collected artifact %s: %v", name, err)
			}
		}
	})

	// Each package is counted on its own, and a package that nobody expects is refused.
	for _, tt := range []struct {
		name     string
		packages []string
		want     string
	}{
		{name: "report package is missing", packages: []string{"resman-1.33.0-1.el8.x86_64.rpm"},
			want: "found 1 resman, 0 resman-report and 0 other"},
		{name: "daemon package is missing", packages: []string{"resman-report-1.33.0-1.el8.x86_64.rpm"},
			want: "found 0 resman, 1 resman-report and 0 other"},
		{name: "two report packages", packages: []string{"resman-1.33.0-1.el8.x86_64.rpm",
			"resman-report-1.33.0-1.el8.x86_64.rpm", "resman-report-1.32.0-1.el8.x86_64.rpm"},
			want: "found 1 resman, 2 resman-report and 0 other"},
		{name: "unexpected package", packages: []string{"resman-1.33.0-1.el8.x86_64.rpm",
			"resman-report-1.33.0-1.el8.x86_64.rpm", "resman-debuginfo-1.33.0-1.el8.x86_64.rpm"},
			want: "found 1 resman, 1 resman-report and 1 other"},
		{name: "packages of different versions", packages: []string{"resman-1.33.0-1.el8.x86_64.rpm",
			"resman-report-1.33.0-2.el8.x86_64.rpm"},
			want: "do not have the same version"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			buildDir := t.TempDir()
			for _, name := range tt.packages {
				writeFixtureFile(t, filepath.Join(buildDir, "RPMS/x86_64", name))
			}
			writeFixtureFile(t, filepath.Join(buildDir, "SRPMS/resman-1.33.0-1.el8.src.rpm"))
			outputDir := filepath.Join(t.TempDir(), "release")
			output, err := runRPMArtifactCollector(script, buildDir, outputDir, "")
			if err == nil || !strings.Contains(output, tt.want) {
				t.Fatalf("error = %v, want one that says %q; output: %s", err, tt.want, output)
			}
			if _, statErr := os.Stat(outputDir); !os.IsNotExist(statErr) {
				t.Fatalf("the collector created output: stat error=%v", statErr)
			}
		})
	}

	t.Run("stale default tree cannot satisfy missing current build", func(t *testing.T) {
		home := t.TempDir()
		writeFixtureFile(t, filepath.Join(home, "rpmbuild/RPMS/x86_64/resman-1.24.0-1.el8.x86_64.rpm"))
		writeFixtureFile(t, filepath.Join(home, "rpmbuild/SRPMS/resman-1.24.0-1.el8.src.rpm"))
		outputDir := filepath.Join(t.TempDir(), "release")

		output, err := runRPMArtifactCollector(script, filepath.Join(t.TempDir(), "current"), outputDir, home)
		if err == nil {
			t.Fatalf("collector accepted stale default tree: %s", output)
		}
		if _, statErr := os.Stat(outputDir); !os.IsNotExist(statErr) {
			t.Fatalf("collector created output from stale tree: stat error=%v", statErr)
		}
	})

	t.Run("packages split across trees are rejected", func(t *testing.T) {
		buildDir := t.TempDir()
		writeFixtureFile(t, filepath.Join(buildDir, "RPMS/x86_64/resman-1.33.0-1.el8.x86_64.rpm"))
		writeFixtureFile(t, filepath.Join(buildDir, "RPMS/x86_64/resman-report-1.33.0-1.el8.x86_64.rpm"))
		if err := os.MkdirAll(filepath.Join(buildDir, "SRPMS"), 0700); err != nil {
			t.Fatalf("create empty current SRPM directory: %v", err)
		}
		home := t.TempDir()
		writeFixtureFile(t, filepath.Join(home, "rpmbuild/SRPMS/resman-1.33.0-1.el8.src.rpm"))
		outputDir := filepath.Join(t.TempDir(), "release")

		output, err := runRPMArtifactCollector(script, buildDir, outputDir, home)
		if err == nil {
			t.Fatalf("collector joined packages from divergent trees: %s", output)
		}
		if !strings.Contains(output, "found 1 resman, 1 resman-report and 0 other binary RPMs, and 0 source RPMs") {
			t.Fatalf("collector failure did not identify incomplete current tree: %s", output)
		}
	})

	t.Run("pre-existing release output is rejected", func(t *testing.T) {
		buildDir := t.TempDir()
		writeFixtureFile(t, filepath.Join(buildDir, "RPMS/x86_64/resman-1.33.0-1.el8.x86_64.rpm"))
		writeFixtureFile(t, filepath.Join(buildDir, "RPMS/x86_64/resman-report-1.33.0-1.el8.x86_64.rpm"))
		writeFixtureFile(t, filepath.Join(buildDir, "SRPMS/resman-1.33.0-1.el8.src.rpm"))
		outputDir := filepath.Join(t.TempDir(), "release")
		writeFixtureFile(t, filepath.Join(outputDir, "resman-1.24.0-1.el8.x86_64.rpm"))

		output, err := runRPMArtifactCollector(script, buildDir, outputDir, "")
		if err == nil {
			t.Fatalf("collector accepted pre-existing release output: %s", output)
		}
		if !strings.Contains(output, "release output directory is not empty") {
			t.Fatalf("collector failure did not identify stale output: %s", output)
		}
	})
}

func TestVerifyFormatRejectsAnUnformattedTrackedFile(t *testing.T) {
	root := repositoryRoot(t)
	fixture := t.TempDir()
	runCommand(t, fixture, nil, "git", "init", "--quiet")
	goFile := filepath.Join(fixture, "sample.go")
	if err := os.WriteFile(goFile, []byte("package sample\n\nfunc Unformatted( ){ }\n"), 0600); err != nil {
		t.Fatalf("write unformatted fixture: %v", err)
	}
	runCommand(t, fixture, nil, "git", "add", "sample.go")

	output, err := runMakeTarget(fixture, root, "verify-format")
	if err == nil {
		t.Fatalf("verify-format accepted an unformatted tracked file; output=%s", output)
	}
	if !strings.Contains(output, "sample.go") {
		t.Fatalf("verify-format did not name the unformatted file; output=%s", output)
	}
}

func TestVerifyFormatRejectsInvalidGoSyntax(t *testing.T) {
	root := repositoryRoot(t)
	fixture := t.TempDir()
	runCommand(t, fixture, nil, "git", "init", "--quiet")
	if err := os.WriteFile(filepath.Join(fixture, "invalid.go"), []byte("package sample\n\nfunc Invalid("), 0600); err != nil {
		t.Fatalf("write invalid fixture: %v", err)
	}
	runCommand(t, fixture, nil, "git", "add", "invalid.go")

	output, err := runMakeTarget(fixture, root, "verify-format")
	if err == nil {
		t.Fatalf("verify-format accepted invalid Go syntax; output=%s", output)
	}
	if !strings.Contains(output, "invalid.go") {
		t.Fatalf("verify-format did not preserve the syntax error evidence; output=%s", output)
	}
}

func TestVerifyFormatIgnoresTrackedFilesDeletedByTheChange(t *testing.T) {
	root := repositoryRoot(t)
	fixture := t.TempDir()
	runCommand(t, fixture, nil, "git", "init", "--quiet")
	goFile := filepath.Join(fixture, "retired.go")
	if err := os.WriteFile(goFile, []byte("package retired\n"), 0600); err != nil {
		t.Fatalf("write retired fixture: %v", err)
	}
	runCommand(t, fixture, nil, "git", "add", "retired.go")
	if err := os.Remove(goFile); err != nil {
		t.Fatalf("remove retired fixture: %v", err)
	}

	if output, err := runMakeTarget(fixture, root, "verify-format"); err != nil {
		t.Fatalf("verify-format inspected a tracked file deleted by the change: %v; output=%s", err, output)
	}
}

func TestVerifyPromtoolRejectsMissingBinary(t *testing.T) {
	root := repositoryRoot(t)
	makeBinary, err := exec.LookPath("make")
	if err != nil {
		t.Fatalf("locate make: %v", err)
	}
	command := exec.Command(makeBinary, "--no-print-directory", "-f", filepath.Join(root, "Makefile"), "verify-promtool")
	command.Dir = t.TempDir()
	command.Env = []string{"PATH=" + t.TempDir()}
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("verify-promtool accepted a missing binary; output=%s", output)
	}
	if !strings.Contains(string(output), "promtool is required by ci-quality") {
		t.Fatalf("verify-promtool failure was not diagnostic; output=%s", output)
	}
}

func TestVerifyShellcheckRejectsADeliberatelyDefectiveTrackedScript(t *testing.T) {
	if _, err := exec.LookPath("shellcheck"); err != nil {
		t.Skip("ShellCheck is not installed; CI installs it before running this test")
	}
	root := repositoryRoot(t)
	fixture := t.TempDir()
	runCommand(t, fixture, nil, "git", "init", "--quiet")
	defective := filepath.Join(fixture, "deliberate-defect")
	if err := os.WriteFile(defective, []byte("#!/bin/sh\nprintf '%s\\n' $1\n"), 0700); err != nil {
		t.Fatalf("write defective shell fixture: %v", err)
	}
	runCommand(t, fixture, nil, "git", "add", "deliberate-defect")

	output, err := runMakeTarget(fixture, root, "verify-shellcheck", "REQUIRE_SHELLCHECK=1")
	if err == nil {
		t.Fatalf("verify-shellcheck accepted a deliberately defective tracked script; output=%s", output)
	}
	if !strings.Contains(output, "deliberate-defect") || !strings.Contains(output, "SC2086") {
		t.Fatalf("verify-shellcheck did not preserve the ShellCheck evidence; output=%s", output)
	}
}

func TestVerifyShellcheckFailsClosedWhenRequiredBinaryIsMissing(t *testing.T) {
	root := repositoryRoot(t)
	fixture := t.TempDir()
	runCommand(t, fixture, nil, "git", "init", "--quiet")
	output, err := runMakeTarget(
		fixture,
		root,
		"verify-shellcheck",
		"REQUIRE_SHELLCHECK=1",
		"SHELLCHECK="+filepath.Join(fixture, "missing-shellcheck"),
	)
	if err == nil {
		t.Fatalf("verify-shellcheck accepted a missing required binary; output=%s", output)
	}
	if !strings.Contains(output, "ShellCheck is required by ci-quality in CI") {
		t.Fatalf("verify-shellcheck failure was not diagnostic; output=%s", output)
	}
}

func TestLintRequiredAcceptsAnAvailableLinterWithoutVersionGate(t *testing.T) {
	root := repositoryRoot(t)
	fixture := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixture, "go.mod"), []byte("module example.test/lint-version\n\ngo 1.27.1\n"), 0600); err != nil {
		t.Fatalf("write fixture go.mod: %v", err)
	}
	fakeLint := filepath.Join(fixture, "golangci-lint")
	marker := filepath.Join(fixture, "lint-ran")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"" + marker + "\"\nexit 0\n"
	if err := os.WriteFile(fakeLint, []byte(script), 0700); err != nil {
		t.Fatalf("write fake linter: %v", err)
	}

	output, err := runMakeTarget(fixture, root, "lint-required", "GOLANGCI_LINT="+fakeLint)
	if err != nil {
		t.Fatalf("lint-required rejected an available linter because of its version: %v\n%s", err, output)
	}
	invocation, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("read fake linter invocation: %v", err)
	}
	if !strings.Contains(string(invocation), "run --max-same-issues=0 --max-issues-per-linter=0 ./...") {
		t.Fatalf("lint-required did not execute the full lint gate; invocation=%s", invocation)
	}
}

func TestCITestRejectsADeliberatelyFailingTest(t *testing.T) {
	root := repositoryRoot(t)
	fixture := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixture, "go.mod"), []byte("module example.test/ci-failure\n\ngo 1.27.1\n"), 0600); err != nil {
		t.Fatalf("write fixture go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "failure_test.go"), []byte("package failure\n\nimport \"testing\"\n\nfunc TestDeliberateFailure(t *testing.T) { t.Fatal(\"deliberate CI mutation\") }\n"), 0600); err != nil {
		t.Fatalf("write failing fixture: %v", err)
	}

	output, err := runMakeTarget(fixture, root, "ci-test")
	if err == nil {
		t.Fatalf("ci-test accepted a deliberately failing test; output=%s", output)
	}
	if !strings.Contains(output, "deliberate CI mutation") || !strings.Contains(output, "FAIL") {
		t.Fatalf("ci-test failure did not preserve the test evidence; output=%s", output)
	}
}

type releaseWorkflowDocument struct {
	Jobs map[string]releaseWorkflowJob `yaml:"jobs"`
}

type releaseWorkflowJob struct {
	Strategy struct {
		Matrix struct {
			Include []releaseRPMTarget `yaml:"include"`
		} `yaml:"matrix"`
	} `yaml:"strategy"`
	Env       map[string]string `yaml:"env"`
	Container struct {
		Image string `yaml:"image"`
	} `yaml:"container"`
	Steps []releaseWorkflowStep `yaml:"steps"`
}

type releaseRPMTarget struct {
	Major    string `yaml:"major"`
	Dist     string `yaml:"dist"`
	Image    string `yaml:"image"`
	RepoBase string `yaml:"repo_base"`
	MaxGLIBC string `yaml:"max_glibc"`
	Artifact string `yaml:"artifact"`
}

type releaseWorkflowStep struct {
	Name string            `yaml:"name"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
}

func validateReleaseRPMWorkflow(content string) error {
	var document releaseWorkflowDocument
	if err := yaml.Unmarshal([]byte(content), &document); err != nil {
		return fmt.Errorf("decode release workflow: %w", err)
	}

	rpmJob, ok := document.Jobs["rpm"]
	if !ok {
		return fmt.Errorf("RPM job is missing")
	}
	want := map[string]releaseRPMTarget{
		"el8": {
			Major: "8", Dist: "el8", Image: "quay.io/rockylinux/rockylinux:8.10",
			RepoBase: "https://dl.rockylinux.org/pub/rocky/8",
			MaxGLIBC: "2.28", Artifact: "rpm-package-el8",
		},
		"el9": {
			Major: "9", Dist: "el9", Image: "quay.io/rockylinux/rockylinux:9.6",
			RepoBase: "https://dl.rockylinux.org/pub/rocky/9",
			MaxGLIBC: "2.34", Artifact: "rpm-package-el9",
		},
		"el10": {
			Major: "10", Dist: "el10", Image: "quay.io/rockylinux/rockylinux:10.0",
			RepoBase: "https://dl.rockylinux.org/pub/rocky/10",
			MaxGLIBC: "2.39", Artifact: "rpm-package-el10",
		},
	}
	if len(rpmJob.Strategy.Matrix.Include) != len(want) {
		return fmt.Errorf("RPM matrix has %d targets, want %d", len(rpmJob.Strategy.Matrix.Include), len(want))
	}
	artifacts := make(map[string]struct{}, len(want))
	for _, target := range rpmJob.Strategy.Matrix.Include {
		expected, ok := want[target.Dist]
		if !ok {
			return fmt.Errorf("RPM matrix contains unexpected target %q", target.Dist)
		}
		if target != expected {
			return fmt.Errorf("RPM matrix target %s = %+v, want %+v", target.Dist, target, expected)
		}
		if _, duplicate := artifacts[target.Artifact]; duplicate {
			return fmt.Errorf("RPM matrix repeats artifact name %q", target.Artifact)
		}
		artifacts[target.Artifact] = struct{}{}
	}

	for key, expected := range map[string]string{
		"EXPECTED_DIST":   `${{ matrix.dist }}`,
		"MAX_GLIBC":       `${{ matrix.max_glibc }}`,
		"ROCKY_REPO_BASE": `${{ matrix.repo_base }}`,
	} {
		if rpmJob.Env[key] != expected {
			return fmt.Errorf("RPM job environment %s = %q, want %q", key, rpmJob.Env[key], expected)
		}
	}
	if rpmJob.Container.Image != `${{ matrix.image }}` {
		return fmt.Errorf("RPM container image = %q, want matrix image", rpmJob.Container.Image)
	}

	upload, ok := findReleaseWorkflowStep(rpmJob.Steps, "Upload RPM package")
	if !ok || upload.With["name"] != `${{ matrix.artifact }}` {
		return fmt.Errorf("RPM artifact upload is not bound to the matrix artifact name")
	}
	verify, ok := findReleaseWorkflowStep(rpmJob.Steps, "Collect and verify RPM packages")
	if !ok {
		return fmt.Errorf("RPM verification step is missing")
	}
	for _, required := range []string{
		`expected_binary="resman-${version}-${release}.${EXPECTED_DIST}.x86_64.rpm"`,
		`expected_report="resman-report-${version}-${release}.${EXPECTED_DIST}.x86_64.rpm"`,
		`expected_source="resman-${version}-${release}.${EXPECTED_DIST}.src.rpm"`,
		`packaging/layout/verify-package-layout.sh "$package"`,
		`"$MAX_GLIBC" "$max_glibc"`,
	} {
		if !strings.Contains(verify.Run, required) {
			return fmt.Errorf("RPM verification step is missing %q", required)
		}
	}

	publishJob, ok := document.Jobs["publish"]
	if !ok {
		return fmt.Errorf("publish job is missing")
	}
	download, ok := findReleaseWorkflowStep(publishJob.Steps, "Download packages")
	if !ok || download.With["pattern"] != "*-package*" {
		return fmt.Errorf("publication does not download every platform artifact")
	}
	publish, ok := findReleaseWorkflowStep(publishJob.Steps, "Create or update GitHub release")
	if !ok {
		return fmt.Errorf("release publication step is missing")
	}
	for _, required := range []string{
		`${#deb_assets[@]} != 2 || ${#rpm_assets[@]} != 9`,
		`for dist in el8 el9 el10`,
		`release-assets/resman-report-[0-9]*."$dist".x86_64.rpm`,
		`${#assets[@]} != 12`,
	} {
		if !strings.Contains(publish.Run, required) {
			return fmt.Errorf("release publication guard is missing %q", required)
		}
	}
	return nil
}

func findReleaseWorkflowStep(steps []releaseWorkflowStep, name string) (releaseWorkflowStep, bool) {
	for _, step := range steps {
		if step.Name == name {
			return step, true
		}
	}
	return releaseWorkflowStep{}, false
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve workflow test path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}

func assertContains(t *testing.T, content, expected string) {
	t.Helper()
	if !strings.Contains(content, expected) {
		t.Fatalf("content does not contain %q", expected)
	}
}

func assertNotContains(t *testing.T, content, forbidden string) {
	t.Helper()
	if strings.Contains(content, forbidden) {
		t.Fatalf("content unexpectedly contains %q", forbidden)
	}
}

func assertWorkflowHasNoContinueOnError(t *testing.T, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	lines, err := workflowContinueOnErrorLines(content)
	if err != nil {
		t.Fatalf("parse workflow %s: %v", path, err)
	}
	if len(lines) > 0 {
		t.Fatalf("workflow %s contains continue-on-error at lines %v", path, lines)
	}
}

func workflowContinueOnErrorLines(content []byte) ([]int, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(content, &document); err != nil {
		return nil, fmt.Errorf("decode YAML: %w", err)
	}

	var lines []int
	var visit func(*yaml.Node)
	visit = func(node *yaml.Node) {
		if node.Kind == yaml.MappingNode {
			for index := 0; index+1 < len(node.Content); index += 2 {
				key := node.Content[index]
				value := node.Content[index+1]
				if key.Kind == yaml.ScalarNode && key.Value == "continue-on-error" {
					lines = append(lines, key.Line)
				}
				visit(value)
			}
			return
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	visit(&document)
	return lines, nil
}

func makeTarget(t *testing.T, makefile, target string) string {
	t.Helper()
	marker := target + ":"
	start := strings.Index(makefile, marker)
	if start < 0 {
		t.Fatalf("Makefile target %s is missing", target)
	}
	rest := makefile[start:]
	if end := strings.Index(rest, "\n\n"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

func runMakeTarget(dir, root, target string, variables ...string) (string, error) {
	goBinary, err := exec.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("locate go binary: %w", err)
	}
	args := []string{"--no-print-directory", "-f", filepath.Join(root, "Makefile"), target, "GO=" + goBinary}
	args = append(args, variables...)
	command := exec.Command("make", args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+filepath.Dir(goBinary)+string(os.PathListSeparator)+os.Getenv("PATH"))
	output, runErr := command.CombinedOutput()
	return string(output), runErr
}

func runCommand(t *testing.T, dir string, env []string, name string, args ...string) {
	t.Helper()
	command := exec.Command(name, args...)
	command.Dir = dir
	command.Env = append(os.Environ(), env...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("run %s: %v\n%s", name, err, output)
	}
}

func writeFixtureFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatalf("create fixture directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("fixture\n"), 0600); err != nil {
		t.Fatalf("write fixture %s: %v", path, err)
	}
}

func runRPMArtifactCollector(script, buildDir, outputDir, home string) (string, error) {
	command := exec.Command("bash", script, buildDir, outputDir)
	command.Env = make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if home == "" || !strings.HasPrefix(entry, "HOME=") {
			command.Env = append(command.Env, entry)
		}
	}
	if home != "" {
		command.Env = append(command.Env, "HOME="+home)
	}
	output, err := command.CombinedOutput()
	return string(output), err
}
