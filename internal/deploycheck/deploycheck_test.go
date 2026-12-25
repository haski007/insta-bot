package deploycheck

import (
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

const repoRoot = "../.."

func namesFrom(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

func knownFacts(t *testing.T) facts {
	return facts{
		Secrets:   namesFrom(t, "testdata/production-secret-names.txt"),
		Variables: namesFrom(t, "testdata/repository-variable-names.txt"),
	}
}

func codes(findings []finding, sev severity) []string {
	var out []string
	for _, f := range findings {
		if f.Severity == sev {
			out = append(out, f.Code)
		}
	}
	return out
}

func has(findings []finding, sev severity, code string) bool {
	for _, c := range codes(findings, sev) {
		if c == code {
			return true
		}
	}
	return false
}

// TestDeployConsistency checks the repository as it is. Errors fail the test;
// advisories are printed. DEPLOYCHECK_STRICT=1 makes advisories fail too.
func TestDeployConsistency(t *testing.T) {
	findings := check(os.DirFS(repoRoot), knownFacts(t))
	strict := os.Getenv("DEPLOYCHECK_STRICT") != ""
	for _, f := range findings {
		if f.Severity == sevError || strict {
			t.Errorf("%s", f)
		} else {
			t.Logf("%s", f)
		}
	}
}

// snapshot loads the frozen copy of the deploy-path files (testdata/tree) into
// memory so a test can break exactly one thing. The live repository files are
// not used here: editing them must never make these tests fail.
func snapshot(t *testing.T) fstest.MapFS {
	t.Helper()
	frozen := os.DirFS("testdata/tree")
	out := fstest.MapFS{}
	err := fs.WalkDir(frozen, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(frozen, name)
		if err != nil {
			return err
		}
		out[name] = &fstest.MapFile{Data: b}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func replaceIn(t *testing.T, tree fstest.MapFS, file, old, new string) {
	t.Helper()
	text := string(tree[file].Data)
	if !strings.Contains(text, old) {
		t.Fatalf("%s does not contain %q: the fixture is out of date", file, old)
	}
	tree[file] = &fstest.MapFile{Data: []byte(strings.Replace(text, old, new, 1))}
}

// Every rule must notice the breakage it exists for.
func TestCheckCatchesBreakage(t *testing.T) {
	cases := []struct {
		name   string
		code   string
		break_ func(t *testing.T, tree fstest.MapFS)
	}{
		{"secret renamed in the workflow", "workflow-unknown-secret", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "secrets.SSH_PRIVATE_KEY", "secrets.SSH_KEY")
		}},
		{"variable that does not exist", "workflow-unknown-variable", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "go build -v ./...", "go build -v ./... ${{ vars.GO_FLAGS }}")
		}},
		{"deploy does not wait for tests", "deploy-without-build", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "    needs: build\n", "")
		}},
		{"test step removed from the build job", "deploy-without-tests", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "      run: go test -v ./...\n", "      run: go vet ./...\n")
		}},
		{"deploy waits for a job that does not exist", "deploy-without-tests", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "    needs: build\n", "    needs: lint\n")
		}},
		{"bot pointed at a redis host that is not a service", "bot-redis-addr-mismatch", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, "- REDIS_ADDR=redis:6379", "- REDIS_ADDR=reddis:6379")
		}},
		{"bot pointed at the wrong redis port", "bot-redis-addr-mismatch", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, "- REDIS_ADDR=redis:6379", "- REDIS_ADDR=redis:6380")
		}},
		{"deploy runs on pull requests", "deploy-branch-guard", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "    if: github.event_name == 'push' && github.ref == 'refs/heads/main'\n", "")
		}},
		{"script resets to another branch", "deploy-script-branch-mismatch", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "git reset --hard origin/main", "git reset --hard origin/master")
		}},
		{"script loses errexit", "deploy-script-no-errexit", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "            set -euo pipefail\n", "")
		}},
		{"script loses the deploy path", "deploy-script-path", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, `cd "${{ secrets.DEPLOY_PATH }}"`, "cd /srv/app")
		}},
		{"script stops rebuilding", "deploy-script-no-rebuild", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "docker compose up -d --build", "docker compose up -d")
		}},
		{"host passed in clear text", "deploy-ssh-input", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "host: ${{ secrets.SSH_HOST }}", "host: bot.example.org")
		}},
		{"dockerfile moved", "compose-dockerfile-missing", func(t *testing.T, tree fstest.MapFS) {
			delete(tree, botDockerfile)
		}},
		{"service renamed", "compose-depends-on-unknown", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, "\n  instloader:\n", "\n  loader:\n")
		}},
		{"redis published to the internet", "compose-port-public", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, `"127.0.0.1:6381:6379"`, `"6381:6379"`)
		}},
		{"mounted config deleted", "compose-bind-source-missing", func(t *testing.T, tree fstest.MapFS) {
			delete(tree, "docker/loki/loki-config.yml")
		}},
		{"typo in a bot variable", "compose-env-unknown", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, "- REDIS_ADDR=redis:6379", "- REDIS_ADRR=redis:6379")
		}},
		{"redis password renamed on one side", "redis-secret-name-mismatch", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, configPath, `env:"REDIS_PASS"`, `env:"REDIS_PASSWORD"`)
		}},
		{"metrics port changed on one side", "prometheus-target-mismatch", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, "METRICS_SERVER_ADDR=:9091", "METRICS_SERVER_ADDR=:9100")
		}},
		{"binary renamed in the Makefile", "dockerfile-binary-mismatch", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, makefilePath, "BINARY_NAME=insta-bot", "BINARY_NAME=instabot")
		}},
		{"build target renamed", "dockerfile-make-target-missing", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, botDockerfile, "RUN make build", "RUN make compile")
		}},
		{"entry point moved", "makefile-cmd-path-missing", func(t *testing.T, tree fstest.MapFS) {
			delete(tree, configPath)
			delete(tree, mainPath)
		}},
		{"makefile restarts a service that is gone", "makefile-unknown-service", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, makefilePath, "--force-recreate bot\n", "--force-recreate telegram-bot\n")
		}},
		{"instloader port changed on one side", "instloader-port-mismatch", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, `"127.0.0.1:8003:8003"`, `"127.0.0.1:8003:8000"`)
		}},
		{"instloader app module renamed", "instloader-app-missing", func(t *testing.T, tree fstest.MapFS) {
			delete(tree, instloaderAppPath)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree := snapshot(t)
			if errs := codes(check(tree, knownFacts(t)), sevError); len(errs) != 0 {
				t.Fatalf("the unbroken snapshot already has errors: %v", errs)
			}
			tc.break_(t, tree)
			findings := check(tree, knownFacts(t))
			if !has(findings, sevError, tc.code) {
				t.Errorf("want error %q, got errors %v", tc.code, codes(findings, sevError))
			}
		})
	}
}

// Reasonable ways to write the same deploy path must not be reported as errors.
func TestAcceptedEdits(t *testing.T) {
	cases := []struct {
		name string
		edit func(t *testing.T, tree fstest.MapFS)
	}{
		{"runtime variable for the bot", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, "      - LOG_LEVEL=DEBUG\n", "      - LOG_LEVEL=DEBUG\n      - TZ=Europe/Kyiv\n")
		}},
		{"long port syntax", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, `      - "127.0.0.1:6381:6379"`,
				"      - target: 6379\n        published: \"6381\"\n        host_ip: 127.0.0.1")
		}},
		{"long volume syntax", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, "      - redis-data:/data\n",
				"      - type: volume\n        source: redis-data\n        target: /data\n")
		}},
		{"single file mounted from secrets", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, composePath, "      - ./secrets:/secrets:ro\n", "      - ./secrets/session.json:/secrets/session.json:ro\n")
		}},
		{"compose file named explicitly", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "docker compose up -d --build", "docker compose -f docker-compose.yml up -d --build")
		}},
		{"deploy path passed through the environment", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, `cd "${{ secrets.DEPLOY_PATH }}"`, `cd "$DEPLOY_PATH"`)
		}},
		{"git pull instead of fetch and reset", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "git fetch origin main", "git pull --ff-only origin main")
		}},
		{"branch guard written with ref_name", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "github.ref == 'refs/heads/main'", "github.ref_name == 'main'")
		}},
		{"built-in token", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, workflowPath, "      run: go build -v ./...\n",
				"      run: go build -v ./...\n      env:\n        GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}\n")
		}},
		{"binary copied to another path in the image", func(t *testing.T, tree fstest.MapFS) {
			replaceIn(t, tree, botDockerfile, `CMD ["./build/insta-bot"]`, `CMD ["/usr/local/bin/insta-bot"]`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree := snapshot(t)
			tc.edit(t, tree)
			if errs := codes(check(tree, knownFacts(t)), sevError); len(errs) != 0 {
				t.Errorf("a valid edit is reported as an error: %v", errs)
			}
		})
	}
}

// The hardened workflow kept in testdata is the proposal for review: it must
// pass with no errors and without the workflow advisories it is meant to close.
func TestProposedWorkflowClosesAdvisories(t *testing.T) {
	proposed, err := os.ReadFile("testdata/go.hardened.yml")
	if err != nil {
		t.Fatal(err)
	}
	tree := snapshot(t)
	tree[workflowPath] = &fstest.MapFile{Data: proposed}
	known := knownFacts(t)
	if !contains(known.Secrets, "SSH_HOST_FINGERPRINT") { // added to the names file when the proposal is adopted
		known.Secrets = append(known.Secrets, "SSH_HOST_FINGERPRINT")
	}

	findings := check(tree, known)
	if errs := codes(findings, sevError); len(errs) != 0 {
		t.Errorf("proposed workflow has errors: %v", errs)
	}
	for _, code := range []string{
		"deploy-host-key-not-pinned", "deploy-action-not-sha-pinned",
		"non-deploy-job-has-environment", "deploy-no-concurrency",
	} {
		if has(findings, sevAdvisory, code) {
			t.Errorf("proposed workflow still raises %q", code)
		}
	}

	// The frozen copy of today's workflow is what the proposal is measured against.
	before := check(snapshot(t), knownFacts(t))
	for _, code := range []string{"deploy-host-key-not-pinned", "deploy-action-not-sha-pinned"} {
		if !has(before, sevAdvisory, code) {
			t.Errorf("the frozen workflow does not raise %q: the rule is broken", code)
		}
	}
}
