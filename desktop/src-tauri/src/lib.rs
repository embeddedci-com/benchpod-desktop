//! The BenchPod desktop app.
//!
//! Deliberately thin, like the EMI Analyzer's. Everything the app does lives in
//! `benchpod-local` (cmd/benchpod-local), a Go binary bundled here as a Tauri sidecar: the agent
//! loop, the BenchPod MCP server it starts, the settings and the webapp. This shell only
//!
//!   1. starts the sidecar with the app's data folder,
//!   2. shows a loading page until the sidecar prints `BENCHPOD_LOCAL_READY <url>` (the URL holds
//!      the pairing code of this start, which the page sends with every request: the sidecar
//!      answers no other program on this computer),
//!   3. points the window at that URL, and
//!   4. asks the sidecar to stop when the app quits, so the MCP server and the pod connection
//!      are closed cleanly.
//!
//! The sidecar also exits by itself if this process dies without asking (`-lifeline`: it
//! watches its stdin).
//!
//! The page the window shows is served over http://127.0.0.1 and is given no Tauri APIs.
//! The window shows that server only (nav.rs); web links open in the system browser.

mod nav;

use std::collections::VecDeque;
use std::sync::{Arc, Condvar, Mutex};
use std::time::Duration;

use tauri::webview::NewWindowResponse;
use tauri::{Manager, RunEvent, WebviewUrl, WebviewWindowBuilder};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

const READY_PREFIX: &str = "BENCHPOD_LOCAL_READY ";
const LOG_LINES: usize = 40;

#[derive(Default)]
struct Sidecar {
    child: Mutex<Option<CommandChild>>,
    /// Set once the sidecar has exited; paired with a condvar so quitting can wait for it.
    exited: Arc<(Mutex<bool>, Condvar)>,
    /// Where it serves the app while it runs: the one server the window may show.
    origin: Arc<Mutex<Option<url::Origin>>>,
}

pub fn run() {
    let app = tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_opener::init())
        .manage(Sidecar::default())
        .setup(|app| {
            let origin = app.state::<Sidecar>().origin.clone();
            let window = WebviewWindowBuilder::new(app, "main", WebviewUrl::App("index.html".into()))
                .title("BenchPod")
                .inner_size(1200.0, 820.0)
                .min_inner_size(640.0, 480.0)
                .on_navigation(move |url| {
                    if nav::allowed(url, origin.lock().unwrap().as_ref()) {
                        return true;
                    }
                    open_external(url);
                    false
                })
                .on_new_window(|url, _features| {
                    // target="_blank" links (get a key, the docs): the system browser.
                    open_external(&url);
                    NewWindowResponse::Deny
                })
                .build()?;

            if let Err(err) = start_sidecar(app.handle(), window.clone()) {
                show_failure(&window, &format!("The local server could not be started: {err}"), "");
            }
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("error while building the BenchPod desktop app");

    app.run(|handle, event| {
        if let RunEvent::Exit = event {
            stop_sidecar(handle);
        }
    });
}

/// Hands a link to the system: only web pages and mail. A file:, smb: or another app's scheme
/// could open something on this computer, so those are dropped.
fn open_external(url: &url::Url) {
    if matches!(url.scheme(), "https" | "mailto") {
        let _ = tauri_plugin_opener::open_url(url.as_str(), None::<&str>);
    }
}

fn start_sidecar(app: &tauri::AppHandle, window: tauri::WebviewWindow) -> Result<(), Box<dyn std::error::Error>> {
    let data_dir = app.path().app_data_dir()?;
    std::fs::create_dir_all(&data_dir)?;

    let command = app.shell().sidecar("benchpod-local")?.args([
        "-open=false".to_string(),
        "-lifeline".to_string(),
        "-data-dir".to_string(),
        data_dir.to_string_lossy().into_owned(),
    ]);
    let (mut rx, child) = command.spawn()?;

    let state = app.state::<Sidecar>();
    *state.child.lock().unwrap() = Some(child);
    let exited = state.exited.clone();
    let origin = state.origin.clone();

    tauri::async_runtime::spawn(async move {
        let mut ready = false;
        let mut recent: VecDeque<String> = VecDeque::with_capacity(LOG_LINES);
        while let Some(event) = rx.recv().await {
            match event {
                CommandEvent::Stdout(line) => {
                    let line = String::from_utf8_lossy(&line).trim().to_string();
                    if let Some(u) = line.strip_prefix(READY_PREFIX) {
                        if let Ok(u) = url::Url::parse(u.trim()) {
                            if !ready {
                                ready = true;
                                *origin.lock().unwrap() = Some(u.origin());
                                let _ = window.navigate(u);
                            }
                        }
                        continue; // it holds the pairing code: keep it out of the log we show
                    }
                    remember(&mut recent, line);
                }
                CommandEvent::Stderr(line) => {
                    let line = String::from_utf8_lossy(&line).trim_end().to_string();
                    eprintln!("benchpod-local: {line}");
                    remember(&mut recent, line);
                }
                CommandEvent::Terminated(payload) => {
                    *origin.lock().unwrap() = None;
                    let (lock, cvar) = &*exited;
                    *lock.lock().unwrap() = true;
                    cvar.notify_all();
                    let log = recent.iter().cloned().collect::<Vec<_>>().join("\n");
                    let msg = format!(
                        "The local server stopped (exit code {}).",
                        payload.code.map(|c| c.to_string()).unwrap_or_else(|| "unknown".into())
                    );
                    if ready {
                        let _ = window.navigate(nav::LOADING_URL.parse().unwrap());
                        std::thread::sleep(Duration::from_millis(500));
                    }
                    show_failure(&window, &msg, &log);
                    break;
                }
                _ => {}
            }
        }
    });
    Ok(())
}

fn remember(recent: &mut VecDeque<String>, line: String) {
    if line.is_empty() {
        return;
    }
    if recent.len() == LOG_LINES {
        recent.pop_front();
    }
    recent.push_back(line);
}

fn show_failure(window: &tauri::WebviewWindow, message: &str, log: &str) {
    let js = format!(
        "window.bpdFailed && window.bpdFailed({}, {})",
        js_string(message),
        js_string(log)
    );
    let _ = window.eval(js);
}

fn js_string(s: &str) -> String {
    let mut out = String::with_capacity(s.len() + 2);
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => {}
            '<' => out.push_str("\\u003c"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

/// Ask the sidecar to shut down (it stops the MCP server on the way) and give it a few
/// seconds before killing it.
fn stop_sidecar(app: &tauri::AppHandle) {
    let state = app.state::<Sidecar>();
    let Some(mut child) = state.child.lock().unwrap().take() else {
        return;
    };
    let _ = child.write(b"quit\n");

    let (lock, cvar) = &*state.exited;
    let guard = lock.lock().unwrap();
    let (guard, timeout) = cvar
        .wait_timeout_while(guard, Duration::from_secs(10), |exited| !*exited)
        .unwrap();
    drop(guard);
    if timeout.timed_out() {
        let _ = child.kill();
    }
}
