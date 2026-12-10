#!/usr/bin/env bash
# The Actions shell owns the write end of the service's stdin. Closing it tells
# the campaign to stop even if GitHub kills the whole runner process tree.
set -eu
trap 'exit 130' INT TERM
make install

# --pipe gives the service the private log file and the read end directly.
# systemd owns its processes, so the producers have time to stop k6 and clean up.
exec 3>&1
coproc CAMPAIGN {
  exec systemd-run --user --quiet --collect --wait --pipe --same-dir \
    --property=UMask=0077 --property=KillMode=mixed --property=TimeoutStopSec=15min --property=RuntimeMaxSec=180min \
    /bin/bash campaigns/run-campaign.sh dev-load --watch-dispatch >&3
}
client=$CAMPAIGN_PID
writer=${CAMPAIGN[1]}

# Pass harness settings privately, including fixtures exported in the runner's
# environment. The blank record starts the service. Keep the pipe open until exit.
while IFS= read -r name; do
  case $name in
    PATH|EXPECTED_STACK_SHA|GITHUB_STEP_SUMMARY|DEV_*|SEED_*|MIXED_*|FANOUT_*|CAPACITY_*|COZY_*|GRAFANA_URL|COMPOSE_*|DOCKER_*|SSL_CERT_*|HTTPS_PROXY|NO_PROXY)
      printf '%s\0' "$name=${!name}" >&"$writer" ;;
  esac
done < <(compgen -e)
printf '\0' >&"$writer"
wait "$client"
