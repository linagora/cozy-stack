import { check, sleep } from 'k6'
import http from 'k6/http'
import { Trend } from 'k6/metrics'
import type { Options } from 'k6/options'

import { parseDurationToMs } from '../lib/duration.ts'
import { parseHosts, parsePositiveIntegerEnv } from '../lib/env.ts'
import { QUERIES } from '../lib/search-fixture.ts'

// Searches as members of 1, 10 or 200 drives, or of the big drive of many folders (search-load.ts
// prepares them and passes their tokens in SEARCH_USERS), one group after another, at a fixed arrival
// rate; arrivals do not wait for slow responses. The CPU of OpenSearch and of the Stack is sampled
// meanwhile.

// group is the drive count, or big.
interface User { url: string, token: string, group: string }

const executionId = __ENV.EXECUTION_ID || 'search'
const users: User[] = JSON.parse(__ENV.SEARCH_USERS || '[]')
if (!users.length) throw new Error('SEARCH_USERS is empty: run make search-load, which passes the members')
const groups = [...new Set(users.map((u) => u.group))]
const rate = parsePositiveIntegerEnv(__ENV, 'SEARCH_RATE', 5)
const durationMs = parseDurationToMs(__ENV.SEARCH_DURATION || '1m')
const maxVus = parsePositiveIntegerEnv(__ENV, 'SEARCH_MAX_VUS', 50)
// The last searches of a group end before the next group starts.
const slotMs = durationMs + 5_000
if (groups.length * slotMs > 25 * 60_000) {
  throw new Error(`SEARCH_DURATION is too long for ${groups.length} groups: the members' tokens are valid for 30 minutes`)
}

export const opensearchCPU = new Trend('search_opensearch_cpu_percent')
export const stackCPU = new Trend('search_stack_cpu_percent')

export const options: Options = {
  hosts: parseHosts(__ENV.ACTOR_HOSTS),
  scenarios: {
    ...Object.fromEntries(groups.map((group, i) => [`drives_${group}`, {
      executor: 'constant-arrival-rate',
      startTime: `${i * slotMs}ms`,
      rate,
      timeUnit: '1s',
      duration: `${durationMs}ms`,
      preAllocatedVUs: Math.min(maxVus, rate * 2),
      maxVUs: maxVus,
      exec: 'search',
      env: { GROUP: group },
      tags: { drives: group },
    }])),
    ...Object.fromEntries(groups.map((group, i) => [`cpu_${group}`, {
      executor: 'constant-vus',
      startTime: `${i * slotMs}ms`,
      vus: 1,
      duration: `${durationMs}ms`,
      gracefulStop: '0s',
      exec: 'sampleCPU',
      tags: { cpu: group },
    }])),
  },
  thresholds: Object.fromEntries(groups.flatMap((group) => [
    [`checks{drives:${group}}`, [`rate>=${__ENV.MIN_SUCCESS_RATE || '0.99'}`]],
    // Always passing: they only keep a submetric per group in the summary.
    [`http_req_duration{drives:${group}}`, ['p(95)>=0']],
    [`http_req_failed{drives:${group}}`, ['rate>=0']],
    [`search_opensearch_cpu_percent{cpu:${group}}`, ['avg>=0']],
    [`search_stack_cpu_percent{cpu:${group}}`, ['avg>=0']],
  ])),
  summaryTrendStats: ['avg', 'min', 'med', 'max', 'p(90)', 'p(95)', 'p(99)', 'count'],
}

const pick = <T>(list: T[]): T => list[Math.floor(Math.random() * list.length)]!

export function search(): void {
  const user = pick(users.filter((u) => u.group === __ENV.GROUP))
  const res = http.post(`${user.url}/files/search?page[limit]=20`, JSON.stringify({ q: pick(QUERIES) }), {
    headers: { Authorization: `Bearer ${user.token}`, 'Content-Type': 'application/json' },
    tags: { name: 'POST /files/search' },
  })
  // Every member has files of its own for all the queries.
  check(res, { 'search found files': (r) => r.status === 200 && (r.json('data') as unknown[]).length > 0 })
}

function stackCPUSeconds(): number {
  const res = http.get('http://cozy-stack:6060/metrics', { tags: { name: 'stack metrics' } })
  return Number(/^process_cpu_seconds_total (\S+)/m.exec(String(res.body))?.[1])
}

export function sampleCPU(): void {
  const [before, start] = [stackCPUSeconds(), Date.now()]
  const res = http.get('http://opensearch:9200/_nodes/stats/process', { tags: { name: 'opensearch stats' } })
  const nodes = res.status === 200 ? Object.values(res.json('nodes') as Record<string, any>) : []
  for (const node of nodes) {
    if (typeof node?.process?.cpu?.percent === 'number') opensearchCPU.add(node.process.cpu.percent)
  }
  sleep(2)
  // Of one core, where OpenSearch's is of all of them.
  const percent = (stackCPUSeconds() - before) / (Date.now() - start) * 100_000
  if (!Number.isNaN(percent)) stackCPU.add(percent)
}

export function handleSummary(data: { metrics: Record<string, { values?: Record<string, number> }> }):
  Record<string, string> {
  const value = (metric: string, stat: string) => data.metrics[metric]?.values?.[stat]
  const cpu = (metric: string, group: string) => ({ avg: value(`${metric}{cpu:${group}}`, 'avg'),
    max: value(`${metric}{cpu:${group}}`, 'max') })
  const report = {
    rate_per_s: rate,
    duration_s: durationMs / 1000,
    levels: groups.map((drives) => ({
      drives,
      users: users.filter((u) => u.group === drives).length,
      searches: value(`http_req_duration{drives:${drives}}`, 'count') ?? 0,
      p50_ms: value(`http_req_duration{drives:${drives}}`, 'med'),
      p95_ms: value(`http_req_duration{drives:${drives}}`, 'p(95)'),
      error_rate: value(`http_req_failed{drives:${drives}}`, 'rate'),
      found_rate: value(`checks{drives:${drives}}`, 'rate'),
      opensearch_cpu_percent: cpu('search_opensearch_cpu_percent', drives),
      stack_cpu_percent: cpu('search_stack_cpu_percent', drives),
    })),
    dropped_iterations: value('dropped_iterations', 'count') ?? 0,
  }
  const ms = (v?: number) => (v === undefined ? 'n/a' : `${Math.round(v)}`)
  const lines = report.levels.map((l) => `  ${l.drives === 'big' ? 'the big drive' : `${l.drives} drive(s)`}, ` +
    `${l.users} user(s): ${l.searches} searches, ` +
    `p50 ${ms(l.p50_ms)} ms, p95 ${ms(l.p95_ms)} ms, errors ${l.error_rate ?? 'n/a'}, found ${l.found_rate ?? 'n/a'}, ` +
    `CPU of OpenSearch avg ${ms(l.opensearch_cpu_percent.avg)} % max ${ms(l.opensearch_cpu_percent.max)} %, ` +
    `of the Stack avg ${ms(l.stack_cpu_percent.avg)} % max ${ms(l.stack_cpu_percent.max)} % of a core`)
  return {
    stdout: ['', `Search load at ${rate} searches/s for ${report.duration_s} s per group`, ...lines,
      `  dropped iterations: ${report.dropped_iterations}`, ''].join('\n'),
    [`/results/${executionId}-search-load.json`]: `${JSON.stringify(report, null, 2)}\n`,
  }
}
