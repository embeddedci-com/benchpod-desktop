import { useCallback, useEffect, useMemo, useState } from 'react'
import { useMediaQuery } from '@mantine/hooks'
import { desktopSequenceStore } from './sequences'
import { ActionIcon, Anchor, Badge, Box, Button, Card, Divider, Drawer, Group, Loader, Modal, SegmentedControl, Stack, Text, Title, Tooltip, UnstyledButton } from '@mantine/core'
import { BenchPanel, BusDashboard, ChatView, ConversationList, ConversationsPopover, restConversations, useConversations, benchOutputs, ConsoleTerminal, EspFlashControls, FlashControls, FlashModes, CalibrationControls, HelpTip, PodSettings, SpiFlashControls, GeneratorControls, PodUpdate, newerVersion, PowerControls, useBenchCall, useChat, useTools, type FetchCapture, type FirmwareStore, type PodUpdater, type WaveformLibrary, type PanelControls, type PanelTab, type SequenceStore } from '@bpui'
import { api, type AppState } from './api'
import { SettingsPanel } from './SettingsPanel'
import { WiringTab } from './WiringTab'
import { PodSetup } from './PodSetup'
import { PodPairing } from './PodPairing'
import { SensorsView } from './SensorsView'
import { SensorLibrarySetting } from './SensorLibrarySetting'

const SUGGESTIONS = [
  'What is on my bench? Check the pod status and the wiring.',
  'Power-cycle the board and show me its boot log.',
  'Capture the UART and I2C lines for 200 ms and tell me what the firmware does.',
  'Measure the target rail current while the board idles.',
]

/** The last capture in full, from benchpod-local (the MCP server's capture resources). */
const fetchCapture = (async (kind: string) => {
  const r = await fetch(`/api/capture/${kind}`)
  if (!r.ok) throw new Error((await r.text()).trim() || `HTTP ${r.status}`)
  return r.json()
}) as FetchCapture

/** Tools after which the Wiring tab loads the profile again. */
const WIRING_TOOLS = /^(set_wiring|set_la_voltage)$/

/** Tools after which the capture view loads the last capture again. */
const CAPTURE_TOOLS = /^(capture_la|capture_adc|capture_correlated|decode_la)$/

function needsSetup(s: AppState): boolean {
  const p = s.presets.find((x) => x.id === s.settings.provider)
  return !s.settings.model || (!!p?.need_key && !s.key_source)
}

export function App() {
  const [state, setState] = useState<AppState | null>(null)
  const [sequences, setSequences] = useState<SequenceStore | null>(null)
  // The saved sequences: local, plus the embeddedci.com account's when signed in (checked again
  // when the settings change, e.g. offline mode).
  useEffect(() => {
    void desktopSequenceStore().then(setSequences)
  }, [state?.offline])
  const [settingsOpen, setSettingsOpen] = useState(false)
  // Configuration: the pod's pins, firmware, network and calibration. Closing it reloads the Pins tab,
  // which shows the same profile.
  const [configOpen, setConfigOpen] = useState(false)
  const [configClosed, setConfigClosed] = useState(0)
  const closeConfig = () => {
    setConfigOpen(false)
    setConfigClosed((n) => n + 1)
  }
  const [connecting, setConnecting] = useState(false)
  const [findOpen, setFindOpen] = useState(false)
  const [pairOpen, setPairOpen] = useState(false)
  const [view, setView] = useState<'agent' | 'sensors'>('agent')
  // ChatView's own breakpoint: below it the bench panel is a drawer behind a button.
  const wide = useMediaQuery('(min-width: 48em)', true, { getInitialValueInEffect: false })
  // The bench panel's tab when it has the page to itself (narrow window, no model).
  const [benchTab, setBenchTab] = useState('captures')
  const [benchSelected, setBenchSelected] = useState<string | undefined>()
  // The chat history (data folder/conversations; benchpod-ui Conversations.tsx): saved after each
  // answer, listed beside the chat, New on top.
  const convApi = useMemo(() => restConversations('/api/conversations'), [])
  const convs = useConversations(convApi)
  const { refresh: refreshConvs } = convs
  const chat = useChat({
    base: '/api/chat',
    onEvent: (e) => {
      if (e.type === 'done' || e.type === 'error' || e.type === 'http_error') void refreshConvs()
    },
  })
  // Beside the Sensors view the chat is a column of its own (hidden to a rail on demand).
  const [dockOpen, setDockOpen] = useState(true)
  const tools = useTools('/api/chat')
  // The bench controls beside the chat: the same tools as the agent, through the same policy.
  const bench = useBenchCall('/api/tool')
  // The pod's own settings no MCP tool covers (Wi-Fi, LAN access...): the bundled benchpod CLI.
  const podCli = useBenchCall('/api/pod/cli')
  const agentWiring = useMemo(
    () => chat.items.filter((it) => it.kind === 'tool' && !!it.result && WIRING_TOOLS.test(it.call.name)).length,
    [chat.items],
  )
  // The waveform library in the data folder; a waveform plays through the replay tool (and the policy).
  const library = useMemo<WaveformLibrary>(
    () => ({
      list: async () => (await api.waveforms()).waveforms,
      create: api.createWaveform,
      fromCapture: api.waveformFromCapture,
      rename: api.renameWaveform,
      remove: api.deleteWaveform,
      play: (id, opts) => bench.call('replay', { local_waveform: id, ...opts }),
    }),
    [bench.call],
  )
  // Firmware files the Flash tab uploads into the data folder, for the flash tool to read.
  const firmware = useMemo<FirmwareStore>(() => ({ upload: api.uploadFirmware, recent: async () => (await api.firmware()).files }), [])
  // The pod's own firmware: the benchpod CLI's flash-self --network, run by benchpod-local.
  const podUpdater = useMemo<PodUpdater>(
    () => ({ info: api.podFirmware, addFile: api.addPodFirmwareFile, clearFiles: api.clearPodFirmwareFiles, update: api.updatePod }),
    [],
  )
  const [podUpdate, setPodUpdate] = useState<string | null>(null)
  // The agent's captures show in the capture view: it reloads after each capture tool result.
  const agentCaptures = useMemo(
    () => chat.items.filter((it) => it.kind === 'tool' && !!it.result && CAPTURE_TOOLS.test(it.call.name)).length,
    [chat.items],
  )

  const refresh = useCallback(async () => setState(await api.state()), [])
  useEffect(() => {
    void refresh()
  }, [refresh])
  // The pod connects on the first tool call, the agent's or a bench control's: follow it, quickly
  // while the agent runs.
  // The BenchPod tools install or start in the background: poll every second while they do, so
  // the badge says when they are ready or failed. A window coming back to the front (the desktop
  // webview may hold timers while it is hidden) checks at once.
  const mcpBusy = state?.mcp.state === 'installing' || state?.mcp.state === 'starting'
  useEffect(() => {
    void refresh()
    const t = setInterval(() => void refresh(), chat.running || mcpBusy ? 1000 : 5000)
    const now = () => {
      if (document.visibilityState === 'visible') void refresh()
    }
    document.addEventListener('visibilitychange', now)
    window.addEventListener('focus', now)
    return () => {
      clearInterval(t)
      document.removeEventListener('visibilitychange', now)
      window.removeEventListener('focus', now)
    }
  }, [chat.running, mcpBusy, refresh])

  // Once the pod is connected, say in the header when a newer firmware release is out.
  const podConnected = !!state?.pod.connected
  useEffect(() => {
    if (!podConnected) return
    void api
      .podFirmware()
      .then((i) => setPodUpdate(newerVersion(i.latest, i.running) ? (i.latest ?? null) : null))
      .catch(() => setPodUpdate(null))
  }, [podConnected])

  if (!state) {
    return (
      <Group justify="center" mt="xl">
        <Loader />
      </Group>
    )
  }

  const preset = state.presets.find((p) => p.id === state.settings.provider)
  const setup = needsSetup(state)

  const connect = async () => {
    setConnecting(true)
    try {
      await api.connectPod()
    } finally {
      setConnecting(false)
      await refresh()
    }
  }

  const busySecs = state.mcp.since ? Math.max(0, Math.round((Date.now() - Date.parse(state.mcp.since)) / 1000)) : 0
  const busyFor = busySecs >= 10 ? ` ${Math.floor(busySecs / 60)}:${String(busySecs % 60).padStart(2, '0')}` : ''
  const podBadge = state.pod.compat === 'firmware_too_old' ? (
    <Tooltip label={state.pod.error} multiline w={360}>
      <Badge color="orange" variant="light" style={{ cursor: 'pointer' }} onClick={() => setConfigOpen(true)}>
        pod needs firmware 4.0 · update
      </Badge>
    </Tooltip>
  ) : state.pod.compat === 'not_paired' ? (
    <Tooltip label={state.pod.error} multiline w={360}>
      <Badge color="orange" variant="light" style={{ cursor: 'pointer' }} onClick={() => setPairOpen(true)}>
        pod not paired · pair
      </Badge>
    </Tooltip>
  ) : state.pod.compat === 'app_too_old' ? (
    <Tooltip label={state.pod.error} multiline w={360}>
      <Badge color="orange" variant="light">
        pod firmware is newer than the BenchPod tools · update
      </Badge>
    </Tooltip>
  ) : state.pod.connected ? (
    <Badge color="green" variant="light">
      pod connected{state.pod.connection ? ` · ${state.pod.connection}` : ''}
    </Badge>
  ) : state.mcp.state === 'installing' || state.mcp.state === 'starting' || connecting ? (
    <Badge color="blue" variant="light" leftSection={<Loader size={10} />}>
      {state.mcp.state === 'installing' ? `installing the BenchPod tools…${busyFor}` : connecting ? 'connecting…' : `starting the BenchPod tools…${busyFor}`}
    </Badge>
  ) : state.mcp.state === 'failed' && !state.pod.error ? (
    <Tooltip label={state.mcp.error || 'The BenchPod tools did not start'} multiline w={360}>
      <Badge color="red" variant="light" style={{ cursor: 'pointer' }} onClick={() => setFindOpen(true)}>
        BenchPod tools failed · retry
      </Badge>
    </Tooltip>
  ) : (
    <Tooltip label={state.pod.error || state.mcp.error || 'Connects on the first tool call, or click to connect now'} multiline w={320}>
      <Badge color={state.pod.error || state.mcp.error ? 'red' : 'gray'} variant="light" style={{ cursor: 'pointer' }} onClick={() => (state.settings.pod_setup_done && !state.pod.error ? void connect() : setFindOpen(true))}>
        {state.pod.error || state.mcp.error ? 'pod not connected · retry' : state.mcp.state === 'ready' ? 'tools ready · connect the pod' : 'pod: connect'}
      </Badge>
    </Tooltip>
  )

  const panelTabs: PanelTab[] = [
    { value: 'generator', label: 'Generator', content: <GeneratorControls call={bench.call} library={library} /> },
    {
      value: 'flash',
      label: 'Flash',
      content: (
        <FlashModes
          swd={<FlashControls call={bench.call} firmware={firmware} />}
          spi={<SpiFlashControls call={bench.call} images={firmware} dumpDir={state.data_dir} />}
          uart={<EspFlashControls call={bench.call} firmware={firmware} />}
        />
      ),
    },
    { value: 'wiring', label: 'Pins', content: <WiringTab call={bench.call} refreshKey={agentWiring + configClosed} /> },
  ]
  const panelControls: PanelControls = {
    captures: (
      <BusDashboard
        call={bench.call}
        fetchCapture={fetchCapture}
        refreshKey={agentCaptures}
        renderConsole={(call) => <ConsoleTerminal call={call} logBase="/api/console" agentRunning={chat.running} />}
        sequences={sequences ?? undefined}
      />
    ),
    console: <ConsoleTerminal call={bench.call} logBase="/api/console" agentRunning={chat.running} />,
    power: <PowerControls call={bench.call} />,
  }

  const sensors = view === 'sensors'
  // The list beside the chat on the Agent view of a wide window; behind an icon otherwise.
  const listBeside = !sensors && wide
  const newConversation = () => {
    void chat.reset().then(() => {
      convs.clearCurrent()
      void refreshConvs()
    })
  }
  const listProps = {
    conversations: convs.conversations,
    current: convs.current,
    running: chat.running,
    error: convs.error,
    onNew: newConversation,
    onOpen: (c: { id: string }) => {
      void convs.open(c.id).then((ok) => (ok ? chat.reload() : undefined))
    },
    onRename: convs.rename,
    onDelete: (id: string) => {
      const inChat = id === convs.current
      void convs.remove(id).then((ok) => (ok && inChat ? chat.reload() : undefined))
    },
  }

  const cost = chat.usage?.cost ? ` · $${chat.usage.cost.toFixed(4)} this message` : ''
  const footer = (
    <Tooltip
      multiline
      w={320}
      withArrow
      label={
        preset?.local
          ? 'Runs on this computer: nothing you type leaves it.'
          : `Your messages and the tool results (logs, captures) are sent to ${preset?.id === 'custom' ? 'your server' : (preset?.name ?? 'the provider')} to run the model.`
      }
    >
      <Text size="xs" c="dimmed" style={{ cursor: 'help' }}>
        {state.settings.model || 'no model'} · {preset?.name ?? state.settings.base_url} ⓘ{cost}
      </Text>
    </Tooltip>
  )

  return (
    <Stack gap={0} h="100vh">
      <Group justify="space-between" px="md" py={8} style={{ borderBottom: '1px solid var(--mantine-color-default-border)' }}>
        <Group gap="sm">
          <Title order={5} ff="monospace">
            benchpod
          </Title>
          {podBadge}
          {state.settings.pod_setup_done && (
            <Button size="compact-sm" variant="light" onClick={() => setConfigOpen(true)} title="Pins and wiring, network, firmware, calibration">
              Configuration
            </Button>
          )}
          {state.settings.pod_setup_done && (
            <SegmentedControl
              size="xs"
              aria-label="View"
              value={view}
              onChange={(v) => setView(v as 'agent' | 'sensors')}
              data={[
                { value: 'agent', label: 'Agent' },
                { value: 'sensors', label: 'Sensors' },
              ]}
            />
          )}
          {podUpdate ? (
            <Badge color="blue" variant="light" style={{ cursor: 'pointer' }} onClick={() => setConfigOpen(true)}>
              pod firmware {podUpdate} available
            </Badge>
          ) : null}
        </Group>
        <Group gap="xs">
          {setup ? null : (
            <>
              <Badge variant="default" style={{ cursor: 'pointer', textTransform: 'none' }} onClick={() => setSettingsOpen(true)}>
                {state.settings.model}
              </Badge>
            </>
          )}
          <ActionIcon variant="subtle" onClick={() => setSettingsOpen(true)} aria-label="App settings" title="App settings: the AI model, safety limits">
            ⚙
          </ActionIcon>
        </Group>
      </Group>

      <Box style={{ flex: 1, minHeight: 0 }}>
        {!state.settings.pod_setup_done ? (
          <Box maw={620} mx="auto" p="md" style={{ overflow: 'auto', height: '100%' }}>
            <Card withBorder p="lg">
              <Title order={4} mb={4}>
                Find your pod
              </Title>
              <PodSetup state={state} onDone={setState} onUpdateFirmware={() => setConfigOpen(true)} />
              <Anchor size="xs" c="dimmed" mt="md" component="button" onClick={() => void api.saveSettings({ pod_setup_done: true }).then(setState)}>
                Skip: find it later from the pod badge at the top
              </Anchor>
            </Card>
          </Box>
        ) : setup && !wide && view !== 'sensors' ? (
          // No model and a narrow window: the agent column would be empty and the bench panel a
          // drawer behind a button, so the bench panel takes the page.
          <Stack gap={0} h="100%">
            <Text size="xs" c="dimmed" px="md" py={6} style={{ borderBottom: '1px solid var(--mantine-color-default-border)' }}>
              AI is not configured: the bench controls work without it.{' '}
              <Anchor size="xs" c="dimmed" underline="always" component="button" onClick={() => setSettingsOpen(true)}>
                Add a model in App settings
              </Anchor>
            </Text>
            <Box style={{ flex: 1, minHeight: 0 }} data-testid="bench-only">
              <BenchPanel
                outputs={benchOutputs(chat.items)}
                tab={benchTab}
                onTab={setBenchTab}
                selected={benchSelected}
                onSelect={setBenchSelected}
                extraTabs={panelTabs}
                controls={panelControls}
              />
            </Box>
          </Stack>
        ) : (
          // The chat stays mounted in one place (a running answer keeps streaming): beside the
          // conversation list on the Agent view, a column on the left of the Sensors view.
          <Group gap={0} wrap="nowrap" align="stretch" h="100%">
            {sensors && !dockOpen ? (
              <UnstyledButton
                onClick={() => setDockOpen(true)}
                aria-label="Show the chat"
                title="Show the chat"
                style={{ width: 32, flexShrink: 0, display: 'flex', flexDirection: 'column', alignItems: 'center', paddingTop: 12, borderRight: '1px solid var(--mantine-color-default-border)' }}
              >
                <span style={{ writingMode: 'vertical-rl', fontSize: 13, fontWeight: 600, color: 'var(--mantine-color-dimmed)' }}>Agent</span>
              </UnstyledButton>
            ) : null}
            <Group
              gap={0}
              wrap="nowrap"
              align="stretch"
              data-testid="chat-column"
              style={{
                ...(sensors ? { width: 380, flexShrink: 0, borderRight: '1px solid var(--mantine-color-default-border)' } : { flex: 1, minWidth: 0 }),
                display: sensors && !dockOpen ? 'none' : 'flex',
              }}
            >
              {listBeside ? (
                <Box w={240} style={{ flexShrink: 0, borderRight: '1px solid var(--mantine-color-default-border)', minHeight: 0 }}>
                  <ConversationList {...listProps} />
                </Box>
              ) : (
                <Box style={{ display: 'none' }} />
              )}
              <Stack gap={0} style={{ flex: 1, minWidth: 0, minHeight: 0 }}>
                {listBeside ? null : (
                  <Group gap={4} wrap="nowrap" px="xs" py={4} style={{ flexShrink: 0, borderBottom: '1px solid var(--mantine-color-default-border)' }}>
                    <ConversationsPopover {...listProps} />
                    <Button size="compact-xs" variant="subtle" color="gray" onClick={newConversation} disabled={chat.running} aria-label="New conversation">
                      + New
                    </Button>
                    <Text size="xs" c="dimmed" truncate style={{ flex: 1, minWidth: 0 }}>
                      {convs.conversations.find((c) => c.id === convs.current)?.title ?? ''}
                    </Text>
                    {sensors ? (
                      <ActionIcon variant="subtle" color="gray" size="sm" aria-label="Hide the chat" onClick={() => setDockOpen(false)}>
                        ‹
                      </ActionIcon>
                    ) : null}
                  </Group>
                )}
                <Box style={{ flex: 1, minHeight: 0 }}>
                <ChatView
                  items={chat.items}
                  running={chat.running}
                  onSend={(t) => void chat.send(t)}
                  disabledReason={setup ? 'AI is not configured' : undefined}
                  onStop={() => void chat.stop()}
                  onConfirm={(id, ok) => void chat.confirm(id, ok)}
                  suggestions={setup ? undefined : SUGGESTIONS}
                  tools={setup ? undefined : tools}
                  helpHref="https://www.embeddedci.com/docs/benchpod-ai-agent"
                  toolsReferenceHref="https://www.embeddedci.com/docs/benchpod-mcp#tools"
                  intro={
                    <Stack gap={4}>
                      <Title order={3} ff="monospace">
                        benchpod agent
                      </Title>
                      {setup ? (
                        <Text size="sm" c="dimmed">
                          AI is not configured: the bench panel works without it.{' '}
                          <Anchor size="sm" c="dimmed" underline="always" component="button" onClick={() => setSettingsOpen(true)}>
                            Add a model in App settings
                          </Anchor>
                        </Text>
                      ) : (
                        <Text size="sm" c="dimmed">
                          Ask it to test or debug your board. It asks before changing the hardware.
                        </Text>
                      )}
                    </Stack>
                  }
                  footer={setup ? undefined : footer}
                  panel={!sensors}
                  autoFocus={!sensors}
                  panelInitialTab={setup ? 'captures' : undefined}
                  panelTabs={panelTabs}
                  panelControls={panelControls}
                />
                </Box>
              </Stack>
            </Group>
            {sensors ? (
              <Box style={{ flex: 1, minWidth: 0, overflow: 'auto' }}>
                <SensorsView state={state} call={bench.call} onUpdateFirmware={() => setConfigOpen(true)} />
              </Box>
            ) : null}
          </Group>
        )}
      </Box>

      {bench.dialog}
      {podCli.dialog}

      <Modal opened={findOpen} onClose={() => setFindOpen(false)} title="Find your pod" size="lg">
        <PodSetup
          state={state}
          onDone={(s) => {
            setState(s)
            setFindOpen(false)
          }}
          onUpdateFirmware={() => setConfigOpen(true)}
        />
      </Modal>

      <Modal opened={pairOpen} onClose={() => setPairOpen(false)} title="Pair this computer" size="lg">
        <PodPairing
          onPaired={(pod) => {
            if (pod.connected) setPairOpen(false)
            void refresh()
          }}
        />
      </Modal>

      <Drawer opened={settingsOpen} onClose={() => setSettingsOpen(false)} position="right" size="md" title="App settings">
        <SettingsPanel
          state={state}
          onSaved={(s) => {
            setState(s)
          }}
        />
        <Divider my="md" />
        <Text fw={600} mb="xs">
          Sensor library
        </Text>
        <SensorLibrarySetting offline={state.offline} />
      </Drawer>

      {/* What sets the pod up, in one place as in the web app: pins first, nothing works on a board before them. */}
      <Drawer opened={configOpen} onClose={closeConfig} position="right" size="xl" title="Configuration">
        <Text fw={600} mb="xs">
          Pins and wiring
        </Text>
        <WiringTab call={bench.call} refreshKey={agentWiring} />
        <Divider my="md" />
        <Text fw={600} mb="xs">
          Pod firmware
        </Text>
        {state.pod.compat === 'firmware_too_old' ? (
          <Text size="sm" c="orange" mb="xs">
            Needs firmware 4.0 or later{state.pod.firmware ? ` (runs ${state.pod.firmware})` : ''}{' '}
            <HelpTip label="firmware 4.0" docs="/docs/benchpod-firmware-update">
              The app drives pods on firmware 4.0 or later. Update this pod here: the app runs the update with its benchpod CLI.
            </HelpTip>
          </Text>
        ) : null}
        {/* A pod on firmware 3.x answers only the update: offer it although the tools refused it. */}
        <PodUpdate updater={podUpdater} connected={state.pod.connected || state.pod.compat === 'firmware_too_old'} />
        <Divider my="md" />
        <PodSettings call={bench.call} podCall={podCli.call} offline={state.offline} />
        <Divider my="md" />
        <CalibrationControls call={bench.call} />
      </Drawer>
    </Stack>
  )
}
