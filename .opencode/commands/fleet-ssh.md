---
description: "SSH into a fleet VM by name or label and run a command"
agent: orion
---

SSH into a fleet VM. The first argument is the VM name or label, remaining arguments are the command to run. Read the fleet config from ~/.vOps/config/infra/*.toml to resolve the VM name to its SSH host. Use `ssh -o BatchMode=yes -o ConnectTimeout=10` for non-interactive access. Report the command output. If no command is specified, run `hostname && uptime && df -h && free -m` as a health check. Usage: fleet-ssh <vm-name> [command...]. $ARGUMENTS