import assert from 'node:assert/strict'
import { mergeOlderMessages, oldestViewIndex } from './message.ts'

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

console.log('history page ok')
