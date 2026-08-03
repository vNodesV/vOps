---
description: "Deploy vOps/vProx with pre-flight checks — build, test, changelog verification"
agent: orion
---

Deploy vOps/vProx changes. Before deploying, run pre-flight checks: 1) `go build ./cmd/vops && go build ./cmd/vprox` (build succeeds), 2) `go test -race -count=1 ./...` (tests pass), 3) Check CHANGELOG.md has been updated since last tag. If all pre-flight checks pass, run `make deploy` (or `make install` for local). Report each step's status. If any pre-flight check fails, stop and report the failure. $ARGUMENTS