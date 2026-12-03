export type ShellRow = {
  id: string
  command: string
  at: number
  result?: { stdout: string; stderr: string; exitCode: number; timedOut?: boolean; canceled?: boolean }
  output?: string
}

export type ShellGroup =
  | { kind: 'cd'; path: string; count: number; ids: string[] }
  | {
      kind: 'cmd'
      id: string
      shown: string
      at: number
      pending: boolean
      exitCode?: number
      timedOut?: boolean
      canceled?: boolean
      output: string
      masked: boolean
    }

export type RoundMsg = {
  role: string
  content?: string
  reasoning?: string
  toolCalls?: readonly unknown[]
}

export type FoldedRound<T> = { item: T; sources: T[] }

/** 有正文的助手消息各自留在对话里。没有正文的工具回合只把思考并到下一句上。 */
export function foldAssistantTranscript<T extends RoundMsg>(messages: T[]): FoldedRound<T>[] {
  const out: FoldedRound<T>[] = []
  let pending: T[] = []
  let reasons: string[] = []

  const flushPending = () => {
    if (pending.length === 0) return
    out.push({
      item: { role: 'assistant', content: '', reasoning: reasons.join('\n\n') } as T,
      sources: pending.slice(),
    })
    pending = []
    reasons = []
  }

  for (const m of messages) {
    if (m.role === 'system') {
      const text = m.content || ''
      if (text.startsWith('运行错误：') || text.startsWith('插话：') || text.startsWith('上下文：')) {
        flushPending()
        out.push({ item: m, sources: [m] })
      }
      continue
    }
    if (m.role === 'tool') continue
    if (m.role === 'assistant' && !(m.content || '').trim()) {
      pending.push(m)
      if (m.reasoning) reasons.push(m.reasoning)
      continue
    }
    if (m.role === 'assistant') {
      const parts = reasons.filter((r) => r && !(m.reasoning || '').includes(r))
      if (m.reasoning) parts.push(m.reasoning)
      const reasoning = parts.join('\n\n')
      out.push({ item: reasoning ? { ...m, reasoning } : m, sources: [...pending, m] })
      pending = []
      reasons = []
      continue
    }
    flushPending()
    out.push({ item: m, sources: [m] })
  }
  flushPending()
  return out
}

export function redactCommand(input: string): string {
  let s = input.replace(/Bearer\s+[A-Za-z0-9._\-]+/gi, (m) => {
    const token = m.replace(/^Bearer\s+/i, '')
    return 'Bearer ••••' + token.slice(-4)
  })
  s = s.replace(/\bsk-[A-Za-z0-9._\-]+/g, (m) => 'sk-••••' + m.slice(-4))
  s = s.replace(/\bpt-[A-Za-z0-9._\-]+/g, (m) => 'pt-••••' + m.slice(-4))
  s = s.replace(/api_key=[^\s&]+/gi, (m) => {
    const v = m.slice(m.indexOf('=') + 1)
    return 'api_key=••••' + v.slice(-4)
  })
  return s
}

export function groupShellLogs(logs: ShellRow[]): ShellGroup[] {
  const out: ShellGroup[] = []
  for (const log of logs) {
    const cd = log.command.match(/^cd\s+(\S+)$/)
    const prev = out[out.length - 1]
    if (cd && prev && prev.kind === 'cd' && prev.path === cd[1]) {
      prev.count += 1
      prev.ids.push(log.id)
      continue
    }
    if (cd) {
      out.push({ kind: 'cd', path: cd[1], count: 1, ids: [log.id] })
      continue
    }
    const output = log.result
      ? redactCommand([log.result.stdout, log.result.stderr].filter(Boolean).join('\n').trimEnd())
      : redactCommand((log.output || '').trimEnd())
    out.push({
      kind: 'cmd',
      id: log.id,
      shown: redactCommand(log.command),
      at: log.at,
      pending: !log.result,
      exitCode: log.result?.exitCode,
      timedOut: !!log.result?.timedOut,
      canceled: !!log.result?.canceled,
      output,
      masked: redactCommand(log.command) !== log.command,
    })
  }
  return out
}
