package repositorypolicy

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/yakisoba0728/PgBase/tests/testsupport"
)

func TestIntegrationSuiteRejectsMissingAdminURLBeforeInvokingGo(t *testing.T) {
	root := filepath.Join("..", "..")
	marker := filepath.Join(t.TempDir(), "go-invoked")
	fakeBin := t.TempDir()
	fakeGo := filepath.Join(fakeBin, "go")
	if err := os.WriteFile(fakeGo, []byte("#!/bin/sh\n: > \"$PGBASE_FAKE_GO_MARKER\"\nexit 99\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	command := testsupport.BashCommand(filepath.Join(root, "scripts", "test-go-integration.sh"))
	command.Env = append(withoutEnvironment(os.Environ(), "PGBASE_TEST_ADMIN_URL"),
		testsupport.BashTestBin(fakeBin),
		"PGBASE_FAKE_GO_MARKER="+marker,
	)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err == nil {
		t.Fatal("integration suite succeeded without PGBASE_TEST_ADMIN_URL")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("integration suite invoked go before its environment preflight: %v", err)
	}
	if !strings.Contains(stderr.String(), "PGBASE_TEST_ADMIN_URL") {
		t.Fatalf("preflight diagnostic = %q", stderr.String())
	}
}

func TestIntegrationSuiteAcceptsOnlyPackagePathsFromItsEnvironment(t *testing.T) {
	root := filepath.Join("..", "..")
	marker := filepath.Join(t.TempDir(), "go-arguments")
	fakeBin := t.TempDir()
	fakeGo := filepath.Join(fakeBin, "go")
	if err := os.WriteFile(fakeGo, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$PGBASE_FAKE_GO_MARKER\"\nexit 99\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	command := testsupport.BashCommand(filepath.Join(root, "scripts", "test-go-integration.sh"))
	command.Env = append(os.Environ(),
		testsupport.BashTestBin(fakeBin),
		"PGBASE_FAKE_GO_MARKER="+marker,
		"PGBASE_TEST_ADMIN_URL=postgres://test",
		"PGBASE_INTEGRATION_PACKAGES=./internal/sqlconsole ./pgbase",
		// The sharded CI job sets this, so each case pins both selections.
		"PGBASE_INTEGRATION_EXCLUDE_PACKAGES=",
	)
	if err := command.Run(); err == nil {
		t.Fatal("integration suite unexpectedly succeeded with the fake Go command")
	}
	arguments, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(arguments), "-tags=integration\n") ||
		!strings.Contains(string(arguments), "./internal/sqlconsole\n") ||
		!strings.Contains(string(arguments), "./pgbase\n") {
		t.Fatalf("Go test invocation does not use selected packages: %q", arguments)
	}

	command = testsupport.BashCommand(filepath.Join(root, "scripts", "test-go-integration.sh"))
	command.Env = append(os.Environ(),
		testsupport.BashTestBin(fakeBin),
		"PGBASE_TEST_ADMIN_URL=postgres://test",
		"PGBASE_INTEGRATION_PACKAGES=./internal/sqlconsole;echo unexpected",
		"PGBASE_INTEGRATION_EXCLUDE_PACKAGES=",
	)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err == nil || !strings.Contains(stderr.String(), "invalid package path") {
		t.Fatalf("invalid package input error = %v, stderr = %q", err, stderr.String())
	}

	// A shard excludes the packages another shard owns.
	listingGo := filepath.Join(fakeBin, "go")
	if err := os.WriteFile(listingGo, []byte(`#!/bin/sh
if [ "$1" = list ]; then
  case "$3" in
    ./pgbase) echo example.test/pgbase ;;
    *) printf 'example.test/a\nexample.test/pgbase\nexample.test/b\n' ;;
  esac
  exit 0
fi
printf '%s\n' "$@" >> "$PGBASE_FAKE_GO_MARKER"
exit 99
`), 0o755); err != nil {
		t.Fatal(err)
	}
	shardMarker := filepath.Join(t.TempDir(), "go-arguments")
	command = testsupport.BashCommand(filepath.Join(root, "scripts", "test-go-integration.sh"))
	command.Env = append(os.Environ(),
		testsupport.BashTestBin(fakeBin),
		"PGBASE_FAKE_GO_MARKER="+shardMarker,
		"PGBASE_TEST_ADMIN_URL=postgres://test",
		"PGBASE_INTEGRATION_PACKAGES=",
		"PGBASE_INTEGRATION_EXCLUDE_PACKAGES=./pgbase",
	)
	if err := command.Run(); err == nil {
		t.Fatal("integration shard unexpectedly succeeded with the fake Go command")
	}
	arguments, err = os.ReadFile(shardMarker)
	if err != nil {
		t.Fatal(err)
	}
	// The pipeline's two go commands append to the marker concurrently, so check lines, not order.
	if got := string(arguments); !strings.Contains(got, "example.test/a\n") || !strings.Contains(got, "example.test/b\n") || strings.Contains(got, "example.test/pgbase") {
		t.Fatalf("shard Go test invocation = %q, want every package except example.test/pgbase", got)
	}
}

func TestBackendWorkflowKeepsLeanAndReleasePostgresMatrices(t *testing.T) {
	workflow, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "backend.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(workflow)
	for _, marker := range []string{
		"name: Go unit",
		"PGBASE_FULL_UNIT_RACE",
		"scripts/test-go-unit.sh \"${test_arguments[@]}\"",
		"name: PostgreSQL integration / ${{ matrix.postgres.version }}",
		"fromJSON((inputs.candidate_image != '' || github.event_name == 'workflow_dispatch' || inputs.full_validation)",
		`{"version":"16.13"`,
		`{"version":"17.9"`,
		`{"version":"18.3"`,
		`|| '[{"version":"17.9"`,
		"PGBASE_FULL_INTEGRATION_RACE",
		"scripts/test-go-integration.sh \"${test_arguments[@]}\"",
		"github.event_name != 'pull_request' || inputs.candidate_image != ''",
		"PGBASE_INTEGRATION_PACKAGES",
		"./internal/migrate ./internal/sqlconsole ./internal/filestore ./internal/userauth ./internal/jobs ./internal/recordops ./pgbase",
		"'./...'",
	} {
		if !strings.Contains(text, marker) {
			t.Errorf("backend workflow is missing %q", marker)
		}
	}
}

func TestQualificationWorkflowModesAndSDKCoverage(t *testing.T) {
	workflows := filepath.Join("..", "..", ".github", "workflows")
	for _, test := range []struct {
		name string
		want []string
		omit []string
	}{
		{
			name: "backend.yml",
			want: []string{
				"name: Go unit", "name: Observability artifacts", "name: PostgreSQL integration /",
				"skip_benchmarks:", "!inputs.skip_benchmarks && (inputs.candidate_image != '' || github.event_name == 'workflow_dispatch' || inputs.full_validation)",
				"name: Analyze and test Dart SDK\n        if: startsWith(matrix.postgres.version, '17.') && !matrix.postgres.shard",
				"if [[ \"$POSTGRES_VERSION\" == 17.* ]]; then\n            npm --prefix sdk/typescript test\n          else\n            npm --prefix sdk/typescript run build",
				"name: Verify live SDK contracts on this PostgreSQL major\n        if: ${{ !matrix.postgres.shard }}",
				"go test -tags='integration sdkconformance' ./pgbase -run '^TestSDK' -count=1 -v",
			},
		},
		{
			name: "e2e.yml",
			want: []string{
				"extra_browser_engines:", "browsers=(chromium)", "browsers+=(firefox webkit)",
				"name: Verify Firefox and WebKit representative workflows\n        if: inputs.extra_browser_engines",
				"PGBASE_BROWSER_SMOKE_ENGINES: firefox,webkit",
			},
		},
		{
			name: "full-qualification.yml",
			want: []string{"uses: ./.github/workflows/backend.yml", "uses: ./.github/workflows/e2e.yml", "extra_browser_engines: true"},
			omit: []string{"skip_benchmarks: true"},
		},
		{
			name: "nonperformance-qualification.yml",
			want: []string{"uses: ./.github/workflows/backend.yml", "skip_benchmarks: true", "uses: ./.github/workflows/e2e.yml", "extra_browser_engines: true"},
		},
		{
			name: "release-gate.yml",
			want: []string{"uses: ./.github/workflows/backend.yml", "uses: ./.github/workflows/e2e.yml", "candidate_image: ${{ inputs.candidate_image }}"},
			omit: []string{"skip_benchmarks: true", "extra_browser_engines: true"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(workflows, test.name))
			if err != nil {
				t.Fatal(err)
			}
			for _, marker := range test.want {
				if !strings.Contains(string(raw), marker) {
					t.Errorf("workflow is missing %q", marker)
				}
			}
			for _, marker := range test.omit {
				if strings.Contains(string(raw), marker) {
					t.Errorf("workflow unexpectedly contains %q", marker)
				}
			}
		})
	}
}

func TestRepositoryScopedRunnerRequiresAnExactInternalPullRequestOrProtectedMainPush(t *testing.T) {
	const guardedRunner = "(((github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository && github.event.pull_request.head.sha == vars.PGBASE_CI_TRUSTED_SHA) || (github.event_name == 'push' && github.ref == 'refs/heads/main')) && vars.PGBASE_CI_RUNNER) || 'ubuntu-24.04'"
	for name, wantGuards := range map[string]int{"backend.yml": 3, "frontend.yml": 1, "security.yml": 1} {
		raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
		if err != nil {
			t.Fatal(err)
		}
		workflow := string(raw)
		if got := strings.Count(workflow, guardedRunner); got != wantGuards {
			t.Errorf("%s trusted PR-or-main runner guards = %d, want %d", name, got, wantGuards)
		}
		if !strings.Contains(workflow, "branches: [main]") || !strings.Contains(workflow, "pull_request:") {
			t.Errorf("%s does not separate main pushes from PR validation", name)
		}
	}

	for _, test := range []struct {
		name       string
		event      string
		ref        string
		repository string
		headRepo   string
		eventSHA   string
		headSHA    string
		trustedSHA string
		runner     string
		want       bool
	}{
		{name: "exact internal pull request", event: "pull_request", repository: "owner/repo", headRepo: "owner/repo", headSHA: "trusted", trustedSHA: "trusted", runner: "temporary", want: true},
		{name: "fork pull request", event: "pull_request", repository: "owner/repo", headRepo: "fork/repo", headSHA: "trusted", trustedSHA: "trusted", runner: "temporary"},
		{name: "different pull request SHA", event: "pull_request", repository: "owner/repo", headRepo: "owner/repo", headSHA: "other", trustedSHA: "trusted", runner: "temporary"},
		{name: "exact main push", event: "push", ref: "refs/heads/main", eventSHA: "trusted", trustedSHA: "trusted", runner: "temporary", want: true},
		{name: "new protected main SHA", event: "push", ref: "refs/heads/main", eventSHA: "other", trustedSHA: "trusted", runner: "temporary", want: true},
		{name: "main push without a selected PR SHA", event: "push", ref: "refs/heads/main", eventSHA: "other", runner: "temporary", want: true},
		{name: "tag push", event: "push", ref: "refs/tags/v0.1.0", eventSHA: "trusted", trustedSHA: "trusted", runner: "temporary"},
		{name: "other branch push", event: "push", ref: "refs/heads/release", eventSHA: "trusted", trustedSHA: "trusted", runner: "temporary"},
		{name: "manual dispatch", event: "workflow_dispatch", ref: "refs/heads/main", eventSHA: "trusted", trustedSHA: "trusted", runner: "temporary"},
		{name: "schedule", event: "schedule", ref: "refs/heads/main", eventSHA: "trusted", trustedSHA: "trusted", runner: "temporary"},
		{name: "reusable release", event: "workflow_call", ref: "refs/heads/main", eventSHA: "trusted", trustedSHA: "trusted", runner: "temporary"},
		{name: "missing runner label", event: "push", ref: "refs/heads/main", eventSHA: "trusted", trustedSHA: "trusted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := temporaryRunnerEligible(test.event, test.ref, test.repository, test.headRepo, test.eventSHA, test.headSHA, test.trustedSHA, test.runner)
			if got != test.want {
				t.Fatalf("temporary runner eligibility = %t, want %t", got, test.want)
			}
		})
	}

	for _, name := range []string{"e2e.yml", "backup-restore.yml"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
		if err != nil {
			t.Fatal(err)
		}
		workflow := string(raw)
		if strings.Contains(workflow, "vars.PGBASE_CI_RUNNER") {
			t.Errorf("%s routes a release-strength Docker job to the developer runner", name)
		}
		if !strings.Contains(workflow, "workflow_dispatch:") || !strings.Contains(workflow, "workflow_call:") {
			t.Errorf("%s is not available to explicit or release-gate execution", name)
		}
	}
}

func temporaryRunnerEligible(event, ref, repository, headRepo, _ string, headSHA, trustedSHA, runner string) bool {
	if runner == "" {
		return false
	}
	if event == "pull_request" {
		return trustedSHA != "" && headRepo == repository && headSHA == trustedSHA
	}
	return event == "push" && ref == "refs/heads/main"
}

func withoutEnvironment(environment []string, name string) []string {
	prefix := name + "="
	result := make([]string, 0, len(environment))
	for _, value := range environment {
		if !strings.HasPrefix(value, prefix) {
			result = append(result, value)
		}
	}
	return result
}

// Onboarding requires no administrator; ordinary authenticated tests must not
// share a database with a restore. Both optional Playwright projects disappear
// when their URLs are absent, so pin all three backends and their full lifecycle.
func TestBrowserWorkflowRunsAllProjectsAgainstIsolatedBackends(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "e2e.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(raw)
	step := func(name string) string {
		t.Helper()
		start := strings.Index(workflow, "      - name: "+name+"\n")
		if start < 0 {
			t.Fatalf("e2e.yml is missing step %q", name)
		}
		text := workflow[start:]
		if end := strings.Index(text, "\n      - name: "); end >= 0 {
			text = text[:end]
		}
		return text
	}
	require := func(name, text string, markers ...string) {
		t.Helper()
		for _, marker := range markers {
			if !strings.Contains(text, marker) {
				t.Errorf("%s is missing %q", name, marker)
			}
		}
	}

	require("Compose configuration", step("Generate isolated Compose configuration"),
		"COMPOSE_PROJECT_NAME=pgbase-ci-${GITHUB_RUN_ID}-${GITHUB_RUN_ATTEMPT}",
		"PGBASE_AUTH_PROJECT_NAME=pgbase-ci-auth-${GITHUB_RUN_ID}-${GITHUB_RUN_ATTEMPT}",
		"PGBASE_BACKUP_PROJECT_NAME=pgbase-ci-backup-${GITHUB_RUN_ID}-${GITHUB_RUN_ATTEMPT}",
		"PGBASE_IMAGE=$selected_image", "PGBASE_HTTP_PORT=18090", "PGBASE_POSTGRES_PORT=15432", "PGBASE_PUBLIC_URL=http://127.0.0.1:18090")
	require("onboarding backend", step("Start isolated PostgreSQL project"),
		"docker compose -f deployments/docker-compose.yml up -d --wait --no-build")
	for _, fixture := range []struct{ name, project, httpPort, dbPort, override string }{
		{"authenticated", "PGBASE_AUTH_PROJECT_NAME", "18091", "15433", "browser-files"},
		{"managed-backup", "PGBASE_BACKUP_PROJECT_NAME", "18092", "15434", "browser-backups"},
	} {
		require(fixture.name+" backend", step("Start the "+fixture.name+" browser backend"),
			`COMPOSE_PROJECT_NAME="$`+fixture.project+`"`,
			"PGBASE_HTTP_PORT="+fixture.httpPort, "PGBASE_POSTGRES_PORT="+fixture.dbPort,
			"PGBASE_PUBLIC_URL=http://127.0.0.1:"+fixture.httpPort,
			"-f deployments/docker-compose.yml", "-f tests/e2e/"+fixture.override+".compose.yaml",
			"BUILD_FLAG: ${{ steps.mode.outputs.release == 'true' && '--no-build' || '' }}", "up -d --wait $BUILD_FLAG")
	}
	require("administrator setup", step("Create the isolated browser administrators"),
		"for fixture_port in 18091 18092; do",
		`--request POST "http://127.0.0.1:$fixture_port/api/admin/setup"`,
		`--header "Origin: http://127.0.0.1:$fixture_port"`,
		`if [[ "$status" != "200" && "$status" != "201" ]]`, "exit 1")
	require("browser execution", step("Verify browser onboarding and authenticated workflows"),
		"PGBASE_ONBOARDING_BROWSER_BASE_URL: http://127.0.0.1:18090",
		"PGBASE_AUTHENTICATED_BROWSER_BASE_URL: http://127.0.0.1:18091",
		"PGBASE_MANAGED_BACKUP_BROWSER_BASE_URL: http://127.0.0.1:18092",
		"run: npm run test:e2e")

	// Check teardown within its always-run step; unrelated mentions of project
	// names or down commands elsewhere cannot satisfy lifecycle coverage.
	teardown := step("Remove isolated Compose resources")
	require("Compose teardown", teardown, "if: always()",
		`COMPOSE_PROJECT_NAME="$PGBASE_AUTH_PROJECT_NAME"`, "-f tests/e2e/browser-files.compose.yaml",
		`COMPOSE_PROJECT_NAME="$PGBASE_BACKUP_PROJECT_NAME"`, "-f tests/e2e/browser-backups.compose.yaml",
		"docker compose -f deployments/docker-compose.yml down --volumes --remove-orphans --rmi local")
	if strings.Count(teardown, "down --volumes --remove-orphans") != 3 {
		t.Error("e2e.yml must tear down all three isolated Compose projects and volumes")
	}

	config, err := os.ReadFile(filepath.Join("..", "..", "ui", "admin", "playwright.config.ts"))
	if err != nil {
		t.Fatal(err)
	}
	require("Playwright projects", string(config),
		`name: "onboarding-chromium"`, `name: "authenticated-chromium"`, `name: "managed-backups-chromium"`,
		"process.env.PGBASE_ONBOARDING_BROWSER_BASE_URL", "baseURL: onboardingBaseURL",
		"process.env.PGBASE_AUTHENTICATED_BROWSER_BASE_URL", "baseURL: authenticatedBaseURL",
		"process.env.PGBASE_MANAGED_BACKUP_BROWSER_BASE_URL", "baseURL: managedBackupBaseURL",
		`testDir: "./e2e/managed-backups"`, "[onboardingBaseURL, authenticatedBaseURL].some",
		"new URL(authenticatedBaseURL).origin === new URL(onboardingBaseURL).origin",
		"new URL(base).origin === new URL(managedBackupBaseURL).origin")
	backup, err := os.ReadFile(filepath.Join("..", "..", "tests", "e2e", "browser-backups.compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	require("backup fixture", string(backup), "PGBASE_FILES_DRIVER: local",
		"PGBASE_BACKUPS_DIRECTORY: /backups/archives", "/backups:size=256m,mode=1777")
	if strings.Contains(string(backup), "image:") || strings.Contains(string(backup), "build:") {
		t.Error("backup fixture must use the workflow's selected image without replacing it")
	}
}

// The terminal adapter is implemented per platform and its cancellation and
// echo-restoration tests carry a darwin build tag, so the Ubuntu unit job does
// not compile them at all. A green CI without this job would say nothing about
// the code path that restores a terminal after an interrupted password prompt.
func TestBackendWorkflowRunsTheDarwinTerminalTestsOnMacOS(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "backend.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(raw)

	if !strings.Contains(workflow, "runs-on: macos-") {
		t.Error("backend.yml has no macOS runner, so the darwin terminal tests never run in CI")
	}

	// Every darwin-tagged test function must be named by the job, so renaming
	// one or letting its build tag drift fails here instead of silently
	// dropping the only coverage it has.
	entries, err := os.ReadDir(filepath.Join("..", "cli"))
	if err != nil {
		t.Fatal(err)
	}
	darwinTests := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		source, err := os.ReadFile(filepath.Join("..", "cli", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(source), "//go:build darwin") {
			continue
		}
		for _, line := range strings.Split(string(source), "\n") {
			name, found := strings.CutPrefix(line, "func Test")
			if !found {
				continue
			}
			name = "Test" + name[:strings.Index(name, "(")]
			darwinTests++
			if !strings.Contains(workflow, name) {
				t.Errorf("backend.yml does not run the darwin-only test %s", name)
			}
		}
	}
	if darwinTests == 0 {
		t.Error("found no darwin-tagged tests in internal/cli; this gate is watching nothing")
	}
}

// PRs run only a PostgreSQL smoke set, so the unit job must compile every
// tagged test on every event; otherwise an integration-only build break
// passes the required checks and turns main red after merge (#162/#163).
func TestBackendWorkflowCompilesEveryTaggedTestOnPullRequests(t *testing.T) {
	root := filepath.Join("..", "..")
	workflow, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "backend.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(workflow)
	start := strings.Index(text, "\n  unit:\n")
	end := strings.Index(text, "\n  darwin-terminal:\n")
	if start < 0 || end < start {
		t.Fatal("backend workflow has no unit job before darwin-terminal")
	}
	unit := text[start:end]
	step := strings.Index(unit, "- name: Vet tagged test builds\n")
	if step < 0 {
		t.Fatal("unit job does not vet tagged test builds")
	}
	body := unit[step:]
	if next := strings.Index(body, "\n      - name:"); next >= 0 {
		body = body[:next+1]
	}
	if strings.Contains(body, "\n        if:") {
		t.Fatalf("tagged test vet must run on every event:\n%s", body)
	}
	if !strings.Contains(body, "go vet -tags=integration ./...\n") {
		t.Fatalf("tagged test vet lacks the exact main-push integration build:\n%s", body)
	}
	combined := regexp.MustCompile(`go vet -tags='([a-z0-9 ]+)' \./\.\.\.`).FindStringSubmatch(body)
	if combined == nil {
		t.Fatalf("tagged test vet lacks the combined tag build:\n%s", body)
	}
	vetted := map[string]bool{}
	for _, tag := range strings.Fields(combined[1]) {
		vetted[tag] = true
	}
	platform := map[string]bool{"darwin": true, "windows": true, "linux": true, "unix": true}
	constraint := regexp.MustCompile(`(?m)^//go:build (.+)$`)
	identifier := regexp.MustCompile(`[A-Za-z0-9_.]+`)
	tagged := 0
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			// Hidden directories hold VCS data and agent worktrees, not sources.
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, match := range constraint.FindAllStringSubmatch(string(source), -1) {
			for _, tag := range identifier.FindAllString(match[1], -1) {
				if platform[tag] {
					continue
				}
				tagged++
				if !vetted[tag] {
					t.Errorf("%s uses build tag %q that the PR vet step never compiles", path, tag)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if tagged == 0 {
		t.Error("found no tagged tests; this gate is watching nothing")
	}
}
