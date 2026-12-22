#!/bin/bash
# Check the event commit against a fresh main read before the native release job.
set -euo pipefail
if [ "$#" -ne 1 ]; then
    echo 'release ancestry: expected event commit' >&2
    exit 1
fi
event=$(git rev-parse --verify "$1^{commit}")
checkout=$(git rev-parse --verify 'HEAD^{commit}')
if [ "$event" != "$checkout" ]; then
    echo 'release ancestry: checkout does not match event commit' >&2
    exit 1
fi
# FETCH_HEAD comes from this fresh fetch, not a potentially stale remote ref.
git fetch --no-tags origin refs/heads/main
main=$(git rev-parse --verify 'FETCH_HEAD^{commit}')
if git merge-base --is-ancestor "$event" "$main"; then
    :
else
    status=$?
    if [ "$status" -eq 1 ]; then
        echo 'release ancestry: event commit is not on fetched main' >&2
    else
        echo "release ancestry: comparison failed (git exit $status)" >&2
    fi
    exit 1
fi
printf 'release ancestry: event=%s main=%s accepted\n' "$event" "$main"
