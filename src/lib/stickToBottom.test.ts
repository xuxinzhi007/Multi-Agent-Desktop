import assert from 'node:assert/strict'
import { isNearBottom, nextStickToBottom, transcriptAppendedUser } from './stickToBottom.ts'

assert.equal(isNearBottom({ scrollHeight: 1000, scrollTop: 930, clientHeight: 80 }), true)
assert.equal(isNearBottom({ scrollHeight: 1000, scrollTop: 800, clientHeight: 80 }), false)

assert.equal(nextStickToBottom({ nearBottom: true }), true, 'at bottom still follows')
assert.equal(nextStickToBottom({ nearBottom: false }), false, 'scrolled up must stay unpinned')
assert.equal(
  nextStickToBottom({ nearBottom: false, agentChanged: true }),
  true,
  'switching conversations jumps to latest',
)
assert.equal(
  nextStickToBottom({ nearBottom: false, userJustSent: true }),
  true,
  'sending a message jumps to latest',
)
assert.equal(
  nextStickToBottom({ nearBottom: false, agentChanged: false, userJustSent: false }),
  false,
  'streaming must not re-pin after the user scrolled up',
)

assert.equal(transcriptAppendedUser(2, [{ role: 'user' }, { role: 'assistant' }]), false)
assert.equal(
  transcriptAppendedUser(2, [{ role: 'user' }, { role: 'assistant' }, { role: 'user' }]),
  true,
)
assert.equal(
  transcriptAppendedUser(2, [{ role: 'user' }, { role: 'assistant' }, { role: 'tool' }]),
  false,
  'tool/assistant appends during a turn must not count as the user sending',
)

console.log('stickToBottom ok')
