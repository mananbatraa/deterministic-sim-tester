#!/usr/bin/env bash
# Sweeps seeds that nobody has seen, and prepares whatever fails for a person:
# the run, the smallest run that fails like it, and a page for each.
#
#   scripts/nightly.sh TARGET FIRST_SEED SEEDS DIR [flags of dst sweep]
#
# Exit codes are those of dst sweep: 0 if all passed, 1 if something failed, 3 if some
# outcome is unknown. DST is the program to use, SHRINK_TIME how long the search for a
# small run may take (default 20m); after that the smallest one so far is kept.
set -euo pipefail

if [ $# -lt 4 ]; then
  sed -n '2,/^set/{/^#/s/^# \{0,1\}//p;}' "$0" >&2
  exit 2
fi
target=$1 first=$2 seeds=$3 dir=$4
shift 4
dst=${DST:-./dst}

mkdir -p "$dir"
code=0
"$dst" sweep "$target" -seed "$first" -seeds "$seeds" -out "$dir" "$@" | tee "$dir/sweep.txt" || code=$?

for run in "$dir"/*.json; do
  [ -e "$run" ] || continue # nothing has failed
  echo "== $run"
  small=${run%.json}.min.json
  # The search saves the smallest run so far when it is interrupted.
  timeout --signal=INT --kill-after=2m "${SHRINK_TIME:-20m}" \
    "$dst" shrink "$run" -out "$small" | tee -a "$dir/shrink.txt" || echo "the search did not end: exit code $?"
  "$dst" view "$run" || echo "no page: exit code $?"
  if [ -e "$small" ]; then
    "$dst" view "$small" || echo "no page: exit code $?"
  fi
done

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  {
    echo "### $target"
    echo '```'
    tail -n 40 "$dir/sweep.txt"
    [ ! -e "$dir/shrink.txt" ] || { echo; tail -n 60 "$dir/shrink.txt"; }
    echo '```'
  } >>"$GITHUB_STEP_SUMMARY"
fi
exit "$code"
