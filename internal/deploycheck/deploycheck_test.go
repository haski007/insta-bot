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

// snapshot copies the files the check reads into memory so a test can break
// exactly one thing.
func snapshot(t *testing.T) fstest.MapFS {
	t.Helper()
	real := os.DirFS(repoRoot)
	out := fstest.MapFS{}
	for _, name := range []string{
		workflowPath, composePath, makefilePath, botDockerfile, instloaderDocker, configPath, mainPath,
		prometheusPath, procfilePath, goModPath, instloaderAppPath,
		"docker/loki/loki-config.yml", "docker/promtail/promtail-config.yml",
	} {
		b, err := fs.ReadFile(real, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		out[name] = &fstest.MapFile{Data: b}
	}
	out["docker/grafana/provisioning/placeholder"] = &fstest.MapFile{}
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
	known.Secrets = append(known.Secrets, "SSH_HOST_FINGERPRINT")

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

	current := check(snapshot(t), knownFacts(t))
	for _, code := range []string{"deploy-host-key-not-pinned", "deploy-action-not-sha-pinned"} {
		if !has(current, sevAdvisory, code) {
			t.Errorf("current workflow no longer raises %q: drop it from this test and from the proposal", code)
		}
	}
}
