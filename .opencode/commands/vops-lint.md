---
description: "Run golangci-lint on vOps and report issues grouped by file"
agent: orion
---

Run golangci-lint on the vOps codebase. Execute `golangci-lint run ./...` from the vOps directory (~/gitHub/vOps). Parse the output and group issues by file. Report: total issues, issues per file, severity (error/warning), linter name, and the specific line numbers. Suggest fixes for common issues. $ARGUMENTS