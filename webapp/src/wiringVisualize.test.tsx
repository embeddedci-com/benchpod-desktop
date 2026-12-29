// @vitest-environment jsdom
import { afterEach, beforeAll, describe, expect, it } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MantineProvider } from '@mantine/core'
import type { BenchCall } from '@bpui'
import { WiringTab } from './WiringTab'

beforeAll(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as never
  window.matchMedia ??= ((q: string) => ({ matches: false, media: q, onchange: null, addListener() {}, removeListener() {}, addEventListener() {}, removeEventListener() {}, dispatchEvent: () => false })) as never
  Element.prototype.scrollIntoView ??= () => {}
})
afterEach(cleanup)

const result = (data: unknown) => ({ text: JSON.stringify(data), structured: data }) as never

describe('WiringTab Visualize', () => {
  it('draws the profile on the header the MCP reports', async () => {
    const call: BenchCall = async (tool) =>
      tool === 'wiring'
        ? result({
            source: 'pod',
            profile: { version: 2, uart_rx: 3, uart_tx: 4 },
            la_voltage: 3.3,
            profile_name: 'k66',
            default_profile: 'k66',
            profiles: [{ name: 'k66', rev: 1 }],
            board_header: 'front',
          })
        : result({})
    render(
      <MantineProvider>
        <WiringTab call={call} refreshKey={0} />
      </MantineProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Visualize' }))
    expect((await screen.findByTestId('board-view-svg')).innerHTML).toContain('Facing the front')
    expect(screen.getByText('board TX')).toBeTruthy()
    expect(screen.queryByText('Pin headers (2x11, up to v3-r2)')).toBeNull()
  })
})

describe('WiringTab on a pod with no profile (a new v4)', () => {
  it('fills in the suggested wiring; saving it also makes it active', async () => {
    const calls: [string, Record<string, unknown>][] = []
    let profiles: { name: string; rev: number }[] = []
    let profile: Record<string, unknown> = { version: 2 }
    const call: BenchCall = async (tool, args = {}) => {
      if (tool === 'status') return result({ firmware: { hw: ['vref_out', 'supply_3v3_1v8'] } })
      if (tool !== 'wiring') calls.push([tool, args])
      if (tool === 'save_wiring') {
        profiles = [{ name: 'default', rev: 1 }]
        profile = args.profile as Record<string, unknown>
      }
      return result({ source: 'pod', profile, la_voltage: null, profile_name: '', default_profile: null, profiles })
    }
    render(
      <MantineProvider>
        <WiringTab call={call} refreshKey={0} />
      </MantineProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Use the suggested wiring' }))
    expect(calls).toEqual([]) // nothing reaches the pod before Save
    expect(screen.getByText(/Pull resistor \(10k\)/)).toBeTruthy() // a v4's, not the v3 4.7k pull-up
    fireEvent.click(await screen.findByRole('button', { name: 'Save to the pod' }))
    await waitFor(() => expect(calls.map((c) => c[0])).toEqual(['save_wiring', 'set_default_wiring']))
    expect(calls[0][1]).toMatchObject({ name: 'default', profile: { swd_swclk: 11, swd_swdio: 12, uart_rx: 5, uart_tx: 4, supply: '5v' } })
    expect(calls[1][1]).toEqual({ name: 'default' })
  })
})
