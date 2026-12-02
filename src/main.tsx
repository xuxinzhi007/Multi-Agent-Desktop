import { StrictMode, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import './index.css'
import './styles/components.css'
// 必须在任何用到 mygo-runtime 的模块之前执行：
// 浏览器里没有 MyGo 注入的 globalThis.mygo，不先装上替身，
// 每个 API.* 调用和事件订阅都会抛 "runtime not found"，
// 整个应用直接进 ErrorBoundary。
import { installPreviewRuntime, waitForHostRuntime } from './lib/preview-runtime'
import { installHttpRuntime } from './lib/mygo-http'
import App from './App.tsx'
import ErrorBoundary from './components/ErrorBoundary.tsx'

function mount(node: ReactNode) {
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <ErrorBoundary>{node}</ErrorBoundary>
    </StrictMode>,
  )
}

function withTimeout<T>(p: Promise<T>, ms: number): Promise<T | false> {
  return new Promise((resolve) => {
    const t = window.setTimeout(() => resolve(false), ms)
    p.then(
      (v) => {
        window.clearTimeout(t)
        resolve(v)
      },
      () => {
        window.clearTimeout(t)
        resolve(false)
      },
    )
  })
}

async function gatewayUp(): Promise<boolean> {
  try {
    const res = await fetch('http://127.0.0.1:8780/api/status', { cache: 'no-store' })
    if (!res.ok) return false
    const body = (await res.json()) as { gateway?: boolean }
    return body.gateway === true
  } catch {
    return false
  }
}

async function localAgentCount(): Promise<number> {
  const g = globalThis as { mygo?: { call?: (method: string) => Promise<unknown> } }
  const list = await g.mygo?.call?.('API.ListAgents')
  return Array.isArray(list) ? list.length : 0
}

// 浏览器没有宿主，直接连 8780。
// 桌面窗口有宿主，但后开的进程自己没有会话；本进程名单是空的、执行端还在时，改用执行端的数据。
async function boot() {
  const host = await withTimeout(waitForHostRuntime(), 1500)
  if (!host) {
    if (await withTimeout(installHttpRuntime(), 2000)) return
    await installPreviewRuntime()
    return
  }
  const remote = await withTimeout(gatewayUp(), 800)
  const n = await withTimeout(localAgentCount(), 800)
  const local = typeof n === 'number' ? n : 0
  if (remote && local === 0) {
    await withTimeout(installHttpRuntime({ force: true, quiet: true }), 2500)
  }
}

void boot().finally(() => mount(<App />))
