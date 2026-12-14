#!/usr/bin/env bash
# Runs the campaign defined in campaigns/<name>.sh and keeps everything about
# the run in data/results/campaigns/<run id>-<name>/: run.log, stats.log,
# environment.txt, steps.tsv, and summary.md.
#
# Exits 0 when every step completed in its declared mode, 1 on a proven
# correctness failure, 2 when the run is inconclusive (README, Campaigns).
#
# Usage: make campaign CAMPAIGN=smoke|capacity [LOAD_TARGET=dev]
set -uo pipefail

HARNESS_DIR=$(cd "$(dirname "$0")/.." && pwd)
CAMPAIGN=${1:?usage: run-campaign.sh <campaign>}
DEFINITION="$HARNESS_DIR/campaigns/$CAMPAIGN.sh"

lock_dev() {
  export DEV_LOCK_FILE=${DEV_LOCK_FILE:-/tmp/cozy-load-shared-dev.lock}
  command -v flock > /dev/null || { echo "flock is required to share DEV" >&2; exit 2; }
  if [[ ${2:-} != --locked-dispatch || ! /dev/fd/9 -ef $DEV_LOCK_FILE ]]; then
    exec 9>> "$DEV_LOCK_FILE" || exit 2
  fi
  if ! flock -n 9; then
    echo "Shared load runner is busy: another run holds $DEV_LOCK_FILE" >&2
    if [ "$CAMPAIGN" = dev-load ] && [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
      echo 'Shared load runner is busy. Retry when the current run finishes.' >> "$GITHUB_STEP_SUMMARY"
    fi
    exit 2
  fi
  export DEV_LOCK_HELD=$DEV_LOCK_FILE
}

if [[ ${2:-} == --watch-dispatch ]]; then
  if [[ ${3:-dev} == dev && -f "$HOME/.config/cozy-load/dev.env" ]]; then
    set -a
    # shellcheck source=/dev/null
    source "$HOME/.config/cozy-load/dev.env" < /dev/null || exit 2
    set +a
  fi
  # Dispatch settings take precedence over the VM fixture defaults.
  # A closed control socket before the blank record means GitHub already cancelled.
  while :; do
    IFS= read -r -d '' setting || exit 2
    [[ -n $setting ]] || break
    declare -x -- "$setting"
  done
  export LOAD_TARGET=${3:-dev}
  if [[ $LOAD_TARGET == local && -z ${COMPOSE_FILE:-} && -f "$HOME/load-vm/compose.vm.yaml" ]]; then
    export COMPOSE_FILE="compose.yaml:$HOME/load-vm/compose.vm.yaml"
  fi
  lock_dev "$@"
  exec python3 "$HARNESS_DIR/campaigns/lib/supervise-campaign.py"
fi

if [ ! -f "$DEFINITION" ] || [ "$CAMPAIGN" = run-campaign ]; then
  echo "Unknown campaign '$CAMPAIGN'. Available: $(cd "$HARNESS_DIR/campaigns" && ls *.sh | grep -v '^run-campaign' | sed 's/\.sh$//' | tr '\n' ' ')" >&2
  exit 2
fi
case ${LOAD_TARGET:=local} in
  local) SHARED_DEV= ;;
  dev) SHARED_DEV=1 ;;
  *) echo "LOAD_TARGET must be local or dev" >&2; exit 2 ;;
esac

cd "$HARNESS_DIR"
RUN_ID=$(date -u +%Y%m%dT%H%M%SZ)
RUN_DIR="data/results/campaigns/$RUN_ID-$CAMPAIGN"
mkdir -p "$RUN_DIR"
: > "$RUN_DIR/steps.tsv"
# tee outlives an interruption so the summary still reaches run.log.
exec > >(exec 9>&-; trap '' INT TERM; exec tee -a "$RUN_DIR/run.log") 2>&1

now() {
  date -u +%Y-%m-%dT%H:%M:%SZ
}

# CPU and memory limits as Docker applies them, after the stack is up.
effective_limits() {
  local service container values entries=()
  for service in cozy-stack couchdb; do
    container=$(docker compose --profile cozy ps -q "$service" 2>/dev/null)
    [ -n "$container" ] || continue
    values=$(docker inspect -f '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}}' "$container")
    entries+=("$(echo "$values" | awk -v s="$service" '{
      cpus = $1 == 0 ? "unlimited" : $1 / 1e9
      mem = $2 == 0 ? "unlimited" : sprintf("%.1fGiB", $2 / 1073741824)
      printf "%s cpus=%s memory=%s", s, cpus, mem
    }')")
  done
  local IFS=';'
  echo "${entries[*]:-stack not running}"
}

# Container CPU and memory every 10s: shows whether k6 or the stack
# saturated first on a single host.
record_resources() {
  while :; do
    echo "--- $(now) load $(cut -d' ' -f1-3 /proc/loadavg 2>/dev/null || uptime)"
    docker stats --no-stream --format '{{.Name}} cpu={{.CPUPerc}} mem={{.MemUsage}}'
    sleep 10
  done
}

record_resources 9>&- > "$RUN_DIR/stats.log" 2>&1 &
STATS_PID=$!
FINISHED=
on_exit() {
  local status=$?
  kill "$STATS_PID" 2>/dev/null
  # An abort before the summary (an unset variable in a definition) is
  # inconclusive, never a correctness failure.
  [ -n "$FINISHED" ] || exit 2
  exit "$status"
}
trap on_exit EXIT

# A signal stops the running step's whole process group and skips the
# remaining steps but the fixture cleanups, which run to their end within the
# dispatch's grace; the summary still runs and reports the run inconclusive.
INTERRUPTED=
trap 'INTERRUPTED=INT' INT
trap 'INTERRUPTED=TERM' TERM

{
  echo "campaign=$CAMPAIGN"
  echo "run_id=$RUN_ID"
  echo "topology=${LOAD_TOPOLOGY:-single-host}"
  echo "commit=$(git rev-parse --short HEAD 2>/dev/null) $(git log -1 --format=%s 2>/dev/null)"
  echo "host=$(hostname) cpus=$(getconf _NPROCESSORS_ONLN 2>/dev/null)"
  echo "configured_limits=COZY_STACK_CPUS=${COZY_STACK_CPUS:-} COZY_STACK_MEMORY=${COZY_STACK_MEMORY:-} COUCHDB_CPUS=${COUCHDB_CPUS:-} COUCHDB_MEMORY=${COUCHDB_MEMORY:-}"
} > "$RUN_DIR/environment.txt"

# Locally, a failed step skips only the steps that need it (capacity.sh). On
# shared DEV, a step that did not complete skips the rest, so a failing target
# takes no more load. Each step is recorded in steps.tsv for the summary, with
# make's exit and the producer's own exit (empty when the producer never ran).
STOPPED_BY=
run_step() {
  local name=$1 kind=$2 id=$3 started pid status= code signalled= producer exit_file
  shift 3
  if [ -n "$INTERRUPTED" ] && [ "$kind" != cleanup ]; then
    echo "=== $(now) SKIP $name: campaign interrupted"
    return 2
  fi
  if [ -n "$STOPPED_BY" ]; then
    echo "=== $(now) SKIP $name: $STOPPED_BY did not complete on shared DEV"
    return 2
  fi
  exit_file="$RUN_DIR/$name.exit"
  started=$(now)
  echo "=== $started START $name"
  # Its own process group lets an interruption reach the whole step; no step
  # reads the terminal from the background.
  set -m
  # On the command line, the campaign's target outranks any LOAD_TARGET in .env.
  (
    # make may exit on TERM before its producer has stopped k6. Keep the step
    # alive until the last producer closes its output, including during cleanup.
    set +m
    trap ':' INT TERM
    if [[ $CAMPAIGN == dev-load && $LOAD_TARGET == local ]]; then
      set -- "$@" SEED_CLOUDERY_TOKEN_FILE= "COZY_STACK_IMAGE=$COZY_STACK_IMAGE" "EXPECTED_STACK_SHA=$EXPECTED_STACK_SHA"
    fi
    make "$@" LOAD_TARGET="$LOAD_TARGET" RECORD_EXIT="bash campaigns/lib/record-exit.sh $exit_file" 2>&1 |
      (trap '' INT TERM; exec cat)
  ) < /dev/null &
  pid=$!
  set +m
  # A stopped cleanup would leave its fixture behind.
  [ "$kind" != cleanup ] || signalled=1
  # wait also returns when a trapped signal arrives.
  until [ -n "$status" ]; do
    if [ -n "$INTERRUPTED" ] && [ -z "$signalled" ]; then
      # One signal, once the step had time to start: a signal reaching it
      # before make runs is lost, and a second one aborts k6's graceful stop.
      sleep 1
      kill -TERM -- "-$pid" 2>/dev/null
      signalled=1
    fi
    wait "$pid"
    code=$?
    kill -0 "$pid" 2>/dev/null || status=$code
  done
  producer=$(cat "$exit_file" 2>/dev/null)
  rm -f "$exit_file"
  echo "=== $(now) END $name exit=$status${producer:+ producer_exit=$producer}"
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$name" "$kind" "$id" "$started" "$(now)" "$status" "$producer" >> "$RUN_DIR/steps.tsv"
  [ "${producer:-$status}" = 0 ] || [ "${SHARED_DEV:-}" != 1 ] || STOPPED_BY=$name
  return "$status"
}

upload_capacity() {
  local name=$1
  shift
  run_step "$name" upload-capacity "$RUN_ID-$name" upload-capacity CAPACITY_RUN_ID="$RUN_ID-$name" "$@"
}

shared_drive_ramp() {
  local name=$1
  shift
  run_step "$name" shared-drive-ramp "$RUN_ID-$name" shared-drive-ramp EXECUTION_ID="$RUN_ID-$name" "$@"
}

org_drive_fanout() {
  local name=$1
  shift
  run_step "$name" org-drive-fanout "$RUN_ID-$name" org-drive-fanout EXECUTION_ID="$RUN_ID-$name" "$@"
}

mixed_capacity() {
  local name=$1
  shift
  run_step "$name" mixed-capacity "$RUN_ID-$name" mixed-capacity EXECUTION_ID="$RUN_ID-$name" "$@"
}

echo "Campaign $CAMPAIGN, run $RUN_ID, directory $RUN_DIR"
# shellcheck source=/dev/null
source "$DEFINITION"
# A shared DEV campaign holds the shared DEV lock once, through every step and its cleanup: steps
# inherit descriptor 9 and reuse it. The log and stats processes close it.
if [ "${SHARED_DEV:-}" = 1 ]; then
  lock_dev "$@"
  # The local Stack's topology and limits say nothing about shared DEV; later keys win.
  echo "topology=shared-dev" >> "$RUN_DIR/environment.txt"
fi
campaign

if [ "${SHARED_DEV:-}" = 1 ]; then
  echo "limits=not measured on shared DEV" >> "$RUN_DIR/environment.txt"
else
  echo "limits=$(effective_limits)" >> "$RUN_DIR/environment.txt"
fi
[ -z "$INTERRUPTED" ] || echo "interrupted=$INTERRUPTED" >> "$RUN_DIR/environment.txt"
./node_modules/.bin/tsx src/scripts/campaign-summary.ts "$RUN_DIR"
outcome=$?
[ -s "$RUN_DIR/summary.md" ] || outcome=2
echo "Campaign directory: $RUN_DIR"
FINISHED=1
case $outcome in
  0 | 1 | 2) exit "$outcome" ;;
  *) exit 2 ;;
esac
