import { deepEqual, ok, throws } from 'node:assert/strict'
import { test } from 'node:test'

import { driveGroups, memberGroup, QUERIES, readLevels, WORDS } from './search-fixture.ts'

test('the drive counts are increasing', () => {
  deepEqual(readLevels(), [1, 10, 200])
  deepEqual(readLevels(''), [1, 10, 200])
  deepEqual(readLevels('3'), [3])
  for (const raw of ['0', '-1', '10,1', '5,5', '1,,2', '1.5', 'many']) throws(() => readLevels(raw), /SEARCH_LEVELS/)
})

test('the members are grouped by drive count, the last ones on the big drive', () => {
  deepEqual([0, 1, 2, 3, 4, 5].map(i => memberGroup(i, [1, 10], 2)), [
    { drives: 1, group: '1' }, { drives: 1, group: '1' }, { drives: 10, group: '10' }, { drives: 10, group: '10' },
    { drives: 0, group: 'big' }, { drives: 0, group: 'big' }])
})

test('each group gets as many drives as its count', () => {
  deepEqual(driveGroups(0, [1, 3]), ['1', '3'])
  deepEqual(driveGroups(1, [1, 3]), ['3'])
  for (const level of [1, 3]) {
    deepEqual([0, 1, 2].filter(drive => driveGroups(drive, [1, 3]).includes(String(level))).length, level)
  }
})

test('every query matches a word of the file names', () => {
  for (const query of QUERIES) ok(WORDS.some(word => word.startsWith(query)), query)
})
