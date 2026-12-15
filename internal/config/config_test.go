package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const file = `
program: acme
forge: { kind: gitlab, url: https://gitlab.example.com }
committer: { email: graft@example.com }
repositories:
- { path: acme/api, entity: "repository:acme-api" }
approvers:
- { path: teams, values: [platform] }
lanes:
- id: developer
  members: [{ path: teams, values: [builders] }]
`

// set gives the environment a whole, working setup.
func set(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "program.yaml")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"GRAFT_PROGRAM_FILE": path, "GRAFT_AUTH_MODE": "proxy", "GRAFT_ORRERY_URL": "http://hub.example.com/",
		"GRAFT_ORRERY_TOKEN": "a", "ORRERY_PUSH_TOKEN": "b", "GRAFT_FORGE_TOKEN_FILE": "/run/secrets/forge",
		"GRAFT_GITHUB_APP_ID": "", "GRAFT_GITHUB_APP_KEY_FILE": "", "GRAFT_BUILD_TIMEOUT": "", "GRAFT_SANDBOX": "", "GRAFT_SANDBOX_POD_FILE": "",
		"GRAFT_VANTAGE_URL": "https://vantage.example.com", "GRAFT_VANTAGE_TOKEN": "c",
		"GRAFT_DATABASE_URL": "postgres://graft@db.example.com/graft", "GRAFT_DATABASE_AUTH": "",
		"GRAFT_MODEL_KEY_FILE": "/run/secrets/model", "GRAFT_SIGNIN": "", "GRAFT_SEAL": "",
	} {
		t.Setenv(k, v)
	}
}

func TestFromEnv(t *testing.T) {
	set(t)
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.Program.Name != "acme" || c.OrreryURL != "http://hub.example.com" || c.HandleURL != "http://127.0.0.1:8082" || c.BuildRounds != 3 {
		t.Errorf("config: %+v", c)
	}
}

func TestFromEnvRefusesAHalfSetup(t *testing.T) {
	for name, env := range map[string][2]string{
		"no program file":                 {"GRAFT_PROGRAM_FILE", ""},
		"no hub":                          {"GRAFT_ORRERY_URL", ""},
		"no source token":                 {"ORRERY_PUSH_TOKEN", ""},
		"no forge credential":             {"GRAFT_FORGE_TOKEN_FILE", ""},
		"no word on who signs people in":  {"GRAFT_AUTH_MODE", ""},
		"a duration that is not one":      {"GRAFT_BUILD_TIMEOUT", "soon"},
		"a sandbox it does not know":      {"GRAFT_SANDBOX", "docker"},
		"pods with no pod to make":        {"GRAFT_SANDBOX", "kubernetes"},
		"no database":                     {"GRAFT_DATABASE_URL", ""},
		"a database sign-in it lacks":     {"GRAFT_DATABASE_AUTH", "kerberos"},
		"no model credential":             {"GRAFT_MODEL_KEY_FILE", ""},
		"a sign-in it has no adapter for": {"GRAFT_SIGNIN", "okta"},
		"entra with no tenant":            {"GRAFT_SIGNIN", "entra"},
		"a seal it has no adapter for":    {"GRAFT_SEAL", "rot13"},
		"a key vault seal with no key":    {"GRAFT_SEAL", "azure"},
	} {
		set(t)
		t.Setenv(env[0], env[1])
		if _, err := FromEnv(); err == nil {
			t.Errorf("%s: started", name)
		}
	}
	set(t)
	t.Setenv("GRAFT_GITHUB_APP_ID", "1")
	t.Setenv("GRAFT_GITHUB_APP_KEY_FILE", "/run/secrets/app")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("two forge credentials: %v", err)
	}
	t.Setenv("GRAFT_FORGE_TOKEN_FILE", "")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "github only") {
		t.Errorf("a GitHub App on gitlab: %v", err)
	}
}

func TestWorkspaceNeedsNoRunnerSettings(t *testing.T) {
	t.Setenv("GRAFT_PROGRAM_FILE", "")
	w := WorkspaceFromEnv()
	if w.WorkDir == "" || w.Listen == "" {
		t.Errorf("workspace: %+v", w)
	}
}

func TestVantageIsRequiredForTheTickets(t *testing.T) {
	set(t)
	t.Setenv("GRAFT_VANTAGE_TOKEN", "")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "GRAFT_VANTAGE_TOKEN") {
		t.Fatalf("no Vantage token: %v", err)
	}
}

func TestTemplatesNeedTheirAgentsTokens(t *testing.T) {
	set(t)
	dir := filepath.Dir(os.Getenv("GRAFT_PROGRAM_FILE"))
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmpl := "name: writer\nversion: 1\nowner: lead@example.com\ndiscipline: work\nimage: registry.example.com/writer:1\nmodel: claude-sonnet-5-5\ninstructions: Write.\n" +
		"budget: { run: 1, window: 5, per: 7d }\nruns_per_person: 1\nlives: 1h\nwaits: 1d\nhanded_by: [{ values: [lead@example.com] }]\noffered: { kinds: [WORK] }\ntests: [{ task: Say hi., expect: [hi] }]\n"
	if err := os.WriteFile(filepath.Join(dir, "agents", "writer.yaml"), []byte(tmpl), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("GRAFT_PROGRAM_FILE"), []byte(file+"templates: agents\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRAFT_VANTAGE_AGENT_TOKEN_DIR", "")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "GRAFT_VANTAGE_AGENT_TOKEN_DIR") {
		t.Fatalf("templates with no agent tokens: %v", err)
	}
	t.Setenv("GRAFT_VANTAGE_AGENT_TOKEN_DIR", "/run/secrets/agents")
	if c, err := FromEnv(); err != nil || c.Program.Template("writer") == nil {
		t.Fatalf("%v", err)
	}
}

func TestALiveTemplateNeedsTheSenderThatOpensItsSessions(t *testing.T) {
	set(t)
	dir := filepath.Dir(os.Getenv("GRAFT_PROGRAM_FILE"))
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmpl := "name: desk\nversion: 1\nowner: lead@example.com\nruns: live\ncovers: workspace\ntools:\n- { id: lookup, authority: machine, action: acme_lookup }\n"
	if err := os.WriteFile(filepath.Join(dir, "agents", "desk.yaml"), []byte(tmpl), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("GRAFT_PROGRAM_FILE"), []byte(file+"templates: agents\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A live template signs in as no agent of its own, so it needs no token.
	t.Setenv("GRAFT_VANTAGE_AGENT_TOKEN_DIR", "")
	t.Setenv("GRAFT_EVENTS_TOKEN_DIR", "")
	t.Setenv("GRAFT_LIVE_SENDER", "")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "GRAFT_EVENTS_TOKEN_DIR") || !strings.Contains(err.Error(), "GRAFT_LIVE_SENDER") {
		t.Fatalf("a live template with no way to open a session: %v", err)
	}
	t.Setenv("GRAFT_EVENTS_TOKEN_DIR", "/run/secrets/events")
	t.Setenv("GRAFT_LIVE_SENDER", "vantage")
	if c, err := FromEnv(); err != nil || c.LiveSender != "vantage" || !c.Program.Template("desk").Live() {
		t.Fatalf("%v", err)
	}
}

func TestTheIdleLimitStandsPastTheStartWait(t *testing.T) {
	for name, tc := range map[string]struct {
		start, idle string
		want        time.Duration
		refused     bool
	}{
		"the default":                            {want: 15 * time.Minute},
		"a long start wait moves the default":    {start: "15m", want: 20 * time.Minute},
		"a limit set longer than the start wait": {start: "15m", idle: "30m", want: 30 * time.Minute},
		"a limit set inside the start wait":      {start: "15m", idle: "10m", refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			set(t)
			t.Setenv("GRAFT_SANDBOX_START_WAIT", tc.start)
			t.Setenv("GRAFT_SANDBOX_IDLE", tc.idle)
			c, err := FromEnv()
			if tc.refused {
				if err == nil {
					t.Fatal("an idle limit inside the start wait was taken")
				}
				return
			}
			if err != nil || c.SandboxIdle != tc.want {
				t.Fatalf("idle %s, %v; want %s", c.SandboxIdle, err, tc.want)
			}
		})
	}
}

func TestASeatsComputerNeedsSandboxesOfItsOwnAndTheSeatsEngine(t *testing.T) {
	for name, tc := range map[string]struct {
		sandbox, engine string
		ok              bool
	}{
		"its own sandboxes and seats": {sandbox: SandboxAgent, engine: "graft-seats:8084", ok: true},
		"no seats":                    {sandbox: SandboxAgent},
		"the shared engine":           {sandbox: SandboxShared, engine: "graft-seats:8084"},
	} {
		t.Run(name, func(t *testing.T) {
			set(t)
			t.Setenv("GRAFT_SANDBOX", tc.sandbox)
			t.Setenv("GRAFT_SANDBOX_IMAGE", "registry.example.com/graft:18")
			t.Setenv("GRAFT_SEAT_ENGINE", tc.engine)
			t.Setenv("GRAFT_SANDBOX_SCRATCH_TEMPLATE", "graft-scratch")
			for k, v := range map[string]string{"GRAFT_EVENTS_TOKEN_DIR": t.TempDir(), "GRAFT_LIVE_SENDER": "vantage", "GRAFT_SEAT_TOKEN_FILE": "/run/secrets/seats", "GRAFT_SEAT_GATE": "http://graft-handle:8082/model"} {
				t.Setenv(k, v)
			}
			c, err := FromEnv()
			if tc.ok != (err == nil) || (tc.ok && c.SandboxScratchTemplate != "graft-scratch") {
				t.Fatalf("%+v: %v", c.SandboxScratchTemplate, err)
			}
		})
	}
}

func TestAWarmBuildNeedsTheTemplateThatWritesIt(t *testing.T) {
	for name, tc := range map[string]struct {
		sandbox, template, dir, keep string
		ok                           bool
	}{
		"its own sandboxes and their template": {sandbox: SandboxAgent, template: "graft-warm", dir: "/warm", ok: true},
		"its own sandboxes with no template":   {sandbox: SandboxAgent, dir: "/warm"},
		"one shared sandbox":                   {sandbox: SandboxShared, dir: "/warm", ok: true},
		"no warm build":                        {sandbox: SandboxAgent, ok: true},
		"a relative folder":                    {sandbox: SandboxShared, dir: "warm"},
		"none kept":                            {sandbox: SandboxShared, dir: "/warm", keep: "0"},
	} {
		t.Run(name, func(t *testing.T) {
			set(t)
			t.Setenv("GRAFT_SANDBOX", tc.sandbox)
			t.Setenv("GRAFT_SANDBOX_IMAGE", "registry.example.com/graft:18")
			t.Setenv("GRAFT_SANDBOX_WARM_TEMPLATE", tc.template)
			t.Setenv("GRAFT_WARM_DIR", tc.dir)
			if tc.keep != "" {
				t.Setenv("GRAFT_WARM_KEEP", tc.keep)
			}
			c, err := FromEnv()
			if tc.ok != (err == nil) || (tc.ok && (c.WarmKeep != 3 || c.WarmLimit != 90*time.Minute)) {
				t.Fatalf("%+v: %v", c, err)
			}
		})
	}
}

func TestTheStarterKindIsRefusedWithWhatToSetInItsPlace(t *testing.T) {
	set(t)
	t.Setenv("GRAFT_SANDBOX", "starter")
	_, err := FromEnv()
	if err == nil || !strings.Contains(err.Error(), "GRAFT_SANDBOX=agent-sandbox") || !strings.Contains(err.Error(), "GRAFT_SANDBOX_TEMPLATE") {
		t.Fatalf("got %v", err)
	}
	t.Setenv("GRAFT_SANDBOX", "agent-sandbox")
	t.Setenv("GRAFT_SANDBOX_TEMPLATE", "graft-own")
	c, err := FromEnv()
	if err != nil || c.SandboxTemplate != "graft-own" || c.SandboxImage != "" {
		t.Fatalf("%q %q: %v", c.SandboxTemplate, c.SandboxImage, err)
	}
}
