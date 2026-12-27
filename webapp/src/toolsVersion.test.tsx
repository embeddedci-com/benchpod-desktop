// @vitest-environment jsdom
import { afterEach, beforeAll, expect, it } from 'vitest'
import { cleanup, render } from '@testing-library/react'
import { MantineProvider } from '@mantine/core'
import type { AppState } from './api'
import { ToolsVersion } from './SettingsPanel'

beforeAll(() => {
  window.matchMedia ??= ((q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
})
afterEach(cleanup)

const shown = (mcp: Partial<AppState['mcp']>) =>
  render(
    <MantineProvider>
      <ToolsVersion mcp={{ state: 'ready', error: '', tested_version: '4.2.2', ...mcp }} />
    </MantineProvider>,
  ).container.textContent

it('shows the embeddedci-mcp version in use', () => {
  expect(shown({ version: '4.2.2', source: 'pinned' })).toContain('BenchPod tools: embeddedci-mcp 4.2.2')
})

it('marks a version other than the tested one', () => {
  expect(shown({ version: '4.0.9', source: 'installed' })).toContain('embeddedci-mcp 4.0.9 (tested with 4.2.2)')
  cleanup()
  expect(shown({ version: '4.2.2', source: 'installed' })).not.toContain('tested with')
})

it('says when no tools run', () => {
  expect(shown({ state: 'stopped' })).toContain('not started')
})
