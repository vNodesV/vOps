# vOps Codex Import Addendum

This addendum records the Claude/Copilot agent import decisions for vOps. It is intentionally separate from the existing `AGENTS.md` so the current Codex instructions are not overwritten.

## Imported Routing

Use `vops-seal` as the top-level vOps/vProx routing skill. It composes the existing vOps Codex skills:

- `add-api-endpoint`
- `add-chain`
- `debug-vops-config`
- `deploy-vops`
- `fleet-ops`
- `release-vops`
- `run-vops`
- `run-vprox`
- `test-vops`
- `vops-accounts`
- `vops-auth`
- `vops-checkpoint`
- `vops-db`
- `vops-frontend`
- `vops-logs`

## Source Preservation

These are read-only import sources unless the user explicitly asks to edit them:

- `.github/agents/*`
- `.github/copilot/*`
- `.github/instructions/*`
- `.claude/*`
- `CLAUDE.md`

## Merge Notes

- `react19-commander.agent.md` maps to `vops-frontend`.
- `api-architect.agent.md` maps to `add-api-endpoint`.
- `debug.agent.md` maps to the relevant debugging/run skill by domain.
- `debian-linux-expert.agent.md` and `devops-expert.agent.md` map to `fleet-ops`, `deploy-vops`, `run-vops`, or `run-vprox`.
- Security and architecture reviewer agents map to `agent-reviewer`.

Do not copy Copilot tool declarations into Codex skills.
