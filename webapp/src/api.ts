// The benchpod-local API (local/app.go).

export type Limits = { max_dac_volts: number; max_current_out: number }

export type Settings = {
  provider: string
  base_url: string
  model: string
  connection: string
  la_voltage?: number
  confirm_risky: boolean
  limits: Limits
  dut_notes: string
  offline?: boolean
  pod_setup_done?: boolean
  model_skipped?: boolean
}

/** What Find my pod found (POST /api/pod/find). */
export type FoundPod = {
  connected: boolean
  connection: string
  kind?: string
  version?: string
  board?: string
  ip?: string
  la_voltage: number | null
  error?: string
  tried: string[]
  /** The pod answered, but the app cannot drive it: firmware 3.x (offer the update), or newer than the app. */
  compat?: PodCompat
  /** Several pods found (on USB or the network): each connection finds that one pod alone. */
  choices?: PodChoice[]
}

/** One of several pods Find saw: benchpod-a1b2c3 with usb:benchpod-a1b2c3 or benchpod-a1b2c3.local. */
export type PodChoice = { name: string; connection: string }

/**
 * Why the app cannot drive the pod it reached: firmware_too_old (3.x, the app offers the update),
 * app_too_old, or not_paired (firmware 4.0.1+ over Ethernet or Wi-Fi: the app offers to pair this computer).
 */
export type PodCompat = 'firmware_too_old' | 'app_too_old' | 'not_paired'

/** How this computer can pair with the pod (GET /api/pod/pairing): over USB, or through embeddedci.com when signed in. */
export type PairingOptions = {
  pod_name?: string
  /** The connection to pair over the pod's USB-C cable: the app's own LAN address or name (the CLI pairs over that pod's USB link), usb:<name>, or usb. */
  usb: string
  /** The account's pods on embeddedci.com (empty when not signed in or offline). */
  cloud: { name: string; online: boolean; connection: string }[]
  /** The pod the app knows by name, when it is among them. */
  cloud_pick?: string
  offline: boolean
}

export type PairResult = { ok: boolean; text: string; pod: AppState['pod'] }

export type Preset = {
  id: string
  name: string
  base_url: string
  need_key: boolean
  local: boolean
  default_model?: string
  key_url?: string
  key_env?: string
}

export type ModelInfo = { id: string; name: string; note?: string; input_per_m?: number; output_per_m?: number }

export type AppState = {
  version: string
  settings: Settings
  key_source: '' | 'keychain' | 'env'
  presets: Preset[]
  recommended: ModelInfo[]
  model_warning: string
  /** since: when the current state began (RFC 3339), for how long an install or start has run. */
  mcp: { state: 'stopped' | 'installing' | 'starting' | 'ready' | 'failed'; error: string; since?: string
    /** The running embeddedci-mcp: the version it reports, and where it came from. Absent while none runs. */
    version?: string; source?: 'pinned' | 'installed' | 'override'
    /** The embeddedci-mcp release this app is tested with. */
    tested_version: string }
  pod: { connected: boolean; connection?: string; error?: string; status?: Record<string, unknown>; compat?: PodCompat; firmware?: string }
  data_dir: string
  offline: boolean
  offline_forced: boolean
}

async function req<T>(method: string, path: string, body?: unknown): Promise<T> {
  const r = await fetch(path, {
    method,
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (!r.ok) throw new Error((await r.text()).trim() || `HTTP ${r.status}`)
  if (r.status === 204) return undefined as T
  return (await r.json()) as T
}

export type WaveformMeta = {
  id: string
  name: string
  unit: 'V' | 'mA'
  sample_rate_hz: number
  sample_count: number
  min: number
  max: number
  created: string
}

export const api = {
  state: () => req<AppState>('GET', '/api/state'),
  saveSettings: (s: Partial<Settings>) => req<AppState>('PUT', '/api/settings', s),
  setKey: (provider: string, key: string) => req<void>('PUT', '/api/key', { provider, key }),
  deleteKey: (provider: string) => req<void>('DELETE', `/api/key?provider=${encodeURIComponent(provider)}`),
  models: () => req<{ models: ModelInfo[] }>('GET', '/api/models'),
  testModel: () => req<{ ok: boolean; message: string; ms: number }>('POST', '/api/test-model'),
  findPod: (connection: string) => req<FoundPod>('POST', '/api/pod/find', { connection }),
  connectPod: () => req<AppState['pod']>('POST', '/api/pod/connect'),
  podPairing: () => req<PairingOptions>('GET', '/api/pod/pairing'),
  pairPod: (connection: string) => req<PairResult>('POST', '/api/pod/pair', { connection }),
  mcpLog: () => req<{ lines: string[] }>('GET', '/api/mcp/log'),
  firmware: () => req<{ files: { name: string; path: string; size: number; modified: string }[] }>('GET', '/api/firmware'),
  uploadFirmware: async (file: File) => {
    const r = await fetch(`/api/firmware?name=${encodeURIComponent(file.name)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/octet-stream' },
      body: file,
    })
    if (!r.ok) throw new Error((await r.text()).trim() || `HTTP ${r.status}`)
    return (await r.json()) as { name: string; path: string; size: number; modified: string }
  },
  podFirmware: () => req<import('@bpui').PodFirmwareInfo>('GET', '/api/pod/firmware'),
  addPodFirmwareFile: async (file: File) => {
    const r = await fetch(`/api/pod/firmware/files?name=${encodeURIComponent(file.name)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/octet-stream' },
      body: file,
    })
    if (!r.ok) throw new Error((await r.text()).trim() || `HTTP ${r.status}`)
    return ((await r.json()) as { files: string[] }).files
  },
  clearPodFirmwareFiles: () => req<void>('DELETE', '/api/pod/firmware/files'),
  /** Runs the update and streams its lines (text/event-stream). */
  updatePod: async (opts: { version?: string; files?: boolean }, onLine: (l: string) => void) => {
    const r = await fetch('/api/pod/firmware/update', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ confirmed: true, ...opts }),
    })
    if (!r.ok || !r.body) return { ok: false, error: (await r.text()).trim() || `HTTP ${r.status}` }
    const { readEvents } = await import('@bpui')
    let done: { ok: boolean; error?: string } = { ok: false, error: 'the update stopped without an answer' }
    for await (const e of readEvents(r.body)) {
      const ev = e as { type: string; text?: string; ok?: boolean; error?: string }
      if (ev.type === 'line' && ev.text != null) onLine(ev.text)
      else if (ev.type === 'done') done = { ok: !!ev.ok, error: ev.error || undefined }
    }
    return done
  },
  waveforms: () => req<{ waveforms: WaveformMeta[] }>('GET', '/api/waveforms'),
  createWaveform: (w: { name: string; unit: 'V' | 'mA'; sample_rate_hz: number; samples: number[] }) => req<WaveformMeta>('POST', '/api/waveforms', w),
  waveformFromCapture: (name: string) => req<WaveformMeta>('POST', '/api/waveforms/from-capture', { name }),
  renameWaveform: (id: string, name: string) => req<WaveformMeta>('PATCH', `/api/waveforms/${encodeURIComponent(id)}`, { name }),
  deleteWaveform: (id: string) => req<void>('DELETE', `/api/waveforms/${encodeURIComponent(id)}`),
}
