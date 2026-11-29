import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { API, type SessionChangeFile, type SessionChangesView } from '../mygo'
import { isWriteTool, toolLabel as cnLabel } from '../lib/tool-names'

export type ToolCall = {
  /** 前端列表行 key。后端 agent.tool 的 id 是会话 id，不能直接当列表 key。 */
  key: string
  id: string
  callId?: string
  tool: string
  target: string
  status: 'running' | 'ok' | 'error' | 'waiting' | 'cancelled'
  detail?: string
  input?: string
  /** 有界工具输出，仅用于选中后的证据定位，不发额外文件请求。 */
  output?: string
  path?: string
  diff?: string
  truncated?: boolean
  exitCode?: number
  durationMs?: number
  at: number
}

const TOOL_META = {
  running: { icon: '◐', color: 'var(--warning)', label: '执行中' },
  ok: { icon: '✓', color: 'var(--success)', label: '完成' },
  error: { icon: '✕', color: 'var(--danger)', label: '失败' },
  waiting: { icon: '!', color: 'var(--accent-primary)', label: '待批准' },
  cancelled: { icon: '⊘', color: 'var(--text-tertiary)', label: '已打断' },
} as const

function toolTitle(name: string) {
  const cn = cnLabel(name)
  return cn === name ? name : `${cn} · ${name}`
}

function toolSummary(t: ToolCall) {
  if (t.path) return t.path
  const raw = (t.target || '').trim()
  if (!raw) return ''
  if (raw.startsWith('{')) {
    try {
      const v = JSON.parse(raw) as Record<string, unknown>
      for (const k of ['file_path', 'path', 'command', 'cmd', 'pattern', 'query']) {
        const s = v[k]
        if (typeof s === 'string' && s.trim()) return s
      }
    } catch {
      /* 截断过的 JSON 解析不了，退回原文 */
    }
  }
  return raw
}

type Tab = 'tools' | 'changes' | 'knowledge' | 'caps'
type ToolGroup = 'all' | 'read' | 'edit' | 'command' | 'collab' | 'other'
type StatusFilter = 'all' | ToolCall['status']

function groupOf(tool: string): Exclude<ToolGroup, 'all'> {
  if (['read_file', 'grep', 'glob', 'repo_map', 'changeset', 'list_dir', 'list_notes', 'memory_search', 'web_search', 'web_fetch'].includes(tool)) return 'read'
  if (['write_file', 'edit_file', 'apply_patch', 'worktree_merge', 'worktree_discard', 'save_note'].includes(tool)) return 'edit'
  if (['bash', 'verify'].includes(tool)) return 'command'
  if (['ask_agent', 'create_agent', 'delegate', 'invite_to_channel', 'list_agents'].includes(tool)) return 'collab'
  return 'other'
}

function emptyResult(t: ToolCall): boolean {
  return t.status === 'ok' && /(\(no matches\)|\bno matches\b|\b0 matches\b)/i.test(`${t.detail || ''}\n${t.output || ''}`)
}

function fileRefOf(target: string): { label: string; line: number } | null {
  const hit = target.match(/((?:[A-Za-z]:[\\/]|\/|\.{1,2}[\\/])?[\w@./\\-]+\.[A-Za-z0-9]+):(\d+)/)
  return hit ? { label: hit[0], line: Number(hit[2]) } : null
}

export default function Inspector({
  tab,
  onTab,
  tools,
  onClose,
  knowledge,
  caps,
  agentId,
}: {
  tab: Tab
  onTab: (t: Tab) => void
  tools: ToolCall[]
  onClose: () => void
  knowledge?: { count: number; node: React.ReactNode }
  caps?: { node: React.ReactNode }
  agentId?: string | null
}) {
  const visible = tools.filter((t) => t.tool !== 'tool' || !!t.path || !!t.input || t.status === 'error')
  const [snapshot, setSnapshot] = useState<SessionChangesView | null>(null)
  const [loadErr, setLoadErr] = useState('')
  const [loading, setLoading] = useState(false)

  const changeEpoch = useMemo(
    () =>
      tools
        .filter((t) => t.id === (agentId || '') && (isWriteTool(t.tool) || t.tool === 'bash') && t.status !== 'running')
        .map((t) => `${t.key}:${t.status}`)
        .join('|'),
    [tools, agentId],
  )

  const reload = useCallback(() => {
    if (!agentId) {
      setSnapshot(null)
      setLoadErr('')
      setLoading(false)
      return
    }
    let cancelled = false
    setLoading(true)
    API.sessionChanges(agentId)
      .then((view) => {
        if (cancelled) return
        setSnapshot(view)
        setLoadErr('')
      })
      .catch((e) => {
        if (cancelled) return
        setLoadErr(e instanceof Error ? e.message : String(e))
      })
      .finally(() => {
        if (!cancelled) setLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [agentId])

  useEffect(() => {
    const cancel = reload()
    return cancel
  }, [reload, changeEpoch, tab])

  const changeCount = snapshot?.files?.length ?? 0

  return (
    <aside
      className="c-col c-inspector slide-in"
      style={{
        width: 'var(--inspector-w)',
        flexShrink: 0,
        background: 'var(--bg-glass)',
        backdropFilter: 'blur(var(--glass-blur))',
        borderLeft: '1px solid var(--border-subtle)',
      }}
    >
      <div
        style={{
          height: 'var(--header-h)',
          display: 'flex',
          alignItems: 'center',
          gap: 'var(--space-2)',
          padding: '0 var(--space-3)',
          borderBottom: '1px solid var(--border-subtle)',
          flexShrink: 0,
        }}
      >
        <span className="c-section-label">HUD 检查器</span>
        <button className="c-icon-btn" style={{ marginLeft: 'auto' }} onClick={onClose} title="收起">
          ›
        </button>
      </div>

      <div className="c-inspector__tabs">
        <TabBtn label="工具" count={visible.length} active={tab === 'tools'} onClick={() => onTab('tools')} />
        <TabBtn label="改动" count={changeCount} active={tab === 'changes'} onClick={() => onTab('changes')} />
        {knowledge && (
          <TabBtn label="知识" count={knowledge.count} active={tab === 'knowledge'} onClick={() => onTab('knowledge')} />
        )}
        {caps && <TabBtn label="能力" count="" active={tab === 'caps'} onClick={() => onTab('caps')} />}
      </div>

      <div style={{ flex: 1, overflowY: 'auto', minHeight: 0 }}>
        {tab === 'tools' && <ToolList tools={visible} />}
        {tab === 'changes' && (
          <ChangeList snapshot={snapshot} loading={loading} error={loadErr} onRefresh={reload} agentId={agentId} />
        )}
        {tab === 'knowledge' && knowledge && knowledge.node}
        {tab === 'caps' && caps && caps.node}
      </div>
    </aside>
  )
}

function TabBtn({ label, count, active, onClick }: { label: string; count: number | string; active: boolean; onClick: () => void }) {
  return (
    <button
      data-tab-active={active ? 'true' : 'false'}
      aria-pressed={active}
      onClick={onClick}
      style={{
        padding: '7px 11px',
        fontSize: 'var(--text-sm)',
        color: active ? 'var(--text-primary)' : 'var(--text-tertiary)',
        borderBottom: `2px solid ${active ? 'var(--accent-primary)' : 'transparent'}`,
        fontWeight: active ? 500 : 400,
        transition: 'color var(--dur-fast) var(--ease)',
        display: 'flex',
        alignItems: 'center',
        gap: 5,
      }}
    >
      {label}
      {!!count && <span className="c-inspector__count">{count}</span>}
    </button>
  )
}

function ToolList({ tools }: { tools: ToolCall[] }) {
  const [group, setGroup] = useState<ToolGroup>('all')
  const [status, setStatus] = useState<StatusFilter>('all')
  const [showEmpty, setShowEmpty] = useState(false)
  const [selectedKey, setSelectedKey] = useState('')
  const selectedRef = useRef<HTMLDivElement>(null)
  const followLatest = useRef(true)

  const candidates = useMemo(
    () => tools.filter((t) => (group === 'all' || groupOf(t.tool) === group) && (status === 'all' || t.status === status)),
    [tools, group, status],
  )
  const emptyCount = useMemo(() => candidates.filter(emptyResult).length, [candidates])
  const visible = useMemo(() => (showEmpty ? candidates : candidates.filter((t) => !emptyResult(t))), [candidates, showEmpty])
  const sequence = useMemo(() => new Map(tools.map((t, i) => [t.key, i + 1])), [tools])
  const activeCount = tools.filter((t) => t.status === 'running' || t.status === 'waiting').length
  const errorCount = tools.filter((t) => t.status === 'error').length
  const selectedIndex = visible.findIndex((t) => t.key === selectedKey)

  useEffect(() => {
    if (visible.length === 0) {
      if (selectedKey) setSelectedKey('')
      return
    }
    if (followLatest.current || !visible.some((t) => t.key === selectedKey)) {
      setSelectedKey(visible[visible.length - 1].key)
    }
  }, [visible, selectedKey])

  const selectTool = (key: string) => {
    followLatest.current = false
    setSelectedKey(key)
  }

  useEffect(() => {
    selectedRef.current?.scrollIntoView({ block: 'nearest' })
  }, [selectedKey])

  if (tools.length === 0) {
    return (
      <div className="c-empty">
        还没有工具调用
        <br />
        <span style={{ fontSize: 'var(--text-xs)', marginTop: 6, display: 'inline-block' }}>
          agent 调用工具时会实时出现在这里
        </span>
      </div>
    )
  }

  return (
    <div className="c-tool-hud">
      <div className="c-tool-hud__controls">
        <div className="c-tool-hud__summary">
          <span className={activeCount > 0 ? 'is-live' : ''}>{activeCount} 活跃</span>
          <span className={errorCount > 0 ? 'is-error' : ''}>{errorCount} 失败</span>
          <span>{visible.length}/{tools.length} 显示</span>
        </div>
        <div className="c-tool-hud__filters">
          <select aria-label="按工具类型筛选" value={group} onChange={(e) => setGroup(e.target.value as ToolGroup)}>
            <option value="all">全部工具</option>
            <option value="read">读取 / 检索</option>
            <option value="edit">文件 / 变更</option>
            <option value="command">命令 / 验证</option>
            <option value="collab">协作</option>
            <option value="other">其他</option>
          </select>
          <select aria-label="按结果状态筛选" value={status} onChange={(e) => setStatus(e.target.value as StatusFilter)}>
            <option value="all">全部状态</option>
            <option value="running">执行中</option>
            <option value="waiting">待批准</option>
            <option value="ok">完成</option>
            <option value="error">失败</option>
            <option value="cancelled">已打断</option>
          </select>
        </div>
        {emptyCount > 0 && (
          <button type="button" className="c-tool-hud__noise" aria-pressed={showEmpty} onClick={() => setShowEmpty((v) => !v)}>
            {showEmpty ? '折叠空结果' : `展开 ${emptyCount} 条空结果`}
          </button>
        )}
        {visible.length > 0 && (
          <div className="c-tool-timeline">
            <span>序列</span>
            <input
              aria-label="工具执行时间轴"
              type="range"
              min={1}
              max={visible.length}
              value={selectedIndex >= 0 ? selectedIndex + 1 : visible.length}
              onChange={(e) => selectTool(visible[Number(e.target.value) - 1].key)}
            />
            <span className="mono">{selectedIndex >= 0 ? selectedIndex + 1 : visible.length}/{visible.length}</span>
          </div>
        )}
      </div>

      {visible.length === 0 ? (
        <div className="c-tool-hud__empty">
          当前筛选没有结果
          {emptyCount > 0 && !showEmpty ? `，${emptyCount} 条空结果已折叠` : ''}
        </div>
      ) : (
        <div className="c-tool-hud__list">
          {visible.map((t) => (
            <ToolCard
              key={t.key}
              tool={t}
              sequence={sequence.get(t.key) ?? 0}
              selected={t.key === selectedKey}
              selectedRef={t.key === selectedKey ? selectedRef : undefined}
              onSelect={() => selectTool(t.key)}
            />
          ))}
        </div>
      )}
    </div>
  )
}

function ToolCard({
  tool: t,
  sequence,
  selected,
  selectedRef,
  onSelect,
}: {
  tool: ToolCall
  sequence: number
  selected: boolean
  selectedRef?: React.RefObject<HTMLDivElement | null>
  onSelect: () => void
}) {
  const meta = TOOL_META[t.status]
  const summary = toolSummary(t)
  const fileRef = fileRefOf(summary || t.target)
  const cancelled = t.status === 'cancelled'
  return (
    <div
      ref={selectedRef}
      data-tool-status={t.status}
      data-tool-selected={selected ? 'true' : 'false'}
      className={`c-tool-card ${selected ? 'is-selected' : ''} ${t.status === 'running' ? 'is-running' : ''}`}
      style={{
        background: cancelled ? 'var(--bg-glass)' : 'var(--bg-surface)',
        border: cancelled ? '1px dashed var(--border-subtle)' : undefined,
      }}
    >
      <button type="button" className="c-tool-card__head" aria-pressed={selected} onClick={onSelect}>
        <span className="c-tool-card__seq mono">#{String(sequence).padStart(2, '0')}</span>
        <span style={{ color: meta.color, flexShrink: 0 }}>{meta.icon}</span>
        <span className="mono c-tool-card__name">{toolTitle(t.tool)}</span>
        <span className="c-tool-card__status">{meta.label}</span>
      </button>
      <div className="mono c-tool-card__target" title={summary}>{summary || '—'}</div>
      {fileRef && (
        <button type="button" className="c-tool-card__file mono" onClick={onSelect} title={`定位第 ${fileRef.line} 行的工具结果证据`}>
          {fileRef.label}
        </button>
      )}
      {(t.exitCode !== undefined || t.durationMs !== undefined || t.truncated) && (
        <div className="c-tool-card__detail">
          {t.exitCode !== undefined && `exit ${t.exitCode}`}
          {t.durationMs !== undefined && ` · ${t.durationMs}ms`}
          {t.truncated && ' · 展示已截断'}
        </div>
      )}
      {t.detail && !(selected && t.output) && <div className="c-tool-card__detail">{t.detail}</div>}
      {selected && (t.output || t.detail) && (
        <pre className="c-tool-card__evidence" data-tool-evidence>
          {t.output || t.detail}
        </pre>
      )}
      {selected && t.diff && <DetailBlock title="文件 diff" text={t.diff} />}
    </div>
  )
}

function DetailBlock({ title, text }: { title: string; text: string }) {
  return (
    <div style={{ marginTop: 7 }}>
      <div style={{ marginBottom: 3, fontSize: 'var(--text-xs)', color: 'var(--text-disabled)' }}>{title}</div>
      <pre
        className="mono"
        style={{
          margin: 0,
          padding: 8,
          maxHeight: 260,
          overflow: 'auto',
          whiteSpace: 'pre-wrap',
          overflowWrap: 'anywhere',
          border: '1px solid var(--border-subtle)',
          borderRadius: 'var(--radius-md)',
          background: 'var(--bg-inset)',
          color: 'var(--text-secondary)',
          fontSize: 'var(--text-xs)',
          lineHeight: 1.55,
        }}
      >
        {text}
      </pre>
    </div>
  )
}

function changeStatusLabel(file: SessionChangeFile) {
  if (file.binary) return '二进制'
  if (file.source === 'session') return '本会话检查点'
  switch (file.status) {
    case 'untracked':
      return '未跟踪'
    case 'added':
      return '新文件'
    case 'deleted':
      return '已删除'
    case 'renamed':
      return '已重命名'
    case 'copied':
      return '已复制'
    case 'conflict':
      return '冲突'
    case 'modified':
      return file.staged ? '已修改（含暂存）' : '已修改'
    default:
      return file.status || '已修改'
  }
}

function ChangeList({
  snapshot,
  loading,
  error,
  onRefresh,
  agentId,
}: {
  snapshot: SessionChangesView | null
  loading: boolean
  error: string
  onRefresh: () => void
  agentId?: string | null
}) {
  const files = snapshot?.files ?? []
  const fileKey = files.map((f) => f.path).join('|')
  const [open, setOpen] = useState<Record<string, boolean>>({})

  useEffect(() => {
    if (!fileKey) {
      setOpen({})
      return
    }
    const paths = fileKey.split('|').filter(Boolean)
    if (paths.length <= 6) {
      const next: Record<string, boolean> = {}
      for (const path of paths) next[path] = true
      setOpen(next)
    } else {
      setOpen({})
    }
  }, [fileKey])

  if (!agentId) {
    return (
      <div className="c-empty">
        先选一个会话，才能查看它的工作区改动
      </div>
    )
  }
  if (error && files.length === 0) {
    return (
      <div className="c-empty">
        读不了当前检出的改动
        <br />
        <span style={{ fontSize: 'var(--text-xs)', marginTop: 6, display: 'inline-block' }}>{error}</span>
        <button type="button" className="c-hint-chip" style={{ marginTop: 10 }} onClick={onRefresh}>
          再试一次
        </button>
      </div>
    )
  }
  if (loading && !snapshot) {
    return (
      <div className="c-empty">
        正在读取当前检出的改动…
      </div>
    )
  }
  if (files.length === 0) {
    return (
      <div className="c-empty">
        {snapshot?.emptyReason || '当前检出没有未提交改动'}
        <br />
        <span style={{ fontSize: 'var(--text-xs)', marginTop: 6, display: 'inline-block', color: 'var(--text-tertiary)' }}>
          {snapshot?.isGit
            ? '这里显示的是这个会话工作目录里相对 HEAD 的真实改动，不是占位列表。'
            : '不是 git 仓库时，会改用与 /diff 相同的本会话文件工具检查点。'}
        </span>
        {snapshot?.shellWarn && !snapshot.isGit && (
          <span style={{ fontSize: 'var(--text-xs)', marginTop: 6, display: 'inline-block', color: 'var(--text-tertiary)' }}>
            命令造成的改动不在检查点里，可用 Git 查看。
          </span>
        )}
        <button type="button" className="c-hint-chip" style={{ marginTop: 10 }} onClick={onRefresh}>
          刷新
        </button>
      </div>
    )
  }

  const gitFiles = files.filter((f) => f.source !== 'session')
  const sessionFiles = files.filter((f) => f.source === 'session')

  return (
    <div className="c-change-list">
      <div className="c-change-list__meta">
        <div className="c-change-list__where">
          {snapshot?.workDir ? <div className="mono">{snapshot.workDir}</div> : <div>还没有工作目录</div>}
          <div className="c-change-list__flags">
            {snapshot?.isolated
              ? `隔离工作树${snapshot.worktreeBranch || snapshot.branch ? ` · ${snapshot.worktreeBranch || snapshot.branch}` : ''}`
              : snapshot?.isGit
                ? `${snapshot.branch ? `分支 ${snapshot.branch}` : 'git 仓库'}${snapshot.sharedCheckout ? ' · 共用这份检出' : ''}`
                : '不是 git 仓库'}
          </div>
        </div>
        <button type="button" className="c-hint-chip" onClick={onRefresh} disabled={loading}>
          {loading ? '刷新中' : '刷新'}
        </button>
      </div>
      {snapshot?.sharedCheckout && snapshot.isGit && (
        <div className="c-change-list__note">
          与其他会话共用这份检出，下面是这个目录里所有未提交改动，不限本会话。
        </div>
      )}
      {error && <div className="c-change-list__note">{error}</div>}
      {gitFiles.length > 0 && (
        <ChangeGroup
          title="未提交改动"
          hint="相对当前检出的 HEAD，与 /diff 使用同一份工作区数据"
          files={gitFiles}
          open={open}
          onToggle={(path) => setOpen((prev) => ({ ...prev, [path]: !prev[path] }))}
        />
      )}
      {sessionFiles.length > 0 && (
        <ChangeGroup
          title="本会话文件工具改动"
          hint={snapshot?.isGit ? '已提交或不在上面未提交列表里的检查点对比，与 /diff 相同' : '与 /diff 相同，相对第一次改之前的内容'}
          files={sessionFiles}
          open={open}
          onToggle={(path) => setOpen((prev) => ({ ...prev, [path]: !prev[path] }))}
        />
      )}
      {snapshot?.shellWarn && !snapshot.isGit && (
        <div className="c-change-list__note">命令改的文件不在检查点里，请用 Git 找回。</div>
      )}
    </div>
  )
}

function ChangeGroup({
  title,
  hint,
  files,
  open,
  onToggle,
}: {
  title: string
  hint: string
  files: SessionChangeFile[]
  open: Record<string, boolean>
  onToggle: (path: string) => void
}) {
  return (
    <div className="c-change-group">
      <div className="c-change-group__head">
        <span>{title}</span>
        <span className="c-inspector__count">{files.length}</span>
      </div>
      <div className="c-change-group__hint">{hint}</div>
      {files.map((f) => {
        const expanded = !!open[f.path]
        const stat =
          f.binary ? '二进制' : f.add || f.del ? `+${f.add ?? 0}/-${f.del ?? 0}` : ''
        return (
          <section key={`${f.source}:${f.path}`} className="c-change-file" data-file-change={f.path}>
            <button
              type="button"
              className="c-change-file__head"
              aria-expanded={expanded}
              onClick={() => onToggle(f.path)}
            >
              <span className="mono c-change-file__path">{f.path}</span>
              <span className="c-change-file__meta">
                {changeStatusLabel(f)}
                {stat ? ` · ${stat}` : ''}
                {f.truncated ? ' · 已截断' : ''}
              </span>
            </button>
            {expanded && (
              f.binary && !f.diff ? (
                <div className="c-change-file__empty">二进制文件，未展开文本 diff。</div>
              ) : f.diff ? (
                <DiffBlock text={f.diff} />
              ) : (
                <div className="c-change-file__empty">这个文件目前没有可展示的 diff。</div>
              )
            )}
          </section>
        )
      })}
    </div>
  )
}

function DiffBlock({ text }: { text: string }) {
  const lines = text.split('\n').slice(0, 400)
  const hidden = text.split('\n').length - lines.length
  return (
    <pre className="mono c-change-diff">
      {lines.map((line, i) => {
        const add = line.startsWith('+') && !line.startsWith('+++')
        const del = line.startsWith('-') && !line.startsWith('---')
        const cls = add ? 'is-add' : del ? 'is-del' : undefined
        return (
          <div key={`${i}:${line.slice(0, 24)}`} className={cls}>
            {line || ' '}
          </div>
        )
      })}
      {hidden > 0 && <div className="is-more">…还有 {hidden} 行未展开</div>}
    </pre>
  )
}

export type InspectorTab = Tab
