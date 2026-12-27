// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MantineProvider } from '@mantine/core'
import { installPairing } from './pairing'
import { PairGate } from './PairGate'

const CODE = 'A0B1-C2D3-E4F5'
let accepted = CODE
const nativeFetch = window.fetch
/** benchpod-local: refuses /api without the code, and records the code each request carried. */
let sent: { url: string; code: string | null }[] = []

beforeEach(() => {
  accepted = CODE
  sent = []
  sessionStorage.clear()
  history.replaceState(null, '', '/')
  window.matchMedia ??= ((q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  window.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const code = new Headers(init?.headers).get('X-BenchPod-Pairing')
    sent.push({ url: String(input), code })
    if (code === accepted) return new Response('{}')
    return new Response('not paired', { status: 401, headers: { 'X-BenchPod-Pairing': 'required' } })
  }) as typeof window.fetch
})
afterEach(() => {
  cleanup()
  window.fetch = nativeFetch
})

const show = () =>
  render(
    <MantineProvider>
      <PairGate>
        <p>the app</p>
      </PairGate>
    </MantineProvider>,
  )

describe('pairing', () => {
  it('takes the code from the desktop app out of the address and opens the app', async () => {
    history.replaceState(null, '', `/?x=1#pair=${CODE}`)
    installPairing()
    expect(location.href).not.toContain('pair')
    expect(location.search).toBe('?x=1')
    show()
    await screen.findByText('the app')
    expect(sent).toEqual([{ url: '/api/state', code: CODE }])
  })

  it('asks for the code in a browser, and keeps it over a reload of the tab', async () => {
    installPairing()
    show()
    const input = await screen.findByLabelText('Pairing code')
    expect(screen.queryByText('the app')).toBeNull()

    fireEvent.change(input, { target: { value: 'WRÖNG …' } })
    fireEvent.click(screen.getByRole('button', { name: 'Pair' }))
    await screen.findByText(/not the code/)

    fireEvent.change(input, { target: { value: ` ${CODE} ` } })
    fireEvent.click(screen.getByRole('button', { name: 'Pair' }))
    await screen.findByText('the app')

    cleanup()
    installPairing()
    show()
    await screen.findByText('the app')
  })

  it('asks again when benchpod-local was restarted', async () => {
    history.replaceState(null, '', `/#pair=${CODE}`)
    installPairing()
    show()
    await screen.findByText('the app')
    accepted = 'another'
    await fetch('/api/console')
    await waitFor(() => expect(screen.getByLabelText('Pairing code')).toBeTruthy())
  })

  it('sends the code to this server only, and keeps the caller’s headers', async () => {
    history.replaceState(null, '', `/#pair=${CODE}`)
    installPairing()
    await fetch('/api/tool/x', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })
    await fetch('https://example.com/api/state')
    await fetch(`http://${location.hostname}:9/api/state`)
    await fetch('/assets/sensor_def.wasm')
    expect(sent.map((s) => s.code)).toEqual([CODE, null, null, null])
  })
})
