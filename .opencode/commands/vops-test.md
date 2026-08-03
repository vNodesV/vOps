---
description: "Run vOps Go tests with race detector and report results"
agent: orion
---

Run the vOps test suite. Execute `go test -race -count=1 -coverprofile=coverage.out ./...` from the vOps directory (~/gitHub/vOps). Parse the output and report: total packages tested, pass/fail count, coverage percentage, any race conditions detected, and list of failing tests with their error messages. If coverage.out is generated, summarize coverage per package. $ARGUMENTS