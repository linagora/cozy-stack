import { deepEqual, equal, match, ok } from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import {
  chmodSync, copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test, type TestContext } from 'node:test'
import { fileURLToPath } from 'node:url'

import { mixedCapacityEnvelope } from './result-envelope.ts'

const harness = fileURLToPath(new URL('../../', import.meta.url))

// Plays one step from $FAKE_STEPS/<step>.*: setup failure before the producer,
// a delay, a graceful stop that logs each SIGTERM, the report it leaves and the
// producer's own exit, which make turns into 2.
const fakeMake = `#!/usr/bin/env bash
FAKE_STEPS="$(dirname "$0")/../steps"
target=$1 id= record= load_target=
for arg in "$@"; do
  case $arg in
    CAPACITY_RUN_ID=* | EXECUTION_ID=*) id=\${arg#*=} ;;
    RECORD_EXIT=*) record=\${arg#*=} ;;
    LOAD_TARGET=*) load_target=\${arg#*=} ;;
  esac
done
[[ " $* " != *" seed-domain-suffix "* ]] || exit 0
case $target in
  upload-capacity | shared-drive-ramp | org-drive-fanout | mixed-capacity) suffix=$target ;;
  *) suffix= ;;
esac
if [[ -n $suffix && -n \${DEV_TEST_SENTINEL:-} ]]; then echo "$DEV_TEST_SENTINEL" >> "$FAKE_STEPS/sentinel"; fi
echo "$target" >> "$FAKE_STEPS/targets"
echo "$*" >> "$FAKE_STEPS/commands"
if [[ $load_target == local && -n \${SEED_CLOUDERY_TOKEN_FILE:-} ]]; then exit 2; fi
# Runners take the shared DEV lock on DEV, as the Makefile does.
[ -z "$suffix" ] || [ "$load_target" != dev ] || bash campaigns/lib/shared-dev-lock.sh "$DEV_LOCK_FILE" true || exit 2
step=\${id#*-}
play=$FAKE_STEPS/\${step:-$target}
[ ! -e "$play.setup-fails" ] || exit 2
[ ! -e "$play.sleep" ] || sleep "$(cat "$play.sleep")"
if [ -e "$play.graceful" ]; then
  trap 'echo TERM >> "$play.terms"' TERM
  sleep 30 & wait $!
  # make can exit as soon as it receives TERM while its producer still cleans up.
  (
    sleep 2
    if [[ $load_target == dev ]]; then
      if flock -n "$DEV_LOCK_FILE" true; then echo "DEV unlocked during cleanup"; else echo "DEV locked during cleanup"; fi
      if compgen -G 'data/results/campaigns/*/summary.md' >/dev/null; then echo "summarized before cleanup"; fi
    fi
  ) &
  exit 143
fi
[ ! -e "$play.json" ] || cp "$play.json" "data/results/$id-$suffix.json"
code=$(cat "$play.exit" 2>/dev/null || echo 0)
[ -z "$suffix" ] || $record sh -c "exit $code"
[ "$code" = 0 ] || exit 2
`

type Play = { exit?: number, graceful?: boolean, report?: object, setupFails?: boolean, sleep?: number }
type Run = {
  code: number | null, commands: string[], log: string, signals: (step: string) => number, steps: string[][], summary: string,
  targets: string[],
}
type Interrupt = { after: string, delayMs: number, signal?: NodeJS.Signals | 'close-pane' }
// campaign runs a real definition instead; during runs once the named step has started.
type Options = { dispatch?: boolean | 'local', campaign?: string, env?: Record<string, string>, during?: { after: string, run: (tmuxSocket: string) => void } }

async function runCampaign(
  t: TestContext, definition: string, plays: Record<string, Play>, interrupt?: Interrupt, options: Options = {},
): Promise<Run> {
  const root = mkdtempSync(join(tmpdir(), 'run-campaign-'))
  const tmuxSocket = join(root, 'tmux.sock')
  t.after(() => {
    if (options.dispatch) spawnSync('tmux', ['-S', tmuxSocket, 'kill-server'])
    rmSync(root, { recursive: true, force: true })
  })
  const [dir, bin, steps] = [options.dispatch ? 'harness #{session_name}' : 'harness', 'bin', 'steps'].map(name => join(root, name)) as [string, string, string]
  mkdirSync(join(dir, 'campaigns', 'lib'), { recursive: true })
  mkdirSync(join(dir, 'data', 'results'), { recursive: true })
  mkdirSync(bin)
  mkdirSync(steps)
  for (const file of ['run-campaign.sh', 'lib/record-exit.sh', 'lib/shared-dev-lock.sh', 'lib/actions-campaign.py', 'lib/supervise-campaign.py', 'capacity.sh', 'smoke.sh', 'dev-load.sh']) {
    copyFileSync(join(harness, 'campaigns', file), join(dir, 'campaigns', file))
  }
  // A copy, not a link: the summary only runs when invoked by its real path.
  cpSync(join(harness, 'src'), join(dir, 'src'), { recursive: true })
  symlinkSync(join(harness, 'node_modules'), join(dir, 'node_modules'))
  writeFileSync(join(dir, 'campaigns', 'scenario.sh'), `campaign() {\n${definition}\n}\n`)
  const versionProbe = `#!/bin/bash
case "$*" in
  *' https://fixture.example/version') printf '{"version":"%s"}\\n' "\${FAKE_STACK_VERSION:-pkg-build-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}" ;;
  *) exit 22 ;;
esac
`
  for (const [name, body] of [['make', fakeMake], ['docker', '#!/bin/sh\nexit 0\n'], ['curl', versionProbe]]) {
    writeFileSync(join(bin, name!), body!)
    chmodSync(join(bin, name!), 0o700)
  }
  for (const [step, play] of Object.entries(plays)) {
    if (play.report) writeFileSync(join(steps, `${step}.json`), JSON.stringify(play.report))
    if (play.exit !== undefined) writeFileSync(join(steps, `${step}.exit`), String(play.exit))
    if (play.sleep !== undefined) writeFileSync(join(steps, `${step}.sleep`), String(play.sleep))
    if (play.setupFails) writeFileSync(join(steps, `${step}.setup-fails`), '')
    if (play.graceful) writeFileSync(join(steps, `${step}.graceful`), '')
  }

  const args = options.dispatch ? ['campaigns/lib/actions-campaign.py'] : ['campaigns/run-campaign.sh', options.campaign ?? 'scenario']
  if (options.dispatch === 'local') args.push('--local')
  if (options.dispatch) {
    const server = spawnSync('tmux', ['-S', tmuxSocket, '-f', '/dev/null', 'new-session', '-d'], {
      env: { HOME: root, PATH: process.env.PATH }, encoding: 'utf8',
    })
    equal(server.status, 0, server.error?.message ?? server.stderr)
    mkdirSync(join(root, '.config/cozy-load'), { recursive: true })
    writeFileSync(join(root, '.config/cozy-load/dev.env'), 'DEV_LOAD_STEPS=mixed-capacity\nSEED_CLOUDERY_TOKEN_FILE=private-dev-path\n')
  }
  const child = spawn(options.dispatch ? 'python3' : 'bash', args, {
    timeout: options.dispatch ? 35_000 : 0,
    cwd: dir, env: { ...process.env, HOME: root, PATH: `${bin}:${process.env.PATH}`,
      ...(options.dispatch && { TMUX: `${tmuxSocket},0,0` }), ...options.env },
  })
  let log = ''
  let interrupting = false
  let during = options.during
  child.stdout.on('data', (chunk: Buffer) => {
    log += chunk
    if (during && log.includes(`START ${during.after}`)) {
      during.run(tmuxSocket)
      during = undefined
    }
    if (interrupt === undefined || interrupting || !log.includes(`START ${interrupt.after}`)) return
    interrupting = true
    setTimeout(() => {
      if (interrupt.signal === 'close-pane') {
        const session = spawnSync('tmux', ['-S', tmuxSocket, 'list-sessions', '-F', '#{session_name}'], { encoding: 'utf8' })
          .stdout.split('\n').find(name => name.startsWith('cozy-load-'))
        ok(session)
        equal(spawnSync('tmux', ['-S', tmuxSocket, 'kill-session', '-t', session]).status, 0)
      } else child.kill(interrupt.signal ?? 'SIGTERM')
    }, interrupt.delayMs)
  })
  child.stderr.on('data', (chunk: Buffer) => { log += chunk })
  const code = await new Promise<number | null>(done => child.on('close', done))

  const runs = join(dir, 'data', 'results', 'campaigns')
  ok(existsSync(runs), log)
  const [run] = readdirSync(runs)
  ok(run, log)
  const read = (name: string): string => {
    try { return readFileSync(join(runs, run, name), 'utf8') } catch { return '' }
  }
  const lines = (name: string): string[] => {
    try { return readFileSync(join(steps, name), 'utf8').split('\n').filter(Boolean) } catch { return [] }
  }
  if (options.dispatch) {
    equal(statSync(join(runs, run, 'run.log')).mode & 0o777, 0o600)
    if (options.env?.DEV_TEST_SENTINEL) deepEqual(lines('sentinel'), [options.env.DEV_TEST_SENTINEL])
  }
  return {
    code,
    commands: lines('commands'),
    log,
    signals: (step: string): number => {
      try {
        return readFileSync(join(steps, `${step}.terms`), 'utf8').split('\n').filter(Boolean).length
      } catch {
        return 0
      }
    },
    steps: read('steps.tsv').trim().split('\n').filter(Boolean).map(line => line.split('\t')),
    summary: read('summary.md'),
    targets: lines('targets'),
  }
}

const upload = { attempts: [{ cleanup_rate: 1, consistency_rate: 1 }], maximum_concurrent_uploads: 48,
  result_bound: 'exact', status: 'completed' }
const ramp = (bound: 'bracket' | 'lower_bound') => ({ levels: [], max_sustained_level: 8,
  result_bound: bound, status: 'completed' })
const fanout = { capacity: { kind: 'bracket', lower: 2, max: null, upper_exclusive: 4 }, points: [], status: 'failed' }
// The mixed search has no legacy classification: only its envelope gives a verdict.
const mixedSearch = { levels: [{ rate: 2, status: 'passed', correctness: { complete: true },
  cleanup: { cleaned: [], remaining: [] } }], max_sustained_rate: 2, first_failed_rate: null,
result_bound: 'lower_bound', status: 'completed', correctness_failures: [], outcome: 0, load_target: 'local' }
const mixed = { ...mixedSearch, result: mixedCapacityEnvelope(mixedSearch, { interrupted: false,
  versions: { harness: 'test', stack: 'test' }, topology: 'single-host', start: '2026-10-27T10:00:00Z',
  end: '2026-10-27T10:01:00Z' }) }
const producers = `upload_capacity upload FILE_SIZE=1M
shared_drive_ramp ramp CAPACITY_START=8 CAPACITY_MAX=16
org_drive_fanout fanout CAPACITY_START=2 CAPACITY_MAX=4`
const producerExits = (run: Run): string[] => run.steps.map(step => step[6] ?? '')

test('a campaign whose steps all completed exits 0', async t => {
  const run = await runCampaign(t, producers, {
    fanout: { exit: 0, report: { ...fanout, capacity: { kind: 'lower_bound', lower: 4 }, status: 'passed' } },
    ramp: { exit: 0, report: ramp('lower_bound') },
    upload: { exit: 0, report: upload },
  })
  equal(run.code, 0, run.log)
  match(run.summary, /- Outcome: 0 \(completed\)/)
  deepEqual(producerExits(run), ['0', '0', '0'])
})

test('a valid capacity bracket from every producer still exits 0', async t => {
  // k6 exits 99 when the ramp stops on mostly failed requests: expected overload.
  const run = await runCampaign(t, producers, {
    fanout: { exit: 0, report: fanout },
    ramp: { exit: 99, report: ramp('bracket') },
    upload: { exit: 0, report: upload },
  })
  equal(run.code, 0, run.log)
  deepEqual(run.steps.map(step => step[5]), ['0', '2', '0'], 'make still reports the k6 exit as 2')
  deepEqual(producerExits(run), ['0', '99', '0'])
})

test('a correctness failure exits 1 even when later steps complete', async t => {
  const corrupt = { ...upload, attempts: [{ cleanup_rate: 1, consistency_rate: 1 }, { cleanup_rate: 1, consistency_rate: 0.5 }] }
  const run = await runCampaign(t, producers, {
    fanout: { exit: 0, report: fanout },
    ramp: { exit: 0, report: ramp('lower_bound') },
    upload: { exit: 1, report: corrupt },
  })
  equal(run.code, 1, run.log)
  match(run.summary, /\| upload \| .* \| 1: uploaded content did not match after download \|/)
})

test('a step without a report leaves the campaign inconclusive', async t => {
  const run = await runCampaign(t, 'org_drive_fanout fanout', { fanout: { exit: 2 } })
  equal(run.code, 2, run.log)
  match(run.summary, /\| fanout \| no result file \(exit 2\) \| 2: no result file \(exit 2\) \|/)
})

test('a cleanup failure is inconclusive, never success', async t => {
  const run = await runCampaign(t, 'shared_drive_ramp ramp', { ramp: { exit: 99, report: {
    failure_reason: 'test-directory cleanup failed', levels: [], max_sustained_level: null,
    result_bound: 'inconclusive', status: 'infrastructure_failure',
  } } })
  equal(run.code, 2, run.log)
  match(run.summary, /2: test-directory cleanup failed/)
})

test('a correctness failure with a failed cleanup exits 1 and keeps both reasons', async t => {
  const run = await runCampaign(t, 'upload_capacity upload', { upload: { exit: 1, report: {
    attempts: [{ cleanup_rate: 1, consistency_rate: 0.5 }, { cleanup_rate: 0, consistency_rate: 1 }],
    failure_reason: 'test-directory cleanup failed', status: 'infrastructure_failure',
  } } })
  equal(run.code, 1, run.log)
  match(run.summary, /1: uploaded content did not match after download; test-directory cleanup failed/)
})

test('an early setup failure keeps the campaign inconclusive after a successful final step', async t => {
  const run = await runCampaign(t, 'upload_capacity upload\norg_drive_fanout fanout', {
    fanout: { exit: 0, report: fanout },
    upload: { setupFails: true },
  })
  equal(run.code, 2, run.log)
  deepEqual(producerExits(run), ['', '0'], 'the upload producer never ran')
  match(run.summary, /\| upload \| no result file \(exit 2\) \| 2: no result file \(exit 2\) \|/)
})

test('an interruption stops the running step once, skips the rest and still summarizes', async t => {
  for (const [moment, delayMs] of [['while it starts', 0], ['while it runs', 1500]] as const) {
    await t.test(moment, async t => {
      const started = Date.now()
      const run = await runCampaign(t, 'upload_capacity upload\norg_drive_fanout fanout', {
        fanout: { exit: 0, report: fanout },
        upload: { graceful: true },
      }, { after: 'upload', delayMs })
      equal(run.code, 2, run.log)
      ok(Date.now() - started < 20_000, 'the step was stopped, not waited for')
      equal(run.signals('upload'), 1, 'a second signal would abort a graceful stop')
      deepEqual(run.steps.map(step => [step[0], step[5]]), [['upload', '143']])
      match(run.log, /SKIP fanout: campaign interrupted/)
      match(run.summary, /- Outcome: 2 \(inconclusive\)\n- Interrupted by SIGTERM/)
    })
  }
})

const lockScript = join(harness, 'campaigns', 'lib', 'shared-dev-lock.sh')
const hasFlock = () => spawnSync('sh', ['-c', 'command -v flock']).status === 0

const hasDispatchTools = () => process.platform === 'linux' && hasFlock()
  && spawnSync('tmux', ['-V']).status === 0
  && spawnSync('python3', ['-c', 'import os, socket; socket.send_fds; os.close(os.pidfd_open(os.getpid()))']).status === 0
const dispatchPrerequisites = 'requires Linux pidfds, Python 3.9+, tmux and flock'

test('the empty dispatch checks the existing server and starts no scenario', { timeout: 25_000 }, t => {
  if (!hasDispatchTools()) return t.skip(dispatchPrerequisites)
  const dir = mkdtempSync(join(tmpdir(), 'actions-check-'))
  const socket = join(dir, 'tmux.sock')
  t.after(() => {
    spawnSync('tmux', ['-S', socket, 'kill-server'])
    rmSync(dir, { recursive: true, force: true })
  })
  const lib = join(dir, 'campaigns/lib')
  mkdirSync(lib, { recursive: true })
  for (const file of ['actions-campaign.py', 'supervise-campaign.py']) copyFileSync(join(harness, 'campaigns/lib', file), join(lib, file))
  writeFileSync(join(dir, 'campaigns/run-campaign.sh'), 'touch unexpected-scenario')
  const check = () => spawnSync('python3', [join(lib, 'actions-campaign.py'), '--check'], {
    cwd: dir, env: { ...process.env, HOME: dir, TMUX: `${socket},0,0` }, encoding: 'utf8', timeout: 10_000,
  })
  const missing = check()
  equal(missing.status, 2, missing.stderr)
  match(missing.stderr, /Load launcher:/)
  equal(spawnSync('tmux', ['-S', socket, '-f', '/dev/null', 'new-session', '-d']).status, 0)
  const connected = check()
  equal(connected.status, 0, connected.stderr)
  ok(!readdirSync(dir).includes('unexpected-scenario'))
})

test('the Actions launcher exits with the campaign status', { timeout: 60_000 }, async t => {
  if (!hasDispatchTools()) return t.skip(dispatchPrerequisites)
  const dir = mkdtempSync(join(tmpdir(), 'actions-status-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  for (const exit of [0, 1, 2]) {
    const report = { ...upload, attempts: [{ cleanup_rate: 1, consistency_rate: exit === 1 ? 0 : 1 }] }
    const sentinel = 'private-dispatch-fixture'
    let inspected = false
    const result = await runCampaign(t, '', { 'upload-capacity': exit === 2 ? { exit } : { exit, report } },
      undefined, { dispatch: true, env: {
        DEV_LOAD_PROFILE: 'smoke', DEV_LOAD_STEPS: 'upload-capacity', DEV_LOCK_FILE: join(dir, 'lock'),
        EXPECTED_STACK_SHA: 'a'.repeat(40), DEV_INSTANCE: 'fixture.example', 'DEV_BAD-NAME': 'ignored', DEV_TEST_SENTINEL: sentinel,
      }, during: { after: 'upload-capacity', run: socket => {
        for (const args of [['show-environment', '-g'], ['list-panes', '-a', '-F', '#{pane_start_command}']]) {
          const seen = spawnSync('tmux', ['-S', socket, ...args], { encoding: 'utf8' })
          equal(seen.status, 0, seen.stderr)
          ok(!seen.stdout.includes(sentinel))
          if (args[0] === 'list-panes') match(seen.stdout, /--worker/)
        }
        inspected = true
      } } })
    ok(inspected)
    equal(result.code, exit, result.log)
    ok(!result.log.includes('DEV_BAD-NAME'), result.log)
    deepEqual(result.targets, ['install', 'upload-capacity'])
  }
})

test('cozy-up requires the running CI image to report the requested revision', t => {
  const dir = mkdtempSync(join(tmpdir(), 'ci-stack-version-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const sha = 'a'.repeat(40)
  writeFileSync(join(dir, 'docker'), `#!/bin/sh
echo "$*" >> commands
case "$*" in *"exec -T cozy-stack cozy-stack -c /cozy-config/cozy.yaml version") echo "$RUNNING_VERSION";; esac
`, { mode: 0o700 })
  const start = (version: string, image = ['COZY_STACK_IMAGE=twake-drive-load-cozy-stack:ci-master', `EXPECTED_STACK_SHA=${sha}`]) =>
    spawnSync('make', ['-f', join(harness, 'Makefile'), 'cozy-up', ...image],
      { cwd: dir, env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, RUNNING_VERSION: version }, encoding: 'utf8' })
  // Without the CI image, Compose builds the bundled Stack and nothing checks its version.
  equal(start(sha, []).status, 0)
  match(readFileSync(join(dir, 'commands'), 'utf8'), /^compose .*up -d --build --wait[^\n]*\n$/)
  rmSync(join(dir, 'commands'))
  equal(start(sha).status, 0)
  const mismatch = start('docker-build')
  equal(mismatch.status, 2)
  match(mismatch.stdout, /Could not verify the running Stack revision/)
  match(readFileSync(join(dir, 'commands'), 'utf8'), /up -d --no-build --wait/)
})

test('a local dispatch uses the CI image and only prepares the selected shared-drive scenario', async t => {
  if (!hasDispatchTools()) return t.skip(dispatchPrerequisites)
  const dir = mkdtempSync(join(tmpdir(), 'local-dispatch-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const env = {
    DEV_LOAD_PROFILE: 'capacity', DEV_LOAD_STEPS: 'shared-drive-ramp', DEV_LOCK_FILE: join(dir, 'lock'),
    COZY_STACK_IMAGE: 'twake-drive-load-cozy-stack:ci-master', EXPECTED_STACK_SHA: 'b'.repeat(40),
    SEED_CLOUDERY_TOKEN_FILE: 'runner-dev-path', GITHUB_STEP_SUMMARY: join(dir, 'summary'),
    DEV_LOAD_GRAFANA_URL: 'https://grafana.example',
  }
  const run = await runCampaign(t, '', { 'shared-drive-ramp': { report: ramp('lower_bound') } }, undefined,
    { dispatch: 'local', env })
  equal(run.code, 0, run.log)
  deepEqual(run.targets, ['install', 'cozy-prepare', 'seed-org', 'shared-drive-ramp', 'seed-org-cleanup'])
  match(run.commands[1]!, /COZY_STACK_IMAGE=twake-drive-load-cozy-stack:ci-master/)
  match(run.commands[2]!, /SEED_USERS=2 /)
  match(run.commands[3]!, /LOAD_TARGET=local/)
  match(readFileSync(env.GITHUB_STEP_SUMMARY, 'utf8'), /var-env=local/)
  const failed = await runCampaign(t, '', { 'cozy-prepare': { setupFails: true } }, undefined, { dispatch: 'local', env })
  equal(failed.code, 2, failed.log)
  deepEqual(failed.targets, ['install', 'cozy-prepare'])
})

test('a local capacity campaign skips the scenarios of a failed seed and still removes interrupted fixtures', async t => {
  const plays = { 'upload-capacity': { exit: 0, report: upload }, 'mixed-capacity': { exit: 0, report: mixed } }
  const failed = await runCampaign(t, '', { ...plays, 'seed-org': { setupFails: true } }, undefined, { campaign: 'capacity' })
  equal(failed.code, 2, failed.log)
  deepEqual(failed.targets, ['cozy-prepare', 'upload-capacity', 'seed-org', 'seed-org-cleanup', 'seed-scale',
    'mixed-capacity', 'seed-scale-cleanup'])
  const interrupted = await runCampaign(t, '', { ...plays, 'shared-drive-ramp': { graceful: true } },
    { after: 'shared-drive-ramp', delayMs: 1500 }, { campaign: 'capacity' })
  equal(interrupted.code, 2, interrupted.log)
  deepEqual(interrupted.targets, ['cozy-prepare', 'upload-capacity', 'seed-org', 'shared-drive-ramp', 'seed-org-cleanup'])
  equal(interrupted.signals('shared-drive-ramp'), 1)
  match(interrupted.log, /SKIP org-drive-fanout: campaign interrupted/)
})

test('losing the Actions shell or tmux pane stops the active producer under the DEV lock', { timeout: 60_000 }, async t => {
  if (!hasDispatchTools()) return t.skip(dispatchPrerequisites)
  const dir = mkdtempSync(join(tmpdir(), 'actions-stop-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  for (const signal of ['SIGINT', 'SIGKILL', 'close-pane'] as const) {
    const lock = join(dir, signal)
    const result = await runCampaign(t, '', { 'upload-capacity': { graceful: true } },
      { after: 'upload-capacity', delayMs: 200, signal }, { dispatch: true, env: {
        DEV_LOAD_PROFILE: 'smoke', DEV_LOAD_STEPS: 'upload-capacity shared-drive-ramp', DEV_LOCK_FILE: lock,
        EXPECTED_STACK_SHA: 'a'.repeat(40), DEV_INSTANCE: 'fixture.example',
      } })
    equal(result.signals('upload-capacity'), 1, result.log)
    deepEqual(result.targets, ['install', 'upload-capacity'])
    match(result.log, /DEV locked during cleanup/)
    ok(!result.log.includes('summarized before cleanup'), result.log)
    match(result.summary, /Interrupted by SIGTERM/)
    equal(spawnSync('flock', ['-n', lock, 'true']).status, 0)
  }
})

test('a stuck producer and its detached child stop before the supervisor releases the DEV lock', { timeout: 20_000 }, t => {
  if (!hasDispatchTools()) return t.skip(dispatchPrerequisites)
  const dir = mkdtempSync(join(tmpdir(), 'actions-deadline-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  mkdirSync(join(dir, 'campaigns'))
  writeFileSync(join(dir, 'campaigns/run-campaign.sh'), `trap '' TERM
echo "$COZY_LOAD_CAMPAIGN" > campaign-id
setsid sleep 15 &
echo $! > detached-pid
wait`)
  writeFileSync(join(dir, 'docker'), `#!/bin/sh
set -eu
case "$1" in
  ps)
    test "$4" = "label=io.cozy.load.campaign=$(cat campaign-id)"
    if ! test -f stopped; then echo run-container; fi ;;
  rm)
    test "$2 $3" = "-f run-container"
    if flock -n lock true || kill -0 "$(cat detached-pid)" 2>/dev/null; then exit 1; fi
    touch stopped ;;
  *) exit 1 ;;
esac`, { mode: 0o700 })
  const driver = `import fcntl, os, runpy, sys
os.dup2(os.open("lock", os.O_CREAT | os.O_RDWR, 0o600), 9)
fcntl.flock(9, fcntl.LOCK_EX)
reader, writer = os.pipe()
os.dup2(reader, 0)
sys.exit(runpy.run_path(sys.argv[1])["supervise"](False, runtime=1, grace=0.2))`
  const run = spawnSync('python3', ['-c', driver, join(harness, 'campaigns/lib/supervise-campaign.py')], {
    cwd: dir, env: { ...process.env, PATH: `${dir}:${process.env.PATH}` }, encoding: 'utf8', timeout: 10_000,
  })
  equal(run.status, 2, run.error?.message ?? run.stderr)
  ok(readdirSync(dir).includes('stopped'), run.stderr)
  equal(spawnSync('flock', ['-n', join(dir, 'lock'), 'true']).status, 0)
})

test('DEV dispatch checks the deployed version before starting the selected steps', async t => {
  if (!hasFlock()) return t.skip('flock is not installed')
  const dir = mkdtempSync(join(tmpdir(), 'dev-dispatch-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const env = {
    LOAD_TARGET: 'dev', DEV_LOCK_FILE: join(dir, 'lock'), DEV_LOAD_STEPS: 'shared-drive-ramp',
    DEV_LOAD_PROFILE: 'smoke', EXPECTED_STACK_SHA: 'a'.repeat(40), DEV_INSTANCE: 'fixture.example',
    GITHUB_STEP_SUMMARY: join(dir, 'job-summary.md'),
  }
  const run = await runCampaign(t, '', { 'shared-drive-ramp': { report: ramp('lower_bound') } },
    undefined, { campaign: 'dev-load', env })
  equal(run.code, 0, run.log)
  deepEqual(run.targets, ['shared-drive-ramp'])
  match(run.commands[0]!, /CAPACITY_MAX=2/)
  match(run.commands[0]!, /MAX_VUS=96/)
  match(readFileSync(env.GITHUB_STEP_SUMMARY, 'utf8'), /shared-drive-ramp \| completed/)

  const unidentified = await runCampaign(t, '', {}, undefined, {
    campaign: 'dev-load', env: { ...env, FAKE_STACK_VERSION: 'docker-build' },
  })
  deepEqual(unidentified.targets, [])
  match(unidentified.log, /DEV did not report a full commit SHA/)

  const stopped = await runCampaign(t, '', { 'upload-capacity': { exit: 2 } }, undefined, {
    campaign: 'dev-load', env: { ...env, DEV_LOAD_STEPS: 'upload-capacity mixed-capacity', MIXED_DOMAIN: env.DEV_INSTANCE },
  })
  deepEqual(stopped.targets, ['upload-capacity'])
  match(readFileSync(env.GITHUB_STEP_SUMMARY, 'utf8'), /upload-capacity \| inconclusive[^\n]*\n\| mixed-capacity \| Not run \| \|/)

  const refusals: [Record<string, string>, RegExp][] = [
    [{ EXPECTED_STACK_SHA: 'b'.repeat(40) }, /DEV reported a different Stack revision/],
    [{ DEV_LOAD_STEPS: '' }, /Select at least one DEV step/],
    [{ DEV_LOAD_STEPS: 'unknown' }, /Unknown step: unknown/],
    [{ LOAD_TARGET: 'local' }, /The VM-local campaign needs the CI-built Stack image/],
    [{ DEV_INSTANCE: '' }, /DEV fixture hostname is missing or invalid/],
    [{ DEV_LOAD_STEPS: 'shared-drive-ramp mixed-capacity', MIXED_DOMAIN: 'other.example' }, /Could not read the deployed Stack version/],
  ]
  for (const [change, reason] of refusals) {
    const refused = await runCampaign(t, '', {}, undefined, { campaign: 'dev-load', env: { ...env, ...change } })
    equal(refused.code, 2, refused.log)
    deepEqual(refused.targets, [])
    match(refused.log, reason)
  }
  match(readFileSync(env.GITHUB_STEP_SUMMARY, 'utf8'), /Could not read the deployed Stack version/)

  const manifest = join(dir, 'orgs.json')
  const org = { role: 'organization', fqdn: env.DEV_INSTANCE }
  for (const organizations of [[], [org], [org, org]]) {
    writeFileSync(manifest, JSON.stringify({ instances: [{ role: 'member' }, ...organizations] }))
    const result = await runCampaign(t, '', { 'org-drive-fanout': { report: fanout } }, undefined, {
      campaign: 'dev-load', env: { ...env, DEV_LOAD_STEPS: 'org-drive-fanout', SEED_CLOUDERY_MANIFEST: manifest },
    })
    if (organizations.length === 1) {
      equal(result.code, 0, result.log)
      deepEqual(result.targets, ['org-drive-fanout'])
    } else {
      equal(result.code, 2, result.log)
      deepEqual(result.targets, [])
      match(result.log, /fixture manifest with exactly one organization/)
    }
  }
})

test('a shared DEV campaign stops after a failed or inconclusive step', async t => {
  if (!hasFlock()) return t.skip('flock is not installed')
  for (const step of ['upload-capacity', 'shared-drive-ramp']) {
    for (const exit of [1, 2]) await t.test(`${step} exits ${exit}`, async t => {
      const dir = mkdtempSync(join(tmpdir(), 'dev-campaign-stop-'))
      t.after(() => rmSync(dir, { recursive: true, force: true }))
      const run = await runCampaign(t, '', {
        'upload-capacity': { exit: 0, report: upload },
        [step]: { exit, report: exit === 1
          ? (step === 'upload-capacity'
            ? { ...upload, attempts: [{ cleanup_rate: 1, consistency_rate: 0 }] }
            : { ...ramp('bracket'), max_sustained_level: 0 })
          : { status: 'infrastructure_failure', failure_reason: 'cleanup unverified' } },
      }, undefined, { campaign: 'capacity', env: { LOAD_TARGET: 'dev', DEV_LOCK_FILE: join(dir, 'shared-dev.lock') } })
      equal(run.code, exit, run.log)
      match(run.log, new RegExp(`SKIP .*: ${step} did not complete on shared DEV`))
      deepEqual(run.targets, step === 'upload-capacity'
        ? ['upload-capacity'] : ['upload-capacity', 'shared-drive-ramp'])
    })
  }
})

// The value make uses: the last assignment on its command line.
const setting = (command: string | undefined, name: string): string | undefined =>
  command?.split(' ').filter(arg => arg.startsWith(`${name}=`)).at(-1)?.slice(name.length + 1)

test('smoke and capacity run every runner on their own ladders, locally on one organization fixture', async t => {
  const plays = {
    'upload-capacity': { exit: 0, report: upload },
    'shared-drive-ramp': { exit: 0, report: ramp('lower_bound') },
    'org-drive-fanout': { exit: 0, report: { ...fanout, capacity: { kind: 'lower_bound', lower: 4 }, status: 'passed' } },
    'mixed-capacity': { exit: 0, report: mixed },
  }
  // Locally the capacity ladders go past the VM's limits; shared DEV keeps them within its budgets.
  for (const [campaign, uploads, levels, batches, members, rates, devLevels] of [
    ['smoke', '2', '2', '2', '2', '2', '2'],
    ['capacity', undefined, '64', '256', '256', '32', '16'],
  ] as const) {
    const run = await runCampaign(t, '', plays, undefined, { campaign })
    equal(run.code, 0, run.log)
    // Locally, the bundled Stack is prepared before any runner, and the organization removed after the last.
    deepEqual(run.targets, ['cozy-prepare', 'upload-capacity', 'seed-org', 'shared-drive-ramp', 'org-drive-fanout',
      'seed-org-cleanup', 'seed-scale', 'mixed-capacity', 'seed-scale-cleanup'])
    deepEqual([setting(run.commands[1], 'LOAD_TARGET'), setting(run.commands[1], 'FILE_SIZE'),
      setting(run.commands[1], 'CAPACITY_MAX'), setting(run.commands[3], 'CAPACITY_MAX'),
      setting(run.commands[2], 'SEED_USERS'), setting(run.commands[4], 'CAPACITY_MAX')],
    ['local', '100K', uploads, levels, members, batches])
    const org = setting(run.commands[2], 'SEED_DOMAIN')!
    match(org, /^seed-[a-f0-9]{32}\./)
    deepEqual([setting(run.commands[3], 'ACTORS_DOMAIN'), setting(run.commands[4], 'FANOUT_ORG_DOMAIN'),
      setting(run.commands[5], 'SEED_DOMAIN')], [org, org, org])
    // The mixed search gets its own tree fixture, removed after it.
    const tree = setting(run.commands[6], 'SEED_DOMAIN')!
    match(tree, /^seed-[a-f0-9]{32}\./)
    ok(tree !== org)
    deepEqual([setting(run.commands[6], 'SEED_PROFILE'), setting(run.commands[7], 'MIXED_DOMAIN'),
      setting(run.commands[7], 'CAPACITY_MAX'), setting(run.commands[8], 'SEED_DOMAIN')], ['tree', tree, rates, tree])
    if (!hasFlock()) continue
    // On shared DEV, the agreed budgets apply and a smoke ladder stays below them.
    const dev = await runCampaign(t, '', plays, undefined, { campaign, env: {
      LOAD_TARGET: 'dev', DEV_LOCK_FILE: join(mkdtempSync(join(tmpdir(), 'dev-campaign-')), 'shared-dev.lock') } })
    equal(dev.code, 0, dev.log)
    deepEqual(dev.targets, ['upload-capacity', 'shared-drive-ramp', 'org-drive-fanout', 'mixed-capacity'])
    deepEqual(dev.commands.map(command => setting(command, 'LOAD_TARGET')), ['dev', 'dev', 'dev', 'dev'])
    deepEqual([setting(dev.commands[0], 'MAX_VUS'), setting(dev.commands[0], 'CAPACITY_MAX'),
      setting(dev.commands[0], 'MAX_UPLOAD_BYTES'), setting(dev.commands[1], 'CAPACITY_MAX'),
      setting(dev.commands[2], 'CAPACITY_MAX'), setting(dev.commands[3], 'CAPACITY_MAX'), setting(dev.commands[3], 'MAX_VUS')],
    ['128', uploads, '2560M', devLevels, devLevels, devLevels, '129'])
  }
})

test('a shared DEV campaign holds the lock once, through steps that reuse it', async t => {
  if (!hasFlock()) return t.skip('flock is not installed')
  const lock = join(mkdtempSync(join(tmpdir(), 'dev-campaign-')), 'shared-dev.lock')
  let outside: number | null = null
  const run = await runCampaign(t, producers, {
    fanout: { exit: 0, report: { ...fanout, capacity: { kind: 'lower_bound', lower: 4 }, status: 'passed' } },
    ramp: { exit: 0, report: ramp('lower_bound') },
    upload: { exit: 0, report: upload, sleep: 1 },
  }, undefined, {
    env: { LOAD_TARGET: 'dev', DEV_LOCK_FILE: lock },
    // Another run, even with the variable set, cannot borrow the campaign's lock.
    during: { after: 'upload', run: () => {
      outside = spawnSync('bash', [lockScript, lock, 'true'], { env: { ...process.env, DEV_LOCK_HELD: lock } }).status
    } },
  })
  equal(run.code, 0, run.log)
  equal(outside, 2)
  deepEqual(run.targets, ['upload-capacity', 'shared-drive-ramp', 'org-drive-fanout'])
  match(run.summary, /- Outcome: 0 \(completed\)\n- Topology: shared-dev\n.*\n- Limits: not measured on shared DEV/)
})

test('a shared DEV campaign does not start while another run holds the lock', async t => {
  if (!hasFlock()) return t.skip('flock is not installed')
  const lock = join(mkdtempSync(join(tmpdir(), 'dev-campaign-')), 'shared-dev.lock')
  const holder = spawn('bash', [lockScript, lock, 'sh', '-c', 'echo held; sleep 30'])
  t.after(() => holder.kill())
  await new Promise(resolve => holder.stdout.once('data', resolve))
  const summary = join(tmpdir(), `busy-${process.pid}-${Date.now()}.md`)
  t.after(() => rmSync(summary, { force: true }))
  const run = await runCampaign(t, '', {}, undefined, { campaign: 'dev-load', env: {
    DEV_LOAD_PROFILE: 'smoke', LOAD_TARGET: 'dev', DEV_LOCK_FILE: lock, GITHUB_STEP_SUMMARY: summary,
  } })
  equal(readFileSync(summary, 'utf8').trim(), 'Shared load runner is busy. Retry when the current run finishes.')
  equal(run.code, 2, run.log)
  match(run.log, /Shared load runner is busy/)
  deepEqual(run.targets, [])
})
