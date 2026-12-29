// Wails v3 前端运行时统一封装：隔离 @wailsio/runtime 与业务组件，便于测试注入桩实现。
import { Browser, Call, Events, Window } from '@wailsio/runtime'

export interface WailsAdapter {
  call: <T = any>(method: string, ...args: any[]) => Promise<T>
  onEvent: <T = any>(name: string, handler: (payload: T) => void) => () => void
  minimiseWindow: () => void
  toggleMaximiseWindow: () => void
  openBrowserURL: (url: string) => void
}

function defaultOpenURL(url: string) {
  Browser.OpenURL(url).catch(() => {
    window.open(url, '_blank')
  })
}

const defaultAdapter: WailsAdapter = {
  call: <T = any>(method: string, ...args: any[]) =>
    Call.ByName(`main.App.${method}`, ...args) as Promise<T>,
  onEvent: <T = any>(name: string, handler: (payload: T) => void) =>
    Events.On(name, (ev: { data?: T }) => handler(ev?.data as T)),
  minimiseWindow: () => {
    void Window.Minimise().catch(() => {})
  },
  toggleMaximiseWindow: () => {
    void Window.ToggleMaximise().catch(() => {})
  },
  openBrowserURL: defaultOpenURL,
}

let activeAdapter: WailsAdapter = defaultAdapter

// 供 Vitest 桌面组件测试替换运行时桩实现（传 null 恢复默认）。
export function setWailsAdapterForTest(overrides: Partial<WailsAdapter> | null) {
  activeAdapter = overrides ? { ...defaultAdapter, ...overrides } : defaultAdapter
}

export const callApp = <T = any>(method: string, ...args: any[]): Promise<T> =>
  activeAdapter.call<T>(method, ...args)

export const onWailsEvent = <T = any>(name: string, handler: (payload: T) => void): (() => void) =>
  activeAdapter.onEvent<T>(name, handler)

export const minimiseWindow = (): void => activeAdapter.minimiseWindow()
export const toggleMaximiseWindow = (): void => activeAdapter.toggleMaximiseWindow()
export const openBrowserURL = (url: string): void => activeAdapter.openBrowserURL(url)
