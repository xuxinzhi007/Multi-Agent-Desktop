/** 距底部小于该像素数时，视为仍在跟读最新输出。 */
export const STICK_BOTTOM_PX = 80

export function isNearBottom(
  el: { scrollHeight: number; scrollTop: number; clientHeight: number },
  slack = STICK_BOTTOM_PX,
): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight < slack
}

/**
 * 自动跟底规则（常见聊天/TUI 约定）：
 * - 用户本来就在底部附近：内容追加时继续跟随；
 * - 用户上翻之后：保持其位置，流式/工具更新不得重新钉住；
 * - 切到另一个会话，或刚发出一条用户消息：视为“看最新”，重新钉住。
 */
export function nextStickToBottom(input: {
  nearBottom: boolean
  agentChanged?: boolean
  userJustSent?: boolean
}): boolean {
  if (input.agentChanged || input.userJustSent) return true
  return input.nearBottom
}

/** 会话消息变长时，是否出现了新的用户消息（用于判断“刚发出”）。 */
export function transcriptAppendedUser(
  prevCount: number,
  messages: { role?: string }[] | undefined,
): boolean {
  const list = messages ?? []
  if (list.length <= prevCount) return false
  return list.slice(prevCount).some((m) => m.role === 'user')
}
