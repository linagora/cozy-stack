import { doesNotMatch, equal, match } from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

const cwd = fileURLToPath(new URL('../../', import.meta.url))

test('Make passes the members of the search load test to k6 as environment, never on the command line', () => {
  const result = spawnSync('make', ['-n', 'search-load-run'],
    { cwd, env: { ...process.env, SEARCH_USERS: '[{"token":"secret-token"}]' }, encoding: 'utf8' })
  equal(result.status, 0, result.stderr)
  match(result.stdout, /-e SEARCH_USERS\s/)
  doesNotMatch(result.stdout, /secret-token/)
})
