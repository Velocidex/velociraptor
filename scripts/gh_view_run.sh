#!/bin/bash

REPO="Velocidex/velociraptor"

# Extract run IDs for failed checks on the current branch's PR
failed_runs=$(gh pr checks --json name,state,link --jq '.[] | select(.state == "FAILURE") | .link' \
    | grep -oE '/actions/runs/[0-9]+' \
    | awk -F'/' '{print $4}' \
    | sort -u)

if [ -z "$failed_runs" ]; then
    echo "No failed PR checks found for the current branch."
    exit 0
fi

for id in $failed_runs; do
    echo "=========================================="
    echo "Fetching failed logs for PR Run ID: $id"
    echo "=========================================="
    gh run view "$id" -R "$REPO" --log-failed
done
