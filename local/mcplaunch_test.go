package local

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMain doubles as a fake embeddedci-mcp: the scripts fakeTool writes run this test binary with
// FAKE_MCP_VERSION set.
func TestMain(m *testing.M) {
	if v := os.Getenv("FAKE_MCP_VERSION"); v != "" {
		srv := mcp.NewServer(&mcp.Implementation{Name: "embeddedci-benchpod", Version: v}, nil)
		_ = srv.Run(context.Background(), &mcp.StdioTransport{})
		return
	}
	os.Exit(m.Run())
}

// toolEnv is a computer with nothing installed: an empty PATH folder (returned) and no others.
func toolEnv(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake tools are shell scripts")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("BENCHPOD_MCP_COMMAND", "")
	t.Setenv("BENCHPOD_OFFLINE", "")
	old := mcpToolDirs
	mcpToolDirs = func() []string { return nil }
	t.Cleanup(func() { mcpToolDirs = old })
	return bin
}

// fakeTool writes an executable that logs its arguments and then runs body.
func fakeTool(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho \"$@\" >> '"+p+".log'\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func fakeMCP(version string) string {
	self, _ := os.Executable()
	return "FAKE_MCP_VERSION=" + version + " exec '" + self + "'"
}

func sources(l []mcpLaunch) string {
	var s []string
	for _, x := range l {
		s = append(s, string(x.source))
	}
	return strings.Join(s, ",")
}

func launches(t *testing.T, env map[string]string, install, offline bool) ([]mcpLaunch, error) {
	t.Helper()
	return mcpLaunches(context.Background(), env, t.TempDir(), install, offline, t.Logf)
}

func TestPinnedMCPComesBeforeAnInstalledOne(t *testing.T) {
	bin := toolEnv(t)
	fakeTool(t, bin, "embeddedci-mcp", "")
	fakeTool(t, bin, "uvx", "")
	l, err := launches(t, nil, false, false)
	if err != nil || sources(l) != "pinned,installed" {
		t.Fatalf("%s, %v; want the pinned release, then the installed one", sources(l), err)
	}
	if got := strings.Join(l[0].args, " "); got != "--from "+MCPSpec+" embeddedci-mcp" {
		t.Errorf("uvx args %q", got)
	}
	l, _ = launches(t, nil, false, true)
	if sources(l) != "pinned,installed" || l[0].args[0] != "--offline" {
		t.Errorf("offline: %+v; want uvx --offline first", l)
	}
}

func TestMCPOverrideIsTheOnlyLaunch(t *testing.T) {
	bin := toolEnv(t)
	installed := fakeTool(t, bin, "embeddedci-mcp", "")
	fakeTool(t, bin, "uvx", "")
	l, err := launches(t, map[string]string{"BENCHPOD_MCP_COMMAND": "embeddedci-mcp --flag"}, false, false)
	if err != nil || sources(l) != "override" || l[0].name != installed || strings.Join(l[0].args, " ") != "--flag" {
		t.Fatalf("%+v, %v; want only %s --flag", l, err, installed)
	}
}

func TestMCPWithoutUV(t *testing.T) {
	bin := toolEnv(t)
	if _, err := launches(t, nil, false, true); err == nil || !strings.Contains(err.Error(), MCPSpec) {
		t.Errorf("offline with nothing installed: %v; want the version to install", err)
	}
	fakeTool(t, bin, "embeddedci-mcp", "")
	if l, err := launches(t, nil, false, true); err != nil || sources(l) != "installed" {
		t.Errorf("offline: %s, %v; want the installed one", sources(l), err)
	}
	if _, err := launches(t, nil, false, false); !errors.Is(err, errNoUV) {
		t.Errorf("online: %v; want errNoUV, so the app fetches uv for the pinned release", err)
	}

	platform := runtime.GOOS + "/" + runtime.GOARCH
	archive := tarGz(t, map[string]string{"uv-test-target/uvx": "uvx"})
	serveUV(t, platform, ".tar.gz", archive, sum(archive))
	if l, err := launches(t, nil, true, false); err != nil || sources(l) != "pinned,installed" {
		t.Errorf("install: %s, %v", sources(l), err)
	}
	serveUV(t, platform, ".tar.gz", archive, strings.Repeat("0", 64))
	if l, err := launches(t, nil, true, false); err != nil || sources(l) != "installed" {
		t.Errorf("uv blocked: %s, %v; want the installed one", sources(l), err)
	}
}

type mcpInfo struct {
	State   string `json:"state"`
	Error   string `json:"error"`
	Version string `json:"version"`
	Source  string `json:"source"`
	Tested  string `json:"tested_version"`
}

func startAndRead(t *testing.T) (*App, mcpInfo) {
	t.Helper()
	app, err := NewApp(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	_, _ = app.mcp(context.Background())
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/api/state", nil))
	var st struct {
		MCP mcpInfo `json:"mcp"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	return app, st.MCP
}

// An old embeddedci-mcp on PATH does not shadow the pinned one, and the state names what runs.
func TestStartUsesThePinnedMCP(t *testing.T) {
	bin := toolEnv(t)
	fakeTool(t, bin, "embeddedci-mcp", fakeMCP("1.0.0"))
	fakeTool(t, bin, "uvx", fakeMCP(MCPVersion()))
	app, got := startAndRead(t)
	if want := (mcpInfo{"ready", "", MCPVersion(), "pinned", MCPVersion()}); got != want {
		t.Fatalf("state %+v, want %+v", got, want)
	}
	if log := strings.Join(app.mcpLog.Lines(), "\n"); !strings.Contains(log, "running embeddedci-mcp "+MCPVersion()+" (pinned") {
		t.Errorf("the log does not record the version:\n%s", log)
	}
}

// Offline with an empty uv cache: uvx fails and the installed copy runs, marked as such.
func TestStartFallsBackToTheInstalledMCPOffline(t *testing.T) {
	bin := toolEnv(t)
	t.Setenv("BENCHPOD_OFFLINE", "1")
	fakeTool(t, bin, "embeddedci-mcp", fakeMCP("1.0.0"))
	uvx := fakeTool(t, bin, "uvx", "echo 'not in the cache' >&2; exit 1")
	_, got := startAndRead(t)
	if want := (mcpInfo{"ready", "", "1.0.0", "installed", MCPVersion()}); got != want {
		t.Fatalf("state %+v, want %+v", got, want)
	}
	if b, _ := os.ReadFile(uvx + ".log"); !strings.HasPrefix(string(b), "--offline ") {
		t.Errorf("uvx ran with %q, want --offline", b)
	}
}

func TestFailedOverrideDoesNotFallBack(t *testing.T) {
	bin := toolEnv(t)
	fakeTool(t, bin, "uvx", fakeMCP(MCPVersion()))
	t.Setenv("BENCHPOD_MCP_COMMAND", fakeTool(t, bin, "broken", "exit 1"))
	_, got := startAndRead(t)
	if got.State != "failed" || got.Error == "" || got.Version != "" {
		t.Fatalf("state %+v, want failed and no version", got)
	}
}
