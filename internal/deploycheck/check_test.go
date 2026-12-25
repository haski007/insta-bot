package deploycheck

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type severity string

const (
	// sevError: the deploy path would break, or a protection that exists
	// today would be lost.
	sevError severity = "ERROR"
	// sevAdvisory: a known gap or a dev-only breakage that needs a decision.
	sevAdvisory severity = "ADVISORY"
)

type finding struct {
	Severity severity
	Code     string
	Message  string
}

func (f finding) String() string { return fmt.Sprintf("%-8s %-34s %s", f.Severity, f.Code, f.Message) }

// facts are names (never values) known from outside the repository, as listed
// by `gh secret list --env production` and `gh variable list`.
type facts struct {
	Secrets   []string
	Variables []string
}

const (
	workflowPath       = ".github/workflows/go.yml"
	composePath        = "docker-compose.yml"
	makefilePath       = "Makefile"
	botDockerfile      = "docker/bot.Dockerfile"
	instloaderDocker   = "docker/instloader.Dockerfile"
	configPath         = "cmd/app/config.go"
	mainPath           = "cmd/app/main.go"
	prometheusPath     = "docker/prometheus/prometheus.yml"
	procfilePath       = "Procfile"
	goModPath          = "go.mod"
	dockerignorePath   = ".dockerignore"
	instloaderAppPath  = "instloader/server.py"
	sshActionPrefix    = "appleboy/ssh-action@"
	botService         = "bot"
	instloaderService  = "instloader"
	prometheusBotJob   = "insta-bot"
	hostProvidedMounts = "./secrets" // created on the server, not part of the repo
)

type workflowFile struct {
	On struct {
		Push struct {
			Branches []string `yaml:"branches"`
		} `yaml:"push"`
	} `yaml:"on"`
	Concurrency any                    `yaml:"concurrency"`
	Jobs        map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	Environment any            `yaml:"environment"`
	Needs       any            `yaml:"needs"`
	If          string         `yaml:"if"`
	Concurrency any            `yaml:"concurrency"`
	Steps       []workflowStep `yaml:"steps"`
}

type workflowStep struct {
	Uses string         `yaml:"uses"`
	Run  string         `yaml:"run"`
	With map[string]any `yaml:"with"`
}

type composeFile struct {
	Services map[string]composeService `yaml:"services"`
}

type composeService struct {
	Build *struct {
		Context    string `yaml:"context"`
		Dockerfile string `yaml:"dockerfile"`
	} `yaml:"build"`
	DependsOn   any      `yaml:"depends_on"`
	Environment any      `yaml:"environment"`
	Ports       []string `yaml:"ports"`
	Volumes     []string `yaml:"volumes"`
	Restart     string   `yaml:"restart"`
	Logging     any      `yaml:"logging"`
}

var (
	reSecretRef   = regexp.MustCompile(`\$\{\{\s*secrets\.([A-Za-z0-9_]+)\s*\}\}`)
	reVarRef      = regexp.MustCompile(`\$\{\{\s*vars\.([A-Za-z0-9_]+)\s*\}\}`)
	reFullSHA     = regexp.MustCompile(`@[0-9a-f]{40}$`)
	reGitBranch   = regexp.MustCompile(`(?m)^\s*git\s+(?:fetch\s+origin|checkout|reset\s+--hard\s+origin/)\s*([A-Za-z0-9._/-]+)\s*$`)
	reErrexit     = regexp.MustCompile(`(?m)^\s*set\s+-[a-z]*e`)
	reMakeVar     = regexp.MustCompile(`(?m)^([A-Z_]+)\s*\??=\s*(.*)$`)
	reMakeTarget  = regexp.MustCompile(`(?m)^([a-zA-Z0-9_-]+):`)
	reMakeRef     = regexp.MustCompile(`\$\(([A-Z_]+)\)`)
	reDockerCMD   = regexp.MustCompile(`(?m)^CMD\s+\[(.*)\]\s*$`)
	reDockerMake  = regexp.MustCompile(`(?m)^RUN\s+make\s+([a-zA-Z0-9_-]+)\s*$`)
	reDockerFrom  = regexp.MustCompile(`(?m)^FROM\s+(\S+)`)
	reDockerCopy  = regexp.MustCompile(`(?m)^COPY\s+\.\s+`)
	reExpose      = regexp.MustCompile(`(?m)^EXPOSE\s+(\d+)`)
	reEnvTag      = regexp.MustCompile("env:\"([A-Z0-9_]+)\"")
	reEnvVars     = regexp.MustCompile(`EnvVars:\s*\[\]string\{([^}]*)\}`)
	reFlagName    = regexp.MustCompile(`Name:\s+"([a-z_]+)"`)
	reQuoted      = regexp.MustCompile(`"([^"]+)"`)
	reInterpolate = regexp.MustCompile(`\$\{([A-Z0-9_]+)[:?-]`)
	reRestartLine = regexp.MustCompile(`(?m)^\s*\$\(COMPOSE\)\s+(?:up|build)\s+(.*)$`)
	reCLIFlag     = regexp.MustCompile(`(?:^|\s)-{1,2}([a-z_]+)`)
)

func read(fsys fs.FS, name string) (string, bool) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func exists(fsys fs.FS, name string) bool {
	_, err := fs.Stat(fsys, path.Clean(name))
	return err == nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func asList(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			out = append(out, fmt.Sprint(x))
		}
		return out
	case map[string]any:
		out := make([]string, 0, len(t))
		for k := range t {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return nil
}

// envKeys returns the variable names of a compose `environment` section in
// either its list ("K=V") or its mapping form.
func envKeys(v any) map[string]string {
	out := map[string]string{}
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			k, val, _ := strings.Cut(fmt.Sprint(x), "=")
			out[k] = val
		}
	case map[string]any:
		for k, val := range t {
			out[k] = fmt.Sprint(val)
		}
	}
	return out
}

// check runs every consistency rule against the repository tree in fsys.
func check(fsys fs.FS, known facts) []finding {
	var out []finding
	add := func(sev severity, code, format string, args ...any) {
		out = append(out, finding{Severity: sev, Code: code, Message: fmt.Sprintf(format, args...)})
	}

	composeText, composeOK := read(fsys, composePath)
	var compose composeFile
	if !composeOK {
		add(sevError, "compose-missing", "%s not found", composePath)
	} else if err := yaml.Unmarshal([]byte(composeText), &compose); err != nil {
		add(sevError, "compose-unparsable", "%s: %v", composePath, err)
	}

	checkWorkflow(fsys, known, len(compose.Services) > 0, add)
	if composeOK {
		checkCompose(fsys, compose, composeText, add)
	}
	checkBuild(fsys, compose, add)

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Severity != out[j].Severity {
			return out[i].Severity == sevError
		}
		return out[i].Code < out[j].Code
	})
	return out
}

func checkWorkflow(fsys fs.FS, known facts, haveCompose bool, add func(severity, string, string, ...any)) {
	text, ok := read(fsys, workflowPath)
	if !ok {
		add(sevError, "workflow-missing", "%s not found", workflowPath)
		return
	}
	var wf workflowFile
	if err := yaml.Unmarshal([]byte(text), &wf); err != nil {
		add(sevError, "workflow-unparsable", "%s: %v", workflowPath, err)
		return
	}

	// Names used by the workflow against names that exist on GitHub.
	used := map[string]bool{}
	for _, m := range reSecretRef.FindAllStringSubmatch(text, -1) {
		used[m[1]] = true
		if !contains(known.Secrets, m[1]) {
			add(sevError, "workflow-unknown-secret", "workflow reads secrets.%s, which is not defined for the production environment", m[1])
		}
	}
	for _, s := range known.Secrets {
		if !used[s] {
			add(sevAdvisory, "workflow-unused-secret", "secret %s is defined but the workflow never reads it", s)
		}
	}
	usedVars := map[string]bool{}
	for _, m := range reVarRef.FindAllStringSubmatch(text, -1) {
		usedVars[m[1]] = true
		if !contains(known.Variables, m[1]) {
			add(sevError, "workflow-unknown-variable", "workflow reads vars.%s, which is not defined", m[1])
		}
	}
	var stale []string
	for _, v := range known.Variables {
		if !usedVars[v] {
			stale = append(stale, v)
		}
	}
	if len(stale) > 0 {
		add(sevAdvisory, "stale-repository-variables", "repository variables no workflow reads (the bot takes its settings from the server's .env): %s", strings.Join(stale, ", "))
	}

	// The deploy job is the one that runs the SSH action.
	var deployName string
	var deploy workflowJob
	var ssh workflowStep
	for name, job := range wf.Jobs {
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, sshActionPrefix) {
				deployName, deploy, ssh = name, job, step
			}
		}
	}
	if deployName == "" {
		add(sevError, "deploy-job-missing", "no job uses %s", strings.TrimSuffix(sshActionPrefix, "@"))
		return
	}
	for name, job := range wf.Jobs {
		if name != deployName && job.Environment != nil {
			add(sevAdvisory, "non-deploy-job-has-environment", "job %q declares an environment, which hands it the deploy secrets it does not need", name)
		}
	}

	branches := wf.On.Push.Branches
	if len(asList(deploy.Needs)) == 0 {
		add(sevError, "deploy-without-build", "job %q does not wait for the build/test job (needs:)", deployName)
	}
	guarded := false
	for _, b := range branches {
		if strings.Contains(deploy.If, "refs/heads/"+b) {
			guarded = true
		}
	}
	if !guarded || !strings.Contains(deploy.If, "push") {
		add(sevError, "deploy-branch-guard", "job %q is not limited to pushes to %v (if: %q)", deployName, branches, deploy.If)
	}
	if deploy.Concurrency == nil && wf.Concurrency == nil {
		add(sevAdvisory, "deploy-no-concurrency", "two pushes in a row can run two deploys on the server at once (no concurrency group)")
	}

	for _, input := range []string{"host", "username", "key"} {
		if !reSecretRef.MatchString(fmt.Sprint(ssh.With[input])) {
			add(sevError, "deploy-ssh-input", "ssh input %q is not taken from a secret", input)
		}
	}
	if fmt.Sprint(ssh.With["fingerprint"]) == "<nil>" || strings.TrimSpace(fmt.Sprint(ssh.With["fingerprint"])) == "" {
		add(sevAdvisory, "deploy-host-key-not-pinned", "ssh input \"fingerprint\" is not set: the action accepts any host key, so a stale or hijacked address is not detected")
	}
	if !reFullSHA.MatchString(ssh.Uses) {
		add(sevAdvisory, "deploy-action-not-sha-pinned", "%s is pinned by tag, not by commit SHA", ssh.Uses)
	}

	script := fmt.Sprint(ssh.With["script"])
	if !reErrexit.MatchString(script) {
		add(sevError, "deploy-script-no-errexit", "deploy script does not start with `set -e`: a failed step would not stop the deploy")
	}
	if !strings.Contains(script, `cd "${{ secrets.DEPLOY_PATH }}"`) {
		add(sevError, "deploy-script-path", "deploy script does not cd into secrets.DEPLOY_PATH")
	}
	gitBranches := map[string]bool{}
	for _, m := range reGitBranch.FindAllStringSubmatch(script, -1) {
		gitBranches[m[1]] = true
	}
	if len(gitBranches) == 0 {
		add(sevError, "deploy-script-no-git-update", "deploy script does not update the server checkout from origin")
	}
	for b := range gitBranches {
		if !contains(branches, b) {
			add(sevError, "deploy-script-branch-mismatch", "deploy script works with branch %q, but the workflow deploys on pushes to %v", b, branches)
		}
	}
	if len(gitBranches) > 1 {
		add(sevError, "deploy-script-branch-mismatch", "deploy script mixes branches: %v", asList(mapKeys(gitBranches)))
	}
	if haveCompose && !regexp.MustCompile(`docker compose up\b.*--build`).MatchString(script) {
		add(sevError, "deploy-script-no-rebuild", "deploy script does not run `docker compose up … --build`, so images built from this repo would stay stale")
	}
}

func mapKeys(m map[string]bool) any {
	out := make([]any, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].(string) < out[j].(string) })
	return out
}

func checkCompose(fsys fs.FS, compose composeFile, composeText string, add func(severity, string, string, ...any)) {
	names := make([]string, 0, len(compose.Services))
	for name := range compose.Services {
		names = append(names, name)
	}
	sort.Strings(names)

	var noRestart, noLogging []string
	for _, name := range names {
		svc := compose.Services[name]
		if svc.Build != nil {
			dockerfile := path.Join(svc.Build.Context, svc.Build.Dockerfile)
			if !exists(fsys, dockerfile) {
				add(sevError, "compose-dockerfile-missing", "service %q builds from %s, which does not exist", name, dockerfile)
			}
		}
		for _, dep := range asList(svc.DependsOn) {
			if _, ok := compose.Services[dep]; !ok {
				add(sevError, "compose-depends-on-unknown", "service %q depends on %q, which is not a service", name, dep)
			}
		}
		for _, port := range svc.Ports {
			if !strings.HasPrefix(port, "127.0.0.1:") && !strings.HasPrefix(port, "localhost:") {
				add(sevError, "compose-port-public", "service %q publishes %q on every interface of the server", name, port)
			}
		}
		for _, vol := range svc.Volumes {
			src, _, _ := strings.Cut(vol, ":")
			if !strings.HasPrefix(src, "./") || src == hostProvidedMounts {
				continue // named volume, absolute host path, or created on the server
			}
			if !exists(fsys, src) {
				add(sevError, "compose-bind-source-missing", "service %q mounts %s, which is not in the repository", name, src)
			}
		}
		if svc.Restart == "" {
			noRestart = append(noRestart, name)
		}
		if svc.Logging == nil {
			noLogging = append(noLogging, name)
		}
	}
	if len(noRestart) > 0 {
		add(sevAdvisory, "compose-no-restart-policy", "services that stay down after a crash or a server reboot: %s", strings.Join(noRestart, ", "))
	}
	if len(noLogging) > 0 && !strings.Contains(composeText, "x-logging") {
		add(sevAdvisory, "compose-no-log-rotation", "no log size limit (json-file grows without bound): %s", strings.Join(noLogging, ", "))
	}

	// Names the bot is given by compose must be names the binary reads.
	configText, _ := read(fsys, configPath)
	mainText, _ := read(fsys, mainPath)
	consumed := map[string]bool{}
	for _, m := range reEnvTag.FindAllStringSubmatch(configText, -1) {
		consumed[m[1]] = true
	}
	for _, m := range reEnvVars.FindAllStringSubmatch(mainText, -1) {
		for _, q := range reQuoted.FindAllStringSubmatch(m[1], -1) {
			consumed[q[1]] = true
		}
	}
	if bot, ok := compose.Services[botService]; ok {
		for key := range envKeys(bot.Environment) {
			if !consumed[key] {
				add(sevError, "compose-env-unknown", "compose sets %s for the bot, but the binary reads no such variable", key)
			}
		}
	}
	// Variables compose interpolates from the server's .env for other
	// services and the bot also needs under the same name.
	for _, m := range reInterpolate.FindAllStringSubmatch(composeText, -1) {
		if strings.HasPrefix(m[1], "REDIS_") && !consumed[m[1]] {
			add(sevError, "redis-secret-name-mismatch", "compose configures redis from %s, but the bot reads no variable with that name", m[1])
		}
	}

	// Prometheus scrapes the bot by service name and metrics port.
	if promText, ok := read(fsys, prometheusPath); ok {
		var prom struct {
			ScrapeConfigs []struct {
				JobName       string `yaml:"job_name"`
				StaticConfigs []struct {
					Targets []string `yaml:"targets"`
				} `yaml:"static_configs"`
			} `yaml:"scrape_configs"`
		}
		if err := yaml.Unmarshal([]byte(promText), &prom); err != nil {
			add(sevError, "prometheus-unparsable", "%s: %v", prometheusPath, err)
		}
		metricsAddr := envKeys(compose.Services[botService].Environment)["METRICS_SERVER_ADDR"]
		for _, sc := range prom.ScrapeConfigs {
			if sc.JobName != prometheusBotJob {
				continue
			}
			for _, st := range sc.StaticConfigs {
				for _, target := range st.Targets {
					host, port, _ := strings.Cut(target, ":")
					if _, ok := compose.Services[host]; !ok || (metricsAddr != "" && ":"+port != metricsAddr) {
						add(sevError, "prometheus-target-mismatch", "prometheus scrapes %s, compose runs the bot metrics on service %q address %q", target, botService, metricsAddr)
					}
				}
			}
		}
	}
}

func checkBuild(fsys fs.FS, compose composeFile, add func(severity, string, string, ...any)) {
	makeText, makeOK := read(fsys, makefilePath)
	vars := map[string]string{}
	targets := map[string]bool{}
	if makeOK {
		for _, m := range reMakeVar.FindAllStringSubmatch(makeText, -1) {
			vars[m[1]] = strings.TrimSpace(m[2])
		}
		for _, m := range reMakeTarget.FindAllStringSubmatch(makeText, -1) {
			targets[m[1]] = true
		}
	}
	expand := func(s string) string {
		for i := 0; i < 5; i++ {
			s = reMakeRef.ReplaceAllStringFunc(s, func(ref string) string { return vars[reMakeRef.FindStringSubmatch(ref)[1]] })
		}
		return s
	}

	if dockerText, ok := read(fsys, botDockerfile); ok {
		if m := reDockerMake.FindStringSubmatch(dockerText); m != nil && !targets[m[1]] {
			add(sevError, "dockerfile-make-target-missing", "%s runs `make %s`, which the Makefile does not define", botDockerfile, m[1])
		}
		if m := reDockerCMD.FindStringSubmatch(dockerText); m != nil && makeOK {
			cmd := reQuoted.FindStringSubmatch(m[1])
			built := expand("$(BINARY_PATH)$(BINARY_NAME)")
			if cmd == nil || path.Clean(cmd[1]) != path.Clean(built) {
				add(sevError, "dockerfile-binary-mismatch", "%s starts %s, but `make build` produces %s", botDockerfile, m[1], built)
			}
		}
		goVersion := ""
		if modText, ok := read(fsys, goModPath); ok {
			if m := regexp.MustCompile(`(?m)^go\s+(\S+)`).FindStringSubmatch(modText); m != nil {
				goVersion = m[1]
			}
		}
		if m := reDockerFrom.FindStringSubmatch(dockerText); m != nil && strings.HasSuffix(m[1], ":latest") {
			add(sevAdvisory, "base-image-unpinned", "%s builds FROM %s while go.mod asks for go %s: a rebuild can pick up a different toolchain", botDockerfile, m[1], goVersion)
		}
		if reDockerCopy.MatchString(dockerText) && !exists(fsys, dockerignorePath) {
			add(sevAdvisory, "no-dockerignore", "%s copies the whole checkout and there is no .dockerignore: the server's .env and secrets/ end up inside the bot image", botDockerfile)
		}
	}
	if makeOK {
		cmdPath := path.Clean(expand("$(CMD_PATH)"))
		if entries, err := fs.Glob(fsys, path.Join(cmdPath, "*.go")); err != nil || len(entries) == 0 {
			add(sevError, "makefile-cmd-path-missing", "Makefile builds %s, which has no Go files", cmdPath)
		}
		for _, m := range reRestartLine.FindAllStringSubmatch(makeText, -1) {
			for _, word := range strings.Fields(m[1]) {
				if strings.HasPrefix(word, "-") {
					continue
				}
				if _, ok := compose.Services[word]; !ok && len(compose.Services) > 0 {
					add(sevError, "makefile-unknown-service", "Makefile restarts service %q, which docker-compose.yml does not define", word)
				}
			}
		}
	}

	if dockerText, ok := read(fsys, instloaderDocker); ok {
		port := ""
		if m := regexp.MustCompile(`"--port",\s*"(\d+)"`).FindStringSubmatch(dockerText); m != nil {
			port = m[1]
		}
		if m := reExpose.FindStringSubmatch(dockerText); m != nil && port != "" && m[1] != port {
			add(sevError, "instloader-port-mismatch", "%s exposes %s but uvicorn listens on %s", instloaderDocker, m[1], port)
		}
		if svc, ok := compose.Services[instloaderService]; ok && port != "" {
			for _, p := range svc.Ports {
				if !strings.HasSuffix(p, ":"+port) {
					add(sevError, "instloader-port-mismatch", "compose maps %q but instloader listens on %s", p, port)
				}
			}
		}
		if m := regexp.MustCompile(`"([a-z_.]+):app"`).FindStringSubmatch(dockerText); m != nil {
			module := strings.ReplaceAll(m[1], ".", "/") + ".py"
			if src, ok := read(fsys, module); !ok || !strings.Contains(src, "app = FastAPI(") {
				add(sevError, "instloader-app-missing", "%s starts %s:app, but %s does not define it", instloaderDocker, m[1], module)
			}
		}
	}

	// Start commands outside the deploy path: flags they pass must exist.
	mainText, _ := read(fsys, mainPath)
	defined := map[string]bool{"help": true, "h": true, "version": true, "v": true}
	for _, m := range reFlagName.FindAllStringSubmatch(mainText, -1) {
		defined[m[1]] = true
	}
	startCommands := map[string]string{}
	if procText, ok := read(fsys, procfilePath); ok {
		_, cmd, _ := strings.Cut(procText, ":")
		startCommands[procfilePath] = cmd
	}
	for _, line := range strings.Split(makeText, "\n") {
		if strings.Contains(line, "$(GORUN)") {
			_, args, _ := strings.Cut(line, "*.go")
			startCommands["Makefile: "+strings.TrimSpace(line)] = args
		}
	}
	for where, cmd := range startCommands {
		for _, m := range reCLIFlag.FindAllStringSubmatch(cmd, -1) {
			if !defined[m[1]] {
				add(sevAdvisory, "start-command-unknown-flag", "%s passes -%s, which the binary does not define (it exits with \"flag provided but not defined\")", where, m[1])
			}
		}
	}
}
