package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestAPINeedsThePairingCode(t *testing.T) {
	const code = "A0B1-C2D3-E4F5"
	reached := false
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
	web := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("page")) })
	h := newHandler(code, api, web)
	cases := []struct {
		name, method, path, sent string
		want                     int
		api                      bool
	}{
		{"no code", "GET", "/api/state", "", 401, false},
		{"no code, a write", "POST", "/api/tool/power_on", "", 401, false},
		{"another launch's code", "GET", "/api/state", "A0B1-C2D3-E4F6", 401, false},
		{"part of the code", "GET", "/api/state", "A0B1", 401, false},
		{"the code", "GET", "/api/state", code, 200, true},
		{"the code, a write", "POST", "/api/tool/power_on", code, 200, true},
		{"typed by hand", "GET", "/api/state", " aob1 c2d3 e4f5", 200, true},
		{"the page", "GET", "/", "", 200, false},
		{"an unclean path", "GET", "//api/state", "", 307, false},
		{"an escaped path", "GET", "/%61pi/state", "", 401, false},
	}
	for _, c := range cases {
		reached = false
		r := httptest.NewRequest(c.method, "http://127.0.0.1:7466"+c.path, nil)
		if c.sent != "" {
			r.Header.Set(pairingHeader, c.sent)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want || reached != c.api {
			t.Errorf("%s: %d, API reached %v; want %d, %v", c.name, w.Code, reached, c.want, c.api)
		}
		if (w.Code == 401) != (w.Header().Get(pairingHeader) == "required") {
			t.Errorf("%s: %d with %s %q", c.name, w.Code, pairingHeader, w.Header().Get(pairingHeader))
		}
	}
}

// The pairing code does not replace the checks on where a request comes from.
func TestPairedRequestsAreStillGuarded(t *testing.T) {
	h := newHandler("A0B1-C2D3-E4F5", http.NotFoundHandler(), http.NotFoundHandler())
	r := httptest.NewRequest("GET", "http://evil.example/api/state", nil)
	r.Header.Set(pairingHeader, "A0B1-C2D3-E4F5")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("a foreign Host with the code: %d, want 403", w.Code)
	}
}

func TestPairingCodeIsNewEachTime(t *testing.T) {
	a, b := newPairingCode(), newPairingCode()
	re := regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}(-[0-9A-HJKMNP-TV-Z]{4}){2}$`)
	if a == b || !re.MatchString(a) || !re.MatchString(b) {
		t.Errorf("codes %q and %q", a, b)
	}
}

func TestReadyLines(t *testing.T) {
	const url, code = "http://127.0.0.1:7466/", "A0B1-C2D3-E4F5"
	if got := readyLines(url, code, true); got != ReadyPrefix+url+"#pair="+code {
		t.Errorf("desktop: %q", got)
	}
	first, rest, _ := strings.Cut(readyLines(url, code, false), "\n")
	if first != ReadyPrefix+url || !strings.Contains(rest, code) {
		t.Errorf("standalone: %q then %q; want the bare URL, then the code", first, rest)
	}
}
