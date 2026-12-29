package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/embeddedci-com/benchpod-desktop/agent"
	"github.com/embeddedci-com/benchpod-desktop/chat"
	"github.com/embeddedci-com/benchpod-desktop/policy"
	"github.com/embeddedci-com/benchpod-desktop/providers"
	"github.com/embeddedci-com/benchpod-desktop/sensors"
)

// SystemPrompt is the desktop agent's own prompt. The MCP server's instructions follow it.
const SystemPrompt = `You are the BenchPod agent in the BenchPod desktop app. You help an embedded engineer test
and debug the board (the DUT) wired to their BenchPod: power it, read its UART console, capture
logic and analog signals, drive voltages, emulate sensors, flash firmware.

- The app has already connected to the pod; never ask the user for a connection.
- Start with status and wiring when you do not know the bench yet.
- Say what you are about to change on the hardware before you change it. The app asks the user
  to confirm risky calls; a declined call is not an error, ask what they want instead.
- The user can also drive the pod by hand from the bench controls beside the chat (power, console,
  captures, outputs). Read status or power_status rather than assuming the state you left.
- When a tool fails, read its error: it names the fix (a pin to release, a voltage to set).
- This app needs pod firmware 4.0 or later. When connecting fails with FirmwareTooOldError, tell
  the user to update the pod in Configuration, Pod firmware (the app runs the update); retrying will
  not help.
- Answer briefly. Quote the log lines or the measured values your conclusion rests on.
- To use a UART console: uart_open once, then for each command uart_write it and uart_read
  with an until_regex that matches the end of the reply (the console's prompt, e.g. "\n> ").
  uart_read without one returns at once with whatever has arrived, often half a line or an
  older reply.
- Flash: the target is the OpenOCD config of the user's board (the DUT), never of the pod's own
  chip. When the wiring profile has none: use what the user said, the file name or the
  conversation as evidence, and say which config you will try and why; with no evidence, ask which
  board it is. Once a flash reports success, offer to save what worked to the wiring profile. If
  the user agrees, call set_wiring with the full profile from wiring, changing only the new values,
  because set_wiring replaces the whole profile. The app keeps it on this computer; the user can
  also edit it in the Wiring tab beside the chat.`

// MCPState is the MCP server's lifecycle, as the UI shows it.
type MCPState string

const (
	MCPStopped    MCPState = "stopped"
	MCPInstalling MCPState = "installing"
	MCPStarting   MCPState = "starting"
	MCPReady      MCPState = "ready"
	MCPFailed     MCPState = "failed"
)

// InstallTimeout bounds installing uv on first start; StartTimeout bounds starting the MCP server
// (its first run downloads Python and the package). Variables for the tests.
var (
	InstallTimeout = 4 * time.Minute
	StartTimeout   = 5 * time.Minute
)

// setMCPState records a lifecycle change and when it happened. Call it with a.mu held.
func (a *App) setMCPState(s MCPState, errText string) {
	if s != a.mcpState {
		a.mcpSince = time.Now()
	}
	a.mcpState, a.mcpErr = s, errText
}

// App is the desktop backend.
type App struct {
	Version string
	store   *Store
	keys    *Keys

	// connMu serializes starting the MCP server and connecting, so two first calls do not
	// start two servers.
	connMu sync.Mutex

	mu       sync.Mutex
	tools    *agent.MCPTools
	mcpState MCPState
	mcpErr   string
	mcpSince time.Time // when mcpState last changed
	// The embeddedci-mcp in tools: the version it reports, and where it came from.
	mcpVersion string
	mcpSource  mcpSource
	mcpLog     *ringLog
	pod        podState
	session    *chat.Session
	// conversations: the chat history (conversations.go).
	conversations conversationStore
	actions       *os.File
	console       consoleLog
	buses         busSessions // the open I2C, UART and CAN sessions (bussessions.go)
	waveforms     waveformStore
	// sequences: the bus console's saved sequences (sequences.go); accountClient, when set, is the
	// HTTP client for embeddedci.com (tests).
	sequences     sequenceStore
	accountClient *http.Client
	updater       podUpdater
	// output follows the routed DAC output for the policy's control-loop check.
	output policy.Output

	sensorDefs sensorStore      // the user's sensor definitions and stimuli
	sensorLib  *sensors.Service // the public sensor library
	saveDir    string           // where /api/files/save writes ("" = the Downloads folder)
}

type podState struct {
	Connected  bool            `json:"connected"`
	Connection string          `json:"connection,omitempty"`
	Error      string          `json:"error,omitempty"`
	Status     json.RawMessage `json:"status,omitempty"`
	// Compat: why the app cannot drive the pod it reached (firmware_too_old: the pod runs
	// firmware 3.x and the page offers the update; app_too_old; not_paired: this computer is not
	// paired with the pod, and the page offers to pair it), with the firmware it runs.
	Compat   podCompat `json:"compat,omitempty"`
	Firmware string    `json:"firmware,omitempty"`
}

// NewApp opens the data folder and the saved conversation.
func NewApp(dataDir, version string, envFiles ...string) (*App, error) {
	store, err := NewStore(dataDir)
	if err != nil {
		return nil, err
	}
	actions, err := os.OpenFile(filepath.Join(dataDir, "actions.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	a := &App{Version: version, store: store, keys: NewKeys(envFiles...), mcpState: MCPStopped, mcpLog: newRingLog(200), actions: actions}
	a.waveforms.dir = filepath.Join(dataDir, "waveforms")
	a.sensorDefs.dir = filepath.Join(dataDir, "sensors")
	if a.sensorLib, err = sensors.New(sensors.Config{Offline: func() bool { return a.offline(a.store.Load()) }}); err != nil {
		return nil, err
	}
	a.conversations.dir = filepath.Join(dataDir, "conversations")
	history := a.migrateConversation()
	a.session = chat.NewSession(a.buildAgent(), history)
	a.session.OnRun = func(added []agent.Message, u agent.Usage, err error) { a.saveConversation(len(added)) }
	return a, nil
}

// modelKey is the provider's key for st's endpoint. A hosted provider's key (OpenRouter, Anthropic,
// OpenAI) goes only to that provider's own host over https: pointing the preset's base URL at
// another server (a test endpoint, a typo, plain http) must not hand it the key. The key of a
// custom or local endpoint is the user's for that endpoint.
func (a *App) modelKey(st Settings) string {
	key, _ := a.keys.Get(st.Provider)
	if key == "" {
		return ""
	}
	p, ok := providers.Get(st.Provider)
	if !ok || p.Local || p.BaseURL == "" {
		return key
	}
	want, err1 := url.Parse(p.BaseURL)
	got, err2 := url.Parse(strings.TrimSpace(st.BaseURL))
	if err1 != nil || err2 != nil || got.Scheme != "https" || !strings.EqualFold(got.Hostname(), want.Hostname()) {
		return ""
	}
	return key
}

// buildAgent assembles the agent from the current settings.
func (a *App) buildAgent() *agent.Agent {
	st := a.store.Load()
	key := a.modelKey(st)
	model := &agent.OpenAICompatible{BaseURL: st.BaseURL, APIKey: key, Model: st.Model}
	if st.Provider == "openrouter" {
		model.Headers = map[string]string{"HTTP-Referer": "https://github.com/embeddedci-com/benchpod-desktop", "X-Title": "BenchPod Desktop"}
	}
	system := SystemPrompt
	if n := strings.TrimSpace(st.DUTNotes); n != "" {
		system += "\n\n# About this bench (from the user)\n\n" + n
	}
	var m agent.Model = model
	if a.offline(st) {
		if err := a.offlineModelErr(st); err != nil {
			m = refusedModel{err}
		}
	}
	return &agent.Agent{Model: m, Tools: &podTools{app: a}, Policy: a.policy(st), System: system}
}

// policy is the safety policy for the settings st: the agent's and the bench controls' alike.
func (a *App) policy(st Settings) agent.Policy {
	pol := policy.Desktop(st.Limits, st.ConfirmRisky, &a.output)
	if a.offline(st) {
		pol = policy.Offline(pol)
	}
	return pol
}

// offline says whether offline mode is on: the setting, or BENCHPOD_OFFLINE in the environment
// or the data folder's .env (for a managed install the user cannot switch back).
func (a *App) offline(st Settings) bool { return st.Offline || a.offlineForced() }

func (a *App) offlineForced() bool {
	switch strings.ToLower(strings.TrimSpace(a.keys.Env["BENCHPOD_OFFLINE"])) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// offlineModelErr refuses a hosted model provider in offline mode.
func (a *App) offlineModelErr(st Settings) error {
	if p, ok := providers.Get(st.Provider); (ok && p.NeedKey) || providers.IsCloud(st.BaseURL) {
		return errors.New("offline mode: hosted model providers are turned off; pick a model on this computer or a server on your network")
	}
	return nil
}

func offlineConnErr(conn string) error {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(conn)), "embeddedci:") {
		return errors.New("offline mode: pods on embeddedci.com are turned off; connect over your network or USB")
	}
	return nil
}

// refusedModel answers every call with err (a model offline mode does not allow).
type refusedModel struct{ err error }

func (r refusedModel) Chat(context.Context, agent.ChatRequest, func(string)) (agent.Message, agent.Usage, error) {
	return agent.Message{}, agent.Usage{}, r.err
}

// Close stops the MCP server.
func (a *App) Close() {
	a.mu.Lock()
	t := a.tools
	a.tools = nil
	a.mu.Unlock()
	closeMCP(context.Background(), t)
	_ = a.actions.Close()
}

// closeMCP stops an MCP server, first letting it release the pod's lease: closing it alone leaves
// the lease held until its TTL (2 min), so the next server's connect, or the CLI the app runs
// next (pairing, firmware update), waits on it and fails with "busy". Every path that drops the
// server goes through here.
func closeMCP(ctx context.Context, t *agent.MCPTools) {
	if t == nil {
		return
	}
	if t.Alive() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, _ = t.Call(dctx, "disconnect", map[string]any{})
		cancel()
	}
	_ = t.Close()
}

// startMCP (re)starts the MCP server with the current settings.
func (a *App) startMCP(ctx context.Context) (*agent.MCPTools, error) {
	a.console.reset()
	a.buses.reset()
	a.mu.Lock()
	old := a.tools
	a.tools = nil
	a.pod = podState{}
	a.setMCPState(MCPStarting, "")
	a.mu.Unlock()
	closeMCP(ctx, old)
	fail := func(err error) (*agent.MCPTools, error) {
		a.mu.Lock()
		a.setMCPState(MCPFailed, err.Error())
		a.mu.Unlock()
		return nil, err
	}
	st := a.store.Load()
	offline := a.offline(st)
	if offline {
		if err := offlineConnErr(st.Connection); err != nil {
			return fail(err)
		}
	}
	launches, err := mcpLaunches(ctx, a.keys.Env, a.store.Dir(), false, offline, a.mcpLog.Printf)
	if errors.Is(err, errNoUV) {
		a.mu.Lock()
		a.setMCPState(MCPInstalling, "")
		a.mu.Unlock()
		// The install outlives the request that started it (a page reload must not leave it half
		// done) but never runs for ever: the badge then says it failed instead of "installing".
		ictx, icancel := context.WithTimeout(context.WithoutCancel(ctx), InstallTimeout)
		launches, err = mcpLaunches(ictx, a.keys.Env, a.store.Dir(), true, offline, a.mcpLog.Printf)
		timedOut := ictx.Err() == context.DeadlineExceeded
		icancel()
		if err != nil {
			if timedOut {
				err = fmt.Errorf("installing the BenchPod tools took longer than %s: check the internet connection and retry (%v)", InstallTimeout, err)
			}
			return fail(err)
		}
		a.mu.Lock()
		a.setMCPState(MCPStarting, "")
		a.mu.Unlock()
	} else if err != nil {
		return fail(err)
	}
	// No --la-voltage: the board's I/O voltage comes from the pod's wiring profile (la_mv), which the
	// MCP server's connect and the pod itself (firmware 3.10.10+) apply. settings.la_voltage from an
	// older app is ignored.
	cmdEnv := os.Environ()
	if p, ok := a.wiringEnv(); ok {
		cmdEnv = append(cmdEnv, "BENCHPOD_WIRING="+p)
	}
	if offline {
		// No embeddedci.com: no API key, and a config folder without the `benchpod login`
		// session, so the server never fetches a wiring profile or a build. uv uses its cache only.
		cfg := filepath.Join(a.store.Dir(), "offline-config")
		_ = os.MkdirAll(cfg, 0o700)
		var env []string
		for _, kv := range cmdEnv {
			k, _, _ := strings.Cut(kv, "=")
			if k != "BENCHPOD_API_KEY" && k != "XDG_CONFIG_HOME" && k != "UV_OFFLINE" {
				env = append(env, kv)
			}
		}
		cmdEnv = append(env, "XDG_CONFIG_HOME="+cfg, "UV_OFFLINE=1")
	} else if key, _ := a.keys.Get("embeddedci"); key != "" {
		cmdEnv = append(cmdEnv, "BENCHPOD_API_KEY="+key) // cloud pods
	} else if v := a.keys.Env["BENCHPOD_API_KEY"]; v != "" {
		cmdEnv = append(cmdEnv, "BENCHPOD_API_KEY="+v)
	}
	var firstErr error
	for i, l := range launches {
		args := l.args
		if st.Connection != "" {
			args = append(append([]string{}, args...), "--connection", mcpConnection(st.Connection))
		}
		t, err := a.launchMCP(ctx, l.name, args, cmdEnv)
		if err != nil {
			a.mcpLog.Printf("%v", err)
			if firstErr == nil {
				firstErr = err // the preferred one's: a fallback's error would hide the cause
			}
			if ctx.Err() != nil {
				break
			}
			if i+1 < len(launches) {
				a.mcpLog.Printf("trying the installed %s instead", launches[i+1].name)
			}
			continue
		}
		version := t.ServerVersion()
		a.mcpLog.Printf("running embeddedci-mcp %s (%s; this app is tested with %s)", version, l.source, MCPVersion())
		a.mu.Lock()
		a.tools, a.mcpVersion, a.mcpSource = t, version, l.source
		a.setMCPState(MCPReady, "")
		a.mu.Unlock()
		return t, nil
	}
	return fail(firstErr)
}

// launchMCP starts one MCP server command and opens a session with it.
func (a *App) launchMCP(ctx context.Context, name string, args, env []string) (*agent.MCPTools, error) {
	cmd := exec.Command(name, args...)
	cmd.Stderr = a.mcpLog
	cmd.Env = env
	a.mcpLog.Printf("starting %s %s", name, strings.Join(args, " "))
	// The first uvx run downloads Python and the package: give it time.
	sctx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	t, err := agent.StartMCP(sctx, cmd, "benchpod-desktop", a.Version)
	if err != nil && sctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("the BenchPod tools did not start within %s (the first start downloads them): retry (%v)", StartTimeout, err)
	}
	return t, err
}

// connectPod makes sure the MCP server runs and is connected to the pod.
func (a *App) connectPod(ctx context.Context, restart bool) (*agent.MCPTools, error) {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	a.mu.Lock()
	t, connected := a.tools, a.pod.Connected
	a.mu.Unlock()
	if t != nil && connected && !restart {
		return t, nil
	}
	if t == nil || restart {
		var err error
		if t, err = a.startMCP(ctx); err != nil {
			return nil, err
		}
	}
	res, err := t.Call(ctx, "connect", map[string]any{})
	a.output.Reset()
	a.buses.reset()
	ps := podState{Connection: a.store.Load().Connection}
	switch {
	case err != nil:
		ps.Error = err.Error()
	case res.IsError:
		ps.Error = res.Text
		ps.Compat, ps.Firmware = mcpCompat(res.Text)
	default:
		ps.Connected = true
		ps.Status = res.Structured
	}
	a.mu.Lock()
	a.pod = ps
	a.mu.Unlock()
	if !ps.Connected {
		return t, errors.New("could not connect to the BenchPod: " + ps.Error)
	}
	return t, nil
}

// podTools is the agent's view of the MCP server: it connects on first use and writes every
// call to the local action log.
type podTools struct{ app *App }

// List needs the MCP server, not the pod: the page lists the tools before anything is
// connected, and a pod that is not reachable is the first tool call's error to report.
func (p *podTools) List(ctx context.Context) ([]agent.ToolDef, error) {
	t, err := p.app.mcp(ctx)
	if err != nil {
		return nil, err
	}
	return t.List(ctx)
}

// mcp returns the running MCP server, starting it (without connecting) when there is none.
func (a *App) mcp(ctx context.Context) (*agent.MCPTools, error) {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	a.mu.Lock()
	t := a.tools
	a.mu.Unlock()
	if t != nil {
		return t, nil
	}
	return a.startMCP(ctx)
}

func (p *podTools) Call(ctx context.Context, name string, args map[string]any) (agent.ToolResult, error) {
	t, err := p.app.connectPod(ctx, false)
	if err != nil {
		return agent.ToolResult{Text: err.Error(), IsError: true}, nil
	}
	p.app.prepareCall(name, args)
	t0 := time.Now()
	res, err := t.Call(ctx, name, args)
	p.app.logAction("agent", name, args, res, err, time.Since(t0))
	p.app.afterCall("agent", name, args, res, err)
	return res, err
}

// prepareCall adjusts a call for this app before it runs, the agent's and the bench controls'
// alike. set_wiring keeps the profile on this computer (afterCall); offline, it never also tries
// to store it on embeddedci.com.
func (a *App) prepareCall(name string, args map[string]any) {
	if name == "set_wiring" && a.offline(a.store.Load()) {
		delete(args, "save")
	}
}

// afterCall follows up on a call that ran: the console log, and the wiring profile to keep.
func (a *App) afterCall(source, name string, args map[string]any, res agent.ToolResult, err error) {
	a.console.record(source, name, args, res, err)
	a.output.Observe(name, args, err == nil && !res.IsError)
	a.buses.observe(name, res.Structured, err == nil && !res.IsError)
	if name == "set_wiring" && err == nil && !res.IsError {
		a.saveWiring(res.Structured)
	}
}

func (p *podTools) Instructions() string {
	p.app.mu.Lock()
	t := p.app.tools
	p.app.mu.Unlock()
	if t == nil {
		return ""
	}
	return t.Instructions()
}

func (p *podTools) Close() error { return nil }

// logAction writes one tool call to actions.jsonl. source is who made it: the agent, or the
// user from the bench controls ("manual").
func (a *App) logAction(source, name string, args map[string]any, res agent.ToolResult, err error, d time.Duration) {
	entry := map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "source": source, "tool": name, "args": logArgs(args), "ms": d.Milliseconds(), "is_error": res.IsError}
	if err != nil {
		entry["error"] = err.Error()
	} else {
		entry["result"] = truncate(res.Text, 2000)
	}
	b, _ := json.Marshal(entry)
	a.mu.Lock()
	defer a.mu.Unlock()
	_, _ = a.actions.Write(append(b, '\n'))
}

// logArgs shortens a long list argument (a replay's samples) for the action log.
func logArgs(args map[string]any) map[string]any {
	var out map[string]any
	for k, v := range args {
		if l, ok := v.([]any); ok && len(l) > 32 {
			if out == nil {
				out = make(map[string]any, len(args))
				for k2, v2 := range args {
					out[k2] = v2
				}
			}
			out[k] = fmt.Sprintf("[%d values]", len(l))
		}
	}
	if out == nil {
		return args
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---- HTTP API ----

// Handler serves /api/*.
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", a.serveState)
	mux.HandleFunc("PUT /api/settings", a.serveSettings)
	mux.HandleFunc("PUT /api/key", a.serveSetKey)
	mux.HandleFunc("DELETE /api/key", a.serveDeleteKey)
	mux.HandleFunc("GET /api/models", a.serveModels)
	mux.HandleFunc("POST /api/test-model", a.serveTestModel)
	mux.HandleFunc("POST /api/pod/connect", a.servePodConnect)
	mux.HandleFunc("POST /api/pod/find", a.servePodFind)
	mux.HandleFunc("GET /api/pod/pairing", a.servePodPairing)
	mux.HandleFunc("POST /api/pod/pair", a.servePodPair)
	mux.HandleFunc("POST /api/tool/{name}", a.serveTool)
	mux.HandleFunc("GET /api/console", a.serveConsole)
	mux.HandleFunc("GET /api/bus/sessions", a.serveBusSessions)
	mux.HandleFunc("GET /api/capture/{kind}", a.serveCapture)
	mux.HandleFunc("POST /api/pod/cli/{name}", a.servePodCLI)
	mux.HandleFunc("GET /api/pod/firmware", a.servePodFirmware)
	mux.HandleFunc("POST /api/pod/firmware/files", a.servePodFirmwareFile)
	mux.HandleFunc("DELETE /api/pod/firmware/files", a.serveClearPodFirmwareFiles)
	mux.HandleFunc("POST /api/pod/firmware/update", a.servePodFirmwareUpdate)
	mux.HandleFunc("GET /api/firmware", a.serveFirmwareList)
	mux.HandleFunc("POST /api/firmware", a.serveFirmwareUpload)
	mux.HandleFunc("GET /api/conversations", a.serveConversations)
	mux.HandleFunc("POST /api/conversations/{id}/open", a.serveOpenConversation)
	mux.HandleFunc("PATCH /api/conversations/{id}", a.serveRenameConversation)
	mux.HandleFunc("DELETE /api/conversations/{id}", a.serveDeleteConversation)
	mux.HandleFunc("GET /api/waveforms", a.serveWaveforms)
	mux.HandleFunc("POST /api/waveforms", a.serveCreateWaveform)
	mux.HandleFunc("POST /api/waveforms/from-capture", a.serveWaveformFromCapture)
	mux.HandleFunc("GET /api/waveforms/{id}", a.serveWaveform)
	mux.HandleFunc("PATCH /api/waveforms/{id}", a.serveRenameWaveform)
	mux.HandleFunc("DELETE /api/waveforms/{id}", a.serveDeleteWaveform)
	mux.HandleFunc("POST /api/console/clear", func(w http.ResponseWriter, r *http.Request) {
		a.console.clear()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/mcp/log", func(w http.ResponseWriter, r *http.Request) {
		chat.WriteJSON(w, http.StatusOK, map[string]any{"lines": a.mcpLog.Lines()})
	})
	a.mountSensors(mux)
	a.mountSequences(mux)
	a.session.Mount(mux, "/api/chat")
	return mux
}

func (a *App) serveState(w http.ResponseWriter, r *http.Request) {
	st := a.store.Load()
	_, src := a.keys.Get(st.Provider)
	a.mu.Lock()
	mcp := map[string]any{"state": a.mcpState, "error": a.mcpErr, "tested_version": MCPVersion()}
	if a.tools != nil {
		mcp["version"], mcp["source"] = a.mcpVersion, a.mcpSource
	}
	if !a.mcpSince.IsZero() {
		mcp["since"] = a.mcpSince.UTC().Format(time.RFC3339)
	}
	pod := a.pod
	a.mu.Unlock()
	chat.WriteJSON(w, http.StatusOK, map[string]any{
		"version":        a.Version,
		"settings":       st,
		"key_source":     src,
		"presets":        providers.Presets,
		"recommended":    providers.Recommended,
		"model_warning":  providers.SmallModelWarning(st.Model),
		"mcp":            mcp,
		"pod":            pod,
		"data_dir":       a.store.Dir(),
		"offline":        a.offline(st),
		"offline_forced": a.offlineForced(),
	})
}

func (a *App) serveSettings(w http.ResponseWriter, r *http.Request) {
	old := a.store.Load()
	st := old
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&st); err != nil {
		http.Error(w, "bad settings: "+err.Error(), http.StatusBadRequest)
		return
	}
	if st.LAVoltage != 0 && st.LAVoltage != 1.8 && st.LAVoltage != 3.3 {
		http.Error(w, "la_voltage is 1.8 or 3.3", http.StatusBadRequest)
		return
	}
	if a.offline(st) {
		err := a.offlineModelErr(st)
		if err == nil {
			err = offlineConnErr(st.Connection)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if err := a.store.Save(st); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.session.SetAgent(a.buildAgent())
	if st.Connection != old.Connection || st.LAVoltage != old.LAVoltage || st.Offline != old.Offline {
		// The MCP server takes the connection on its command line: restart it on next use.
		a.console.reset()
		a.mu.Lock()
		t := a.tools
		a.tools, a.pod, a.mcpState = nil, podState{}, MCPStopped
		a.mu.Unlock()
		closeMCP(r.Context(), t)
	}
	a.serveState(w, r)
}

func (a *App) serveSetKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Key      string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil || body.Provider == "" {
		http.Error(w, `send {"provider": "...", "key": "..."}`, http.StatusBadRequest)
		return
	}
	if err := a.keys.Set(body.Provider, body.Key); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.session.SetAgent(a.buildAgent())
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) serveDeleteKey(w http.ResponseWriter, r *http.Request) {
	if err := a.keys.Delete(r.URL.Query().Get("provider")); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.session.SetAgent(a.buildAgent())
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) serveModels(w http.ResponseWriter, r *http.Request) {
	st := a.store.Load()
	if a.offline(st) {
		if err := a.offlineModelErr(st); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	key := a.modelKey(st)
	models, err := providers.List(r.Context(), st.BaseURL, key)
	if err != nil {
		http.Error(w, "could not list models: "+err.Error(), http.StatusBadGateway)
		return
	}
	chat.WriteJSON(w, http.StatusOK, map[string]any{"models": models})
}

// serveTestModel checks that the model answers and calls a tool, without the pod.
func (a *App) serveTestModel(w http.ResponseWriter, r *http.Request) {
	st := a.store.Load()
	if a.offline(st) {
		if err := a.offlineModelErr(st); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	key := a.modelKey(st)
	m := &agent.OpenAICompatible{BaseURL: st.BaseURL, APIKey: key, Model: st.Model}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	t0 := time.Now()
	msg, usage, err := m.Chat(ctx, agent.ChatRequest{
		Messages: []agent.Message{
			{Role: agent.RoleSystem, Content: "You are testing tool calling. Call the tool you are given; do not answer in text."},
			{Role: agent.RoleUser, Content: "Read the pod's LA voltage on channel LA3."},
		},
		Tools: []agent.ToolDef{{Name: "read_la_voltage", Description: "Read the voltage of one LA channel.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"channel":{"type":"integer","minimum":1,"maximum":14}},"required":["channel"]}`)}},
		MaxTokens: 200,
	}, nil)
	res := map[string]any{"ms": time.Since(t0).Milliseconds(), "usage": usage}
	switch {
	case err != nil:
		res["ok"], res["message"] = false, err.Error()
	case len(msg.ToolCalls) == 0:
		res["ok"], res["message"] = false, "the model answered but did not call the tool: it may not support tool calling"
	default:
		var args struct {
			Channel int `json:"channel"`
		}
		_ = json.Unmarshal([]byte(msg.ToolCalls[0].Arguments), &args)
		if msg.ToolCalls[0].Name != "read_la_voltage" || args.Channel != 3 {
			res["ok"], res["message"] = false, fmt.Sprintf("the model called %s(%s): wrong tool or arguments", msg.ToolCalls[0].Name, msg.ToolCalls[0].Arguments)
		} else {
			res["ok"], res["message"] = true, "the model calls tools correctly"
		}
	}
	chat.WriteJSON(w, http.StatusOK, res)
}

func (a *App) servePodConnect(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Minute)
	defer cancel()
	_, err := a.connectPod(ctx, true)
	a.mu.Lock()
	pod := a.pod
	a.mu.Unlock()
	if err != nil && pod.Error == "" {
		pod.Error = err.Error()
	}
	chat.WriteJSON(w, http.StatusOK, pod)
}

// ringLog keeps the MCP server's last stderr lines for the UI.
type ringLog struct {
	mu    sync.Mutex
	lines []string
	max   int
	part  string
}

func newRingLog(max int) *ringLog { return &ringLog{max: max} }

func (l *ringLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.part + string(p)
	parts := strings.Split(s, "\n")
	l.part = parts[len(parts)-1]
	for _, line := range parts[:len(parts)-1] {
		l.add(line)
	}
	return len(p), nil
}

func (l *ringLog) add(line string) {
	l.lines = append(l.lines, line)
	if len(l.lines) > l.max {
		l.lines = l.lines[len(l.lines)-l.max:]
	}
}

func (l *ringLog) Printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.add("benchpod-desktop: " + fmt.Sprintf(format, args...))
}

func (l *ringLog) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

var _ io.Writer = (*ringLog)(nil)
