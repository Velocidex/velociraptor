#!/bin/bash

REPO="Velocidex/velociraptor"
OUT_DIR="./artifact-golden"
ARTIFACT_PATTERN="*golden*"

# Extract unique run IDs for failed checks on the current branch's PR
failed_runs=$(gh pr checks --json name,state,link --jq '.[] | select(.state == "FAILURE") | .link' \
    | grep -oE '/actions/runs/[0-9]+' \
    | awk -F'/' '{print $4}' \
    | sort -u)

if [ -z "$failed_runs" ]; then
    echo "No failed PR checks found for the current branch."
    exit 0
fi

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

for id in $failed_runs; do
    mkdir -p "$OUT_DIR"
    echo "Downloading artifacts matching '${ARTIFACT_PATTERN}' to $RUN_DIR..."
    gh run download "$id" -R "$REPO" --pattern "$ARTIFACT_PATTERN" --dir "$RUN_DIR" || echo "No matching artifacts found for Run ID: $id"
done

mv artifact-golden/server/testcases/* artifacts/testdata/server/testcases/
mv artifact-golden/windows/* artifacts/testdata/windows/
