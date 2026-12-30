# Every runner's capacity, the highest level it sustains, on the local Stack or on shared DEV
# (make campaign CAMPAIGN=capacity LOAD_TARGET=dev). smoke.sh runs the same steps on short ladders.
# Locally, members sizes the organization fixture when the fan-out runs: its largest batch. The ramp
# alone seeds only its writer and reader.
# Every ladder starts at 1 and doubles up to its CAPACITY_MAX (README, Capacity searches).
if [ "$CAMPAIGN" = smoke ]; then
  upload=(CAPACITY_MAX=2 BASELINE_ITERATIONS=4 CONFIRMATION_ITERATIONS=2)
  ramp=(CAPACITY_MAX=2 CAPACITY_HOLD=30s)
  fanout=(CAPACITY_MAX=2)
  members=2
  mixed=(CAPACITY_MAX=2 CAPACITY_HOLD=30s)
elif [ "${SHARED_DEV:-}" = 1 ]; then
  upload=(BASELINE_ITERATIONS=50 CONFIRMATION_ITERATIONS=20)
  ramp=(CAPACITY_MAX=16)
  fanout=(CAPACITY_MAX=16)
  mixed=(CAPACITY_MAX=16)
else
  # Past the limits seen on the load VM, so each search ends on a failing level.
  upload=(BASELINE_ITERATIONS=50 CONFIRMATION_ITERATIONS=20)
  ramp=(CAPACITY_MAX=64)
  # A batch may take up to its worker timeout, 5 minutes: a slow level without errors still passes.
  fanout=(CAPACITY_MAX=256 FANOUT_TIMEOUT_MS=300000)
  members=256
  mixed=(CAPACITY_MAX=32)
fi
# Shared DEV budgets, agreed with the DEV owner: raise them only with that agreement. The ladders come
# last, so a smoke ladder stays below them. DEV needs DEV_INSTANCE and the Cloudery token and manifest,
# and MIXED_DOMAIN and SEED_MANIFEST for the tree fixture (README, Shared DEV).
if [ "${SHARED_DEV:-}" = 1 ]; then
  upload=(MAX_VUS=128 MAX_UPLOAD_BYTES=2560M MAX_RUNTIME=90m UPLOAD_TIMEOUT=60s "${upload[@]}")
  ramp=(MAX_VUS=96 MAX_UPLOAD_BYTES=20M MAX_RUNTIME=10m "${ramp[@]}")
  fanout=(MAX_RUNTIME=30m "${fanout[@]}")
  # 8 VUs per workflow/s at 16/s, and the observer.
  mixed=(MAX_VUS=129 MAX_REQUESTS=8000 MAX_UPLOAD_BYTES=4M MAX_RUNTIME=20m "${mixed[@]}")
fi

# A fresh seeded fixture's domain on the bundled Stack. A dispatch doesn't run under make, which reads .env.
fixture_domain() {
  local suffix=${SEED_DOMAIN_SUFFIX:-$(make -s seed-domain-suffix LOAD_TARGET=local SEED_CLOUDERY_TOKEN_FILE=)}
  echo "seed-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n').${suffix:-localhost:8080}"
}

# Both manual and GitHub campaigns use the same DEV ladders and budgets.
run_dev_steps() {
  local step
  for step in "$@"; do
    case "$step" in
      upload-capacity) upload_capacity "$step" FILE_SIZE=100K "${upload[@]}" ;;
      shared-drive-ramp) shared_drive_ramp "$step" "${ramp[@]}" ;;
      org-drive-fanout) org_drive_fanout "$step" "${fanout[@]}" ;;
      mixed-capacity) mixed_capacity "$step" "${mixed[@]}" ;;
    esac
  done
}

run_local_steps() {
  local selected=" $* " org tree org_members=2
  run_step cozy-prepare prepare '' cozy-prepare || return
  if [[ $selected == *' upload-capacity '* ]]; then
    upload_capacity upload-capacity FILE_SIZE=100K "${upload[@]}"
  fi
  # The ramp and fan-out share one organization. The mixed workload needs its own tree. After an
  # interruption, only the cleanup of a fixture already seeded runs.
  if [[ -z $INTERRUPTED && ( $selected == *' shared-drive-ramp '* || $selected == *' org-drive-fanout '* ) ]]; then
    org=$(fixture_domain)
    echo "Organization fixture: $org (make seed-org-cleanup SEED_DOMAIN=$org removes it)"
    if [[ $selected == *' org-drive-fanout '* ]]; then org_members=$members; fi
    if run_step seed-org prepare '' seed-org SEED_DOMAIN="$org" SEED_USERS="$org_members"; then
      if [[ $selected == *' shared-drive-ramp '* ]]; then
        shared_drive_ramp shared-drive-ramp ACTORS_DOMAIN="$org" "${ramp[@]}"
      fi
      if [[ $selected == *' org-drive-fanout '* ]]; then
        org_drive_fanout org-drive-fanout FANOUT_ORG_DOMAIN="$org" "${fanout[@]}"
      fi
    fi
    run_step seed-org-cleanup cleanup '' seed-org-cleanup SEED_DOMAIN="$org"
  fi
  if [[ -z $INTERRUPTED && $selected == *' mixed-capacity '* ]]; then
    tree=$(fixture_domain)
    echo "Tree fixture: $tree (make seed-scale-cleanup SEED_DOMAIN=$tree removes it)"
    if run_step seed-tree prepare '' seed-scale SEED_PROFILE=tree SEED_DOMAIN="$tree"; then
      mixed_capacity mixed-capacity MIXED_DOMAIN="$tree" "${mixed[@]}"
    fi
    run_step seed-tree-cleanup cleanup '' seed-scale-cleanup SEED_DOMAIN="$tree"
  fi
}

campaign() {
  local steps=(upload-capacity shared-drive-ramp org-drive-fanout mixed-capacity)
  if [[ ${SHARED_DEV:-} == 1 ]]; then
    run_dev_steps "${steps[@]}"
  else
    run_local_steps "${steps[@]}"
  fi
}
