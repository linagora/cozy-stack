#!/usr/bin/env bash
set -euo pipefail

run_shard() {
  local shard=$1
  echo "[shard $shard] starting"
  # The shards share the CPUs: web/sharings took up to 16 minutes.
  COZY_COUCHDB_URL="http://admin:password@localhost:$((5983 + shard))/" \
    scripts/go-test-shard.sh "$shard" -json -count=1 -timeout 20m 2>"go-tests-$shard.stderr" |
    tee "go-tests-$shard.json" |
    jq --unbuffered -Rr --arg shard "$shard" '
      fromjson? | select(.Test == null and (.Action | IN("start", "pass", "fail", "skip")))
      | "[shard \($shard)] \(.Action) \(.Package)"'
}

pids=()
for shard in 1 2 3 4; do
  run_shard "$shard" &
  pids[shard]=$!
done

status=0
for shard in "${!pids[@]}"; do
  rc=0
  wait "${pids[shard]}" || rc=$?
  [[ "$rc" == 0 ]] && continue
  status=1
  echo "::group::shard $shard exited with $rc"
  cat "go-tests-$shard.stderr"
  # On timeout, Go can report the failure only against the package.
  jq -jRn '
    [inputs | fromjson?] as $events
    | [$events[] | select(.Action == "fail") | .Package] as $failed
    | $events[]
    | select(.Action == "build-output" or (.Action == "output" and (.Package | IN($failed[]))))
    | .Output' "go-tests-$shard.json"
  echo "::endgroup::"
done
exit "$status"
