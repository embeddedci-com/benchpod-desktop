// The page's side of cmd/benchpod-local/pairing.go: every /api request carries the pairing code of
// the running benchpod-local. The desktop app puts it in the URL fragment; in a browser the user
// types it (PairGate). It stays in this tab.

const HEADER = 'X-BenchPod-Pairing'
const STORED = 'benchpod-pairing'

let code = ''
let onRequired: () => void = () => {}

export function setPairingCode(c: string) {
  code = c.replace(/[^0-9A-Za-z-]/g, '') // a header takes no other text
  try {
    sessionStorage.setItem(STORED, code)
  } catch {
    // No storage: the code lasts until a reload.
  }
}

/** Called when benchpod-local refuses the code (none yet, or it was restarted). */
export function onPairingRequired(fn: () => void) {
  onRequired = fn
}

/** Takes the code from the URL fragment (and out of the address), else from this tab's storage. */
function loadCode() {
  const m = /^#pair=([0-9A-Za-z-]+)$/.exec(location.hash)
  if (m) {
    setPairingCode(m[1])
    history.replaceState(null, '', location.pathname + location.search)
    return
  }
  try {
    code = sessionStorage.getItem(STORED) ?? ''
  } catch {
    code = ''
  }
}

/**
 * Adds the code to this page's own /api requests, for every caller: api.ts and benchpod-ui's views,
 * which call fetch themselves. Call it once, before the first request.
 */
export function installPairing() {
  loadCode()
  const send = window.fetch.bind(window)
  window.fetch = async (input, init) => {
    const req = input instanceof Request ? input : undefined
    const url = new URL(req ? req.url : String(input), location.href)
    if (url.origin !== location.origin || !url.pathname.startsWith('/api/')) return send(input, init)
    const headers = new Headers(init?.headers ?? req?.headers)
    if (code) headers.set(HEADER, code)
    const r = await send(input, { ...init, headers })
    if (r.status === 401 && r.headers.get(HEADER) === 'required') onRequired()
    return r
  }
}
