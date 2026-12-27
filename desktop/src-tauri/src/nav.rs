//! Where the window may go: the shell's own loading page and the running sidecar, nothing else.
//! Another port on 127.0.0.1 is another program, so it is refused like any other site.

use url::{Origin, Url};

/// The loading page (../loading), which Tauri serves itself.
#[cfg(windows)]
pub const LOADING_URL: &str = "http://tauri.localhost/index.html";
#[cfg(not(windows))]
pub const LOADING_URL: &str = "tauri://localhost/index.html";

/// Whether the window may show `url`. `sidecar` is the origin of the running sidecar, None before it
/// is ready and after it exits (another program could take the port then).
pub fn allowed(url: &Url, sidecar: Option<&Origin>) -> bool {
    if url.as_str() == "about:blank" {
        return true;
    }
    let loading = Url::parse(LOADING_URL).unwrap();
    if url.scheme() == loading.scheme() && url.host_str() == loading.host_str() && url.port() == loading.port() {
        return true;
    }
    // A blob: URL has the origin of the page that made it.
    sidecar.is_some_and(|o| o.is_tuple() && url.origin() == *o)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ok(url: &str, sidecar: Option<&str>) -> bool {
        let origin = sidecar.map(|s| Url::parse(s).unwrap().origin());
        allowed(&Url::parse(url).unwrap(), origin.as_ref())
    }

    #[test]
    fn only_the_sidecar_and_the_loading_page() {
        let sidecar = Some("http://127.0.0.1:7466/#pair=X");
        for url in [
            LOADING_URL,
            "about:blank",
            "http://127.0.0.1:7466/",
            "http://127.0.0.1:7466/settings?x=1#pair=X",
            "blob:http://127.0.0.1:7466/0d1c",
        ] {
            assert!(ok(url, sidecar), "{url} refused");
        }
        for url in [
            "http://127.0.0.1:7467/",
            "http://127.0.0.1/",
            "https://127.0.0.1:7466/",
            "http://localhost:7466/",
            "http://[::1]:7466/",
            "http://127.0.0.1:7466@evil.example/",
            "https://www.embeddedci.com/",
            "blob:http://127.0.0.1:9999/0d1c",
            "data:text/html,x",
            "file:///etc/passwd",
        ] {
            assert!(!ok(url, sidecar), "{url} allowed");
        }
    }

    #[test]
    fn no_local_server_while_the_sidecar_is_not_running() {
        assert!(ok(LOADING_URL, None));
        assert!(!ok("http://127.0.0.1:7466/", None));
    }
}
