# Manual GitHub dispatch. run-campaign.sh holds the shared DEV lock during campaign().
# Only fixed messages may be published in the Actions summary.
refuse_dev_run() {
  echo "$1" >&2
  if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then echo "$1" >> "$GITHUB_STEP_SUMMARY"; fi
  exit 2
}

case ${DEV_LOAD_PROFILE:-} in smoke|capacity) ;; *) echo 'Select smoke or capacity' >&2; exit 2 ;; esac
CAMPAIGN=$DEV_LOAD_PROFILE source campaigns/capacity.sh

campaign() {
  local step domain version
  local -a steps domains
  read -ra steps <<< "${DEV_LOAD_STEPS:?Select at least one DEV step}"
  [[ ${#steps[@]} -gt 0 && ${EXPECTED_STACK_SHA:-} =~ ^[0-9a-f]{40}$ ]] || exit 2
  for step in "${steps[@]}"; do
    case "$step" in
      upload-capacity|shared-drive-ramp|org-drive-fanout|mixed-capacity) ;;
      *) echo "Unknown DEV step: $step" >&2; exit 2 ;;
    esac
  done
  printf 'requested_steps=%s\nload_target=%s\nstack_sha=%s\n' "${steps[*]}" "$LOAD_TARGET" "$EXPECTED_STACK_SHA" >> "$RUN_DIR/environment.txt"
  if [[ $LOAD_TARGET == local ]]; then
    [[ -n ${COZY_STACK_IMAGE:-} ]] || refuse_dev_run 'The VM-local campaign needs the CI-built Stack image.'
    run_local_steps "${steps[@]}"
    return
  fi
  [[ -z ${DEV_STACK_URL:-} ]] || refuse_dev_run 'Dispatch requires the public DEV fixture origins.'
  domains=()
  for step in "${steps[@]}"; do
    case "$step" in
      upload-capacity|shared-drive-ramp) domain=${DEV_INSTANCE:-} ;;
      mixed-capacity) domain=${MIXED_DOMAIN:-} ;;
      org-drive-fanout)
        domain=$(jq -er '[.instances[] | select(.role == "organization")] | select(length == 1) | .[0].fqdn | strings' \
          "${SEED_CLOUDERY_MANIFEST:-}") || refuse_dev_run 'DEV needs a fixture manifest with exactly one organization.'
        ;;
    esac
    domains+=("$domain")
  done
  for domain in "${domains[@]}"; do
    [[ $domain =~ ^[a-zA-Z0-9.-]+$ ]] || refuse_dev_run 'DEV fixture hostname is missing or invalid.'
    version=$(curl -fsS --connect-timeout 5 --max-time 15 "https://$domain/version" | jq -er '.version | strings') ||
      refuse_dev_run 'Could not read the deployed Stack version. No workload started.'
    if [[ ! $version =~ (^|-)[0-9a-f]{40}$ ]]; then
      refuse_dev_run 'DEV did not report a full commit SHA. Check the build version before retrying.'
    fi
    if [[ $version != "$EXPECTED_STACK_SHA" && $version != *-"$EXPECTED_STACK_SHA" ]]; then
      refuse_dev_run 'DEV reported a different Stack revision. No workload started.'
    fi
  done
  run_dev_steps "${steps[@]}"
}
