import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { Button, Card, Center, Loader, Stack, TextInput, Title } from '@mantine/core'
import { onPairingRequired, setPairingCode } from './pairing'

/** Shows the app once benchpod-local accepts this page's pairing code, and asks for the code until then. */
export function PairGate({ children }: { children: ReactNode }) {
  const [state, setState] = useState<'checking' | 'needed' | 'paired'>('checking')
  const [typed, setTyped] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  // Only a refused code asks for a new one; any other failure is the app's to show.
  const check = useCallback(async () => {
    const r = await fetch('/api/state').catch(() => null)
    const ok = r?.status !== 401
    setState(ok ? 'paired' : 'needed')
    return ok
  }, [])

  useEffect(() => {
    onPairingRequired(() => setState('needed'))
    void check()
    return () => onPairingRequired(() => {})
  }, [check])

  const pair = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setPairingCode(typed)
    setError((await check()) ? '' : 'That is not the code of the running benchpod-local.')
    setBusy(false)
  }

  if (state === 'paired') return children
  if (state === 'checking') {
    return (
      <Center mt="xl">
        <Loader />
      </Center>
    )
  }
  return (
    <Center mt="xl">
      <Card withBorder p="lg" w={380}>
        <form onSubmit={(e) => void pair(e)}>
          <Stack gap="sm">
            <Title order={4}>Pair this browser</Title>
            <TextInput
              label="Pairing code"
              description="Printed in the terminal where benchpod-local runs"
              placeholder="XXXX-XXXX-XXXX"
              autoFocus
              autoComplete="off"
              value={typed}
              error={error}
              onChange={(e) => setTyped(e.currentTarget.value)}
            />
            <Button type="submit" loading={busy} disabled={!typed.trim()}>
              Pair
            </Button>
          </Stack>
        </form>
      </Card>
    </Center>
  )
}
