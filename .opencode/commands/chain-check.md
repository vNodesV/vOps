---
description: "Validate a chain TOML config and ping its endpoints"
agent: orion
---

Validate a vOps chain configuration. Read the chain TOML from ~/.vOps/chains/<chain>.toml (the argument is the chain name). Validate required fields: chain_id, rpc_endpoint, lcd_endpoint, grpc_endpoint. Ping each endpoint with `curl -sf -o /dev/null -w '%{http_code}' --max-time 5 <url>/health` (for RPC) or appropriate health endpoint. Report: field validation status, endpoint reachability, response times, and any missing or invalid fields. $ARGUMENTS