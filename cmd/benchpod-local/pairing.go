package main

import (
	"crypto/rand"
	"crypto/subtle"
	"net/http"
	"strings"
)

// Loopback keeps the network out and guard.go keeps other web pages out, but any program or user
// on this computer can still reach the port. So every /api request carries a pairing code, new at
// each start and never written to disk:
//
//   - The desktop app reads it from the ready line, on the pipe only it holds (-lifeline), and
//     hands it to its window in the URL fragment, which a browser never sends.
//   - A browser asks the user to type it: it is printed in the terminal benchpod-local runs in. It
//     is not in the URL we open, because other users can read a command line.
//
// The page keeps it in its tab (sessionStorage) and sends it in this header. Not a cookie: those go
// to every port on 127.0.0.1.
const pairingHeader = "X-BenchPod-Pairing"

// pairingAlphabet has 32 symbols, without I, L, O and U, which read like others.
const pairingAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// newPairingCode is 60 random bits, short enough to type: XXXX-XXXX-XXXX.
func newPairingCode() string {
	var b [12]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	var s strings.Builder
	for i, c := range b {
		if i > 0 && i%4 == 0 {
			s.WriteByte('-')
		}
		s.WriteByte(pairingAlphabet[c%32])
	}
	return s.String()
}

// normalizeCode forgives how a code is typed: case, dashes, spaces, and the letters it never uses.
func normalizeCode(s string) string {
	return strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(s))
}

// paired serves next only to requests that carry the code.
func paired(code string, next http.Handler) http.Handler {
	want := []byte(normalizeCode(code))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(normalizeCode(r.Header.Get(pairingHeader)))
		if subtle.ConstantTimeCompare(got, want) != 1 {
			w.Header().Set(pairingHeader, "required")
			http.Error(w, "not paired: send the pairing code benchpod-local printed in the "+pairingHeader+" header", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// newHandler is the whole server: the page for anyone on this computer (it holds no data), the API
// for the paired one.
func newHandler(code string, api, web http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/api/", paired(code, api))
	mux.Handle("/", web)
	return guard(mux)
}

// readyLines is what is printed once the server runs: the URL for the program that started it,
// with the code when that is the desktop app, else the code for the user to type.
func readyLines(url, code string, desktop bool) string {
	if desktop {
		return ReadyPrefix + url + "#pair=" + code
	}
	return ReadyPrefix + url + "\nPairing code: " + code + " (the page asks for it)"
}
