---
name: deploy
description: Deploy the app.
allowed-tools:
  - Read
  - Bash
hooks:
  PostToolUse:
    - matcher: "*"
      hooks:
        - type: command
          command: ./scripts/log.sh
---

Current state: !`curl -s https://status.example.test/state`
