import { useEffect, useState } from 'react'
import type { AgentView, ApprovalView } from '../mygo'
import { toastInfo } from './Toast'

/**
 * 写操作审批卡。
 *
 * 为什么必须是模态：写文件、跑命令是唯一会让用户「看不懂结果」的操作。
 * 把它塞进某个侧栏，用户切走后会以为 agent 卡住了。模态至少保证
 * 有人看见这张卡，并且知道允许之后会发生什么。
 */
export default function ApprovalModal({
  items,
  agents,
  onDecide,
  open = true,
}: {
  items: ApprovalView[]
  agents?: AgentView[]
  onDecide: (id: string, allow: boolean, remember: boolean, project?: boolean) => Promise<void>
  /** 顶部待审批数点击后打开队列；默认打开，保留「审批到达即弹窗」的现有行为 */
  open?: boolean
}) {
  const item = items[0]
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const requester = agents?.find((a) => a.id === item?.agentId)
  // 优先用后端填好的根会话；没有时再沿 parentId 上溯，兼容旧事件。
  let isSub = !!(item?.parentId || (item?.rootAgentId && item.rootAgentId !== item.agentId) || requester?.parentId)
  let rootName = item?.rootAgentName || requester?.name || item?.agentName || item?.agentId || ''
  if (!item?.rootAgentId && requester) {
    let cur: AgentView | undefined = requester
    for (let i = 0; i < 3 && cur?.parentId; i++) {
      cur = agents?.find((a) => a.id === cur!.parentId)
    }
    if (cur && cur.id !== requester.id) {
      isSub = true
      rootName = cur.name
    }
  } else if (item?.rootAgentName) {
    rootName = item.rootAgentName
  }

  useEffect(() => {
    setBusy(false)
    setErr('')
  }, [item?.id])

  if (!open || !item) return null

  const canProject = !!item.root
  const rememberLabel = isSub ? '本子会话允许' : '本会话允许'

  const decide = async (allow: boolean, remember: boolean, project = false) => {
    setBusy(true)
    setErr('')
    try {
      await onDecide(item.id, allow, remember, project)
      toastInfo(describeDecision(allow, remember, project, item))
    } catch (e) {
      setErr(e instanceof Error && e.message ? e.message : '审批没有送达后端，请重试')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="c-approval-dialog" role="dialog" aria-modal="true" aria-label="写操作审批">
      <div className="c-approval-dialog__panel">
        <div className="c-approval-dialog__head">
          <div className="c-approval-dialog__head-row">
            <span className="c-approval-dialog__title">需要你的批准</span>
            <span className="c-badge c-badge--warning" style={{ fontSize: 'var(--text-xs)' }}>
              {item.tool}
            </span>
            {items.length > 1 && (
              <span className="c-approval-dialog__queue">还有 {items.length - 1} 个在排队</span>
            )}
          </div>
          <div className="c-approval-dialog__who">
            {isSub ? (
              <>
                <span className="c-badge c-badge--warning">子会话</span>
                {item.agentName || item.agentId} 申请 · 属于主会话 {rootName}
              </>
            ) : (
              <>{item.agentName || item.agentId} 想执行一次写操作</>
            )}
          </div>
          {item.why && <div className="c-approval-dialog__why">{item.why}</div>}
        </div>

        <div className="c-approval-dialog__body">
          <div className="c-approval-dialog__op">{item.title || item.tool}</div>
          {item.detail && <pre className="mono c-approval-dialog__pre">{item.detail}</pre>}

          {item.diff ? (
            <div>
              <div className="c-approval-dialog__diff-label">改动预览</div>
              <DiffView diff={item.diff} />
            </div>
          ) : (
            <div className="c-approval-dialog__hint">
              {item.tool === 'bash'
                ? '这条命令没有文件 diff，执行结果会写进审计日志。'
                : '这次操作没有可显示的 diff。'}
            </div>
          )}

          {err && (
            <div role="alert" className="c-approval-dialog__error">
              {err}
            </div>
          )}
        </div>

        <div className="c-approval-dialog__foot">
          <span className="c-approval-dialog__note">
            允许一次只放行这一次；{rememberLabel}只对「{item.tool}
            」生效，删除该会话后失效。
            {canProject
              ? '本项目总是允许会写入这个工作区的放行清单，换会话也还在。'
              : ''}
          </span>
          <button
            type="button"
            className="c-btn c-btn--ghost c-btn--sm"
            disabled={busy}
            onClick={() => void decide(false, false)}
          >
            拒绝
          </button>
          <button
            type="button"
            className="c-btn c-btn--secondary c-btn--sm"
            disabled={busy}
            onClick={() => void decide(true, false)}
          >
            允许一次
          </button>
          <button
            type="button"
            className="c-btn c-btn--primary c-btn--sm"
            disabled={busy}
            onClick={() => void decide(true, true)}
          >
            {busy ? '提交中…' : rememberLabel}
          </button>
          {canProject && (
            <button
              type="button"
              className="c-btn c-btn--secondary c-btn--sm"
              disabled={busy}
              onClick={() => void decide(true, false, true)}
            >
              本项目总是允许
            </button>
          )}
        </div>
      </div>
    </div>
  )
}

function describeDecision(allow: boolean, remember: boolean, project: boolean, item: ApprovalView) {
  const what = [item.tool, item.title].filter(Boolean).join(' ')
  if (!allow) return `已拒绝 · ${what}`
  if (project) return `已允许，本项目总是允许 · ${what}`
  if (remember) return `已允许并记住（本会话） · ${what}`
  return `已允许一次 · ${what}`
}

function DiffView({ diff }: { diff: string }) {
  const lines = diff.split('\n').slice(0, 400)
  return (
    <pre className="mono c-approval-dialog__diff">
      {lines.map((line, i) => {
        const add = line.startsWith('+') && !line.startsWith('+++')
        const del = line.startsWith('-') && !line.startsWith('---')
        const cls = add ? 'c-approval-dialog__diff-add' : del ? 'c-approval-dialog__diff-del' : undefined
        return (
          <div key={`${i}:${line.slice(0, 12)}`} className={cls}>
            {line || ' '}
          </div>
        )
      })}
    </pre>
  )
}
