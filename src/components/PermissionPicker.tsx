import { useEffect, useRef, useState } from 'react'
import { API } from '../mygo'

/**
 * PermissionPicker —— 这个会话能自己动手到什么程度。
 *
 * 桌面菜单可以选 full。CLI 的 Shift+Tab 只在 ask → auto → readonly 里转，
 * full 要用 /mode full 进入。plan 仍显示在这里，后端按只读处理。
 *   谨慎模式  每次写操作都问
 *   自动      默认档：工作区内文件改动直接执行，命令仍按规则审批
 *   全部放开  写文件和命令都不再询问（危险）；用完请切回 ask 或 auto
 *   只读      写操作直接拒绝，适合排查
 *   计划      可阅读并给出计划，写文件与会改环境的命令直接拒绝
 *
 * 工作目录仍是工具层的硬边界，审批模式不能把它放开；
 * 危险命令的拦截也不受这里影响。
 */

const MODES = [
  { id: 'ask', label: '谨慎模式（每步确认）', hint: '每次写操作都问你', icon: '◐' },
  { id: 'auto', label: '自动', hint: '工作区内文件改动直接执行，命令仍按规则', icon: '⚡' },
  { id: 'full', label: '全部放开', hint: '所有工具和命令都直接执行、不再询问。此档危险，用完请切回谨慎或自动', icon: '⚠' },
  { id: 'readonly', label: '只读', hint: '只查不改，写操作直接拒', icon: '◌' },
  { id: 'plan', label: '计划', hint: '只阅读并给出计划；写文件和会改环境的命令会被拒绝', icon: '☰' },
] as const

export default function PermissionPicker({ agentId, placement = 'up' }: { agentId: string; placement?: 'up' | 'down' }) {
  const [mode, setMode] = useState('auto')
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const box = useRef<HTMLDivElement>(null)

  useEffect(() => {
    let dead = false
    API.agentPermission(agentId)
      .then((m) => {
        if (!dead) setMode(m || 'auto')
      })
      .catch(() => {})
    return () => {
      dead = true
    }
  }, [agentId])

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (box.current && !box.current.contains(e.target as Node)) setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    window.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      window.removeEventListener('keydown', onKey)
    }
  }, [open])

  const pick = async (next: string) => {
    setBusy(true)
    try {
      const got = await API.setAgentPermission(agentId, next)
      setMode(got || next)
      setOpen(false)
    } catch {
      /* 改不动就保持原样，不假装成功 */
    } finally {
      setBusy(false)
    }
  }

  const cur = MODES.find((m) => m.id === mode)
  const chip = cur ?? { id: mode || 'auto', label: mode || '未知', hint: '当前会话的权限档', icon: '◌' }

  return (
    <div className="c-perm" ref={box}>
      <button
        type="button"
        className={`c-perm__chip c-perm__chip--${chip.id}`}
        onClick={() => setOpen((v) => !v)}
        disabled={busy}
        aria-haspopup="menu"
        aria-expanded={open}
        title={open ? undefined : `权限：${chip.label} — ${chip.hint}`}
      >
        <span aria-hidden>{chip.icon}</span>
        {chip.label}
        <span aria-hidden style={{ fontSize: 'var(--text-xs)', opacity: 0.6 }}>▾</span>
      </button>
      {open && (
        <div className={`c-perm__menu${placement === 'down' ? ' c-perm__menu--down' : ''}`} role="menu">
          {MODES.map((m) => (
            <button
              key={m.id}
              type="button"
              role="menuitemradio"
              aria-checked={m.id === mode}
              className={`c-perm__item ${m.id === mode ? 'is-on' : ''} ${m.id === 'full' ? 'c-perm__item--danger' : ''}`}
              onClick={() => pick(m.id)}
            >
              <span className="c-perm__itemlabel">
                {m.label}
                {m.id === mode && <span className="c-perm__tick" aria-hidden>✓</span>}
              </span>
              <span className="c-perm__itemhint">{m.hint}</span>
            </button>
          ))}
          <div className="c-perm__note">
            工作目录是硬边界，任何一档都出不去；危险命令始终拦截。全部放开不会问你，用完请切回谨慎或自动。
          </div>
        </div>
      )}
    </div>
  )
}
