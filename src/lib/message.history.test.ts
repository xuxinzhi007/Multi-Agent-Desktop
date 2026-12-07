import assert from 'node:assert/strict'
import { mergeLatestMessages, mergeOlderMessages, oldestViewIndex } from './message.ts'

const tail = [
  { role: 'user', content: '新的', viewIndex: 20 },
  { role: 'assistant', content: '回复', viewIndex: 21 },
]
const older = [
  { role: 'user', content: '早的', viewIndex: 18 },
  { role: 'user', content: '新的', viewIndex: 20 },
]
const merged = mergeOlderMessages(older, tail)
assert.equal(merged.length, 3)
assert.equal(merged[0].viewIndex, 18)
assert.equal(oldestViewIndex(merged), 18)
assert.equal(mergeOlderMessages(older, merged).length, 3)

const local = [
  { role: 'user', content: '早的', viewIndex: 18 },
  { role: 'user', content: '旧尾', viewIndex: 20 },
  { role: 'user', content: '还没发出去', timestamp: 9 },
]
const latest = [
  { role: 'user', content: '旧尾', viewIndex: 20 },
  { role: 'assistant', content: '执行端上的回复', viewIndex: 21 },
]
const caught = mergeLatestMessages(local, latest)
assert.equal(caught.map((m) => m.content).join('|'), '早的|旧尾|执行端上的回复|还没发出去')

console.log('history page ok')
