import { useCallback, useEffect, useState, type CSSProperties } from 'react'
import { API, type Finding, type InspectSource, type Report } from '../mygo'
import { PageHeader, EmptyState } from './pages/pageKit'

const SEV: Record<string, { label: string; bg: string }> = {
  error: { label: '错误', bg: '#ffabab' },
  syntax: { label: '语法', bg: '#ffabab' },
  warning: { label: '警告', bg: '#f2f794' },
  weak: { label: '弱警告', bg: '#d8d8d8' },
  typo: { label: '拼写', bg: '#d0e4ff' },
}

export default function InspectPage() {
  const [path, setPath] = useState('')
  const [rep, setRep] = useState<Report | null>(null)
  const [err, setErr] = useState('')
  const [loading, setLoading] = useState(false)
  const [openCat, setOpenCat] = useState('')
  const [file, setFile] = useState('')
  const [src, setSrc] = useState<InspectSource | null>(null)
  const [hit, setHit] = useState<Finding | null>(null)

  const load = useCallback((p: string) => {
    setLoading(true)
    setErr('')
    API.projectInspect(p)
      .then((r) => {
        setRep(r)
        const cat = r.categories?.[0]
        setOpenCat(cat?.name || '')
        const first = cat?.files?.[0]
        setFile(first?.path || '')
        setHit(first?.findings?.[0] || null)
      })
      .catch((e) => {
        setRep(null)
        setErr(e instanceof Error ? e.message : String(e))
      })
      .finally(() => setLoading(false))
  }, [])

  useEffect(() => {
    load('')
  }, [load])

  useEffect(() => {
    if (!rep || !file || !hit) {
      setSrc(null)
      return
    }
    let dead = false
    API.projectInspectSource(rep.root, file, hit.line)
      .then((s) => {
        if (!dead) setSrc(s)
      })
      .catch(() => {
        if (!dead) setSrc(null)
      })
    return () => {
      dead = true
    }
  }, [rep, file, hit])

  const fileNode = rep?.categories.find((c) => c.name === openCat)?.files.find((f) => f.path === file)

  return (
    <div style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', minHeight: 0 }}>
      <PageHeader
        title="项目检查"
        badge={
          rep ? (
            <span style={{ color: 'var(--text-tertiary)', fontSize: 'var(--text-xs)' }}>
              {rep.errors} 错误 · {rep.warnings} 警告 · {rep.weak} 弱警告 · {rep.typos} 拼写
            </span>
          ) : null
        }
        right={
          <form
            onSubmit={(e) => {
              e.preventDefault()
              load(path)
            }}
            style={{ display: 'flex', gap: 6 }}
          >
            <input
              value={path}
              onChange={(e) => setPath(e.target.value)}
              placeholder=".inspect/goland.html"
              aria-label="检查导出路径"
              style={{
                width: 220,
                background: 'var(--bg-base)',
                color: 'var(--text-primary)',
                border: '1px solid var(--border-subtle)',
                borderRadius: 'var(--radius-sm)',
                padding: '4px 8px',
                font: 'inherit',
                fontSize: 'var(--text-xs)',
              }}
            />
            <button className="c-btn c-btn--secondary" type="submit">
              读取
            </button>
          </form>
        }
      />
      {loading && <p style={{ padding: 16, color: 'var(--text-tertiary)' }}>正在整理检查结果…</p>}
      {err && !rep && <EmptyState icon="⌕" title="还没有读到检查结果" hint={err} />}
      {rep && (
        <div style={{ flex: 1, minHeight: 0, display: 'grid', gridTemplateColumns: '240px 1fr 280px' }}>
          <aside style={{ overflow: 'auto', borderRight: '1px solid var(--border-subtle)', padding: '8px 0' }}>
            {(rep.categories ?? []).map((c) => (
              <div key={c.name}>
                <button
                  type="button"
                  onClick={() => {
                    setOpenCat(c.name)
                    const f = c.files[0]
                    setFile(f?.path || '')
                    setHit(f?.findings?.[0] || null)
                  }}
                  style={rowStyle(openCat === c.name)}
                >
                  <b>{c.name}</b>
                  <span style={{ marginLeft: 'auto', color: 'var(--text-tertiary)' }}>{c.files.length}</span>
                </button>
                {openCat === c.name &&
                  c.files.map((f) => (
                    <button
                      key={f.path}
                      type="button"
                      onClick={() => {
                        setFile(f.path)
                        setHit(f.findings[0] || null)
                      }}
                      style={{ ...rowStyle(file === f.path), paddingLeft: 18, fontWeight: 400 }}
                    >
                      <span style={{ overflow: 'hidden', textOverflow: 'ellipsis' }}>{f.path.split('/').pop()}</span>
                      <span style={{ marginLeft: 'auto', color: 'var(--text-tertiary)' }}>{f.findings.length}</span>
                    </button>
                  ))}
              </div>
            ))}
          </aside>
          <section style={{ overflow: 'auto', fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace', fontSize: 12, lineHeight: '18px' }}>
            <div style={{ padding: '8px 12px', color: 'var(--text-tertiary)' }}>{file}</div>
            {src?.lines.map((text, i) => {
              const n = src.start + i
              const marked = fileNode?.findings.some((d) => d.line === n)
              const current = hit?.line === n
              return (
                <div
                  key={n}
                  style={{
                    display: 'grid',
                    gridTemplateColumns: '48px 1fr',
                    background: current ? 'rgba(242,247,148,0.35)' : marked ? 'rgba(255,171,171,0.18)' : 'transparent',
                  }}
                >
                  <span style={{ textAlign: 'right', paddingRight: 8, color: 'var(--text-tertiary)' }}>{n}</span>
                  <code style={{ whiteSpace: 'pre' }}>{text || ' '}</code>
                </div>
              )
            })}
            {!src && <p style={{ padding: 16, color: 'var(--text-tertiary)' }}>这一条没有可读的源码窗口。</p>}
          </section>
          <aside style={{ overflow: 'auto', borderLeft: '1px solid var(--border-subtle)' }}>
            {fileNode?.findings.map((d, i) => {
              const sev = SEV[d.severity] || SEV.warning
              const on = hit === d
              return (
                <button
                  key={`${d.line}-${i}`}
                  type="button"
                  onClick={() => setHit(d)}
                  style={{
                    display: 'block',
                    width: '100%',
                    textAlign: 'left',
                    border: 'none',
                    borderBottom: '1px solid var(--border-subtle)',
                    background: on ? 'var(--bg-surface)' : 'transparent',
                    color: 'var(--text-primary)',
                    padding: '8px 10px',
                    cursor: 'pointer',
                    font: 'inherit',
                  }}
                >
                  <span style={{ background: sev.bg, color: '#1a1a1a', padding: '0 4px', fontSize: 11 }}>{sev.label}</span>
                  <span style={{ marginLeft: 6, color: 'var(--text-tertiary)', fontSize: 11 }}>:{d.line}</span>
                  <div style={{ marginTop: 4 }}>{d.message}</div>
                  {d.inspection && (
                    <div style={{ marginTop: 2, color: 'var(--text-tertiary)', fontSize: 11 }}>{d.inspection}</div>
                  )}
                </button>
              )
            })}
          </aside>
        </div>
      )}
    </div>
  )
}

function rowStyle(active: boolean): CSSProperties {
  return {
    display: 'flex',
    width: '100%',
    gap: 8,
    border: 'none',
    background: active ? 'var(--bg-surface)' : 'transparent',
    color: 'var(--text-primary)',
    padding: '4px 10px',
    cursor: 'pointer',
    font: 'inherit',
    fontSize: 'var(--text-xs)',
    textAlign: 'left',
  }
}
