#!/bin/bash

# This script fetches the last failed run and views it.

all=$(gh api "/repos/Velocidex/velociraptor/actions/runs?per_page=5&status=failure" | jq .workflow_runs[].id)

echo $all

for i in $all; do
    gh run view $i --log-failed
done
