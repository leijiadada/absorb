import { describe, it, expect } from 'vitest'
import fs from 'node:fs'
import path from 'node:path'

type AnyObj = Record<string, any>

function loadContextBridge() {
  const store = new Map<string, string>()
  const PluginStorage = {
    getItem: (k: string) => (store.has(k) ? store.get(k)! : null),
    setItem: (k: string, v: string) => { store.set(k, String(v)) },
    removeItem: (k: string) => { store.delete(k) },
  }
  const sandboxWindow = { Application: { PluginStorage } }
  const file = path.resolve(process.cwd(), '../integrations/wps/js/bridge/context.js')
  const code = fs.readFileSync(file, 'utf8')
  const factory = new Function('window', 'nowISO', `${code}; return AbsorbContextBridge;`)
  const bridge = factory(sandboxWindow, () => '2026-01-01T00:00:00.000Z')
  return { bridge, store }
}

describe('WPS 事件队列桥（context.js）', () => {
  it('入队按 seq 递增并 bump 版本，listEvents 排序，ack 移除', () => {
    const { bridge, store } = loadContextBridge()
    const v0 = bridge.version()
    const r1 = bridge.enqueueEvent({ action: 'explain_selection', instanceId: 'doc-1', selectedText: '甲' })
    const r2 = bridge.enqueueEvent({ action: 'understand_full', instanceId: 'doc-1' })
    expect(r1.ok).toBe(true)
    expect(r2.ok).toBe(true)
    expect(r1.event.seq).toBe(1)
    expect(r2.event.seq).toBe(2)
    expect(r1.event.id).not.toBe(r2.event.id)
    expect(bridge.version()).toBe(v0 + 2)

    const events = bridge.listEvents()
    expect(events.map((e: AnyObj) => e.action)).toEqual(['explain_selection', 'understand_full'])

    expect(bridge.ackEvent(r1.event.id).ok).toBe(true)
    expect(bridge.listEvents().map((e: AnyObj) => e.id)).toEqual([r2.event.id])
    expect(store.get('absorb_event_queue')).toBeTruthy()
  })

  it('队列达到上限时拒收新事件', () => {
    const { bridge } = loadContextBridge()
    for (let i = 0; i < 20; i++) {
      expect(bridge.enqueueEvent({ action: 'explain_selection', instanceId: 'doc-1', selectedText: String(i) }).ok).toBe(true)
    }
    const full = bridge.enqueueEvent({ action: 'understand_full', instanceId: 'doc-1' })
    expect(full.ok).toBe(false)
    expect(full.error).toContain('过多')
    expect(bridge.listEvents()).toHaveLength(20)
  })
})
