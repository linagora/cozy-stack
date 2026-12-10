# Manual GitHub dispatch. run-campaign.sh holds the shared DEV lock during campaign().
[[ ${SHARED_DEV:-} == 1 ]] || { echo 'dev-load requires LOAD_TARGET=dev' >&2; exit 2; }
case ${DEV_LOAD_PROFILE:-} in smoke|capacity) ;; *) echo 'Select smoke or capacity' >&2; exit 2 ;; esac
CAMPAIGN=$DEV_LOAD_PROFILE source campaigns/capacity.sh

campaign() {
  local step domain version
  local -a steps domains
  read -ra steps <<< "${DEV_LOAD_SCENARIOS:?Select at least one DEV scenario}"
  [[ ${#steps[@]} -gt 0 && ${EXPECTED_STACK_SHA:-} =~ ^[0-9a-f]{40}$ ]] || exit 2
  [[ -z ${DEV_STACK_URL:-} ]] || { echo 'Dispatch requires the public DEV fixture origins' >&2; exit 2; }
  domains=()
  for step in "${steps[@]}"; do
    case "$step" in
      upload-capacity|shared-drive-ramp) domain=${DEV_INSTANCE:?Missing DEV_INSTANCE} ;;
      mixed-capacity) domain=${MIXED_DOMAIN:?Missing MIXED_DOMAIN} ;;
      org-drive-fanout)
        domain=$(jq -er '[.instances[] | select(.role == "organization")] | select(length == 1) | .[0].fqdn | strings' \
          "${SEED_CLOUDERY_MANIFEST:?Missing organization manifest}") || exit 2
        ;;
      *) echo "Unknown DEV scenario: $step" >&2; exit 2 ;;
    esac
    domains+=("$domain")
  done
  for domain in "${domains[@]}"; do
    [[ $domain =~ ^[a-zA-Z0-9.-]+$ ]] || exit 2
    version=$(curl -fsS --connect-timeout 5 --max-time 15 "https://$domain/version" | jq -er '.version | strings') || exit 2
    if [[ $version != "$EXPECTED_STACK_SHA" && $version != *-"$EXPECTED_STACK_SHA" ]]; then
      echo 'DEV is not running the requested Stack commit' >&2
      if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
        echo 'DEV reported a different Stack revision. No workload started.' >> "$GITHUB_STEP_SUMMARY"
      fi
      exit 2
    fi
  done
  dev_capacity "${steps[@]}"
}
