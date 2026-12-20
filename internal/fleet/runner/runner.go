// Package runner executes chain bash scripts on remote VMs via SSH.
// Scripts live at ~/vOps/scripts/chains/{chain}/{component}/{script}.sh
// on every VM that has cloned the vOps repo.
package runner

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/vNodesV/vOps/internal/fleet/config"
	fleetssh "github.com/vNodesV/vOps/internal/fleet/ssh"
)

// scriptBase is the path on remote VMs where vOps scripts are cloned.
const scriptBase = "~/vOps/scripts"

// safeSegment matches only alphanumeric characters, hyphens, and underscores
// — safe for use as path segments and bash positional arguments.
var safeSegment = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// dialVM opens an SSH connection to vm using a ProxyJump when configured.
func dialVM(vm config.VM) (*fleetssh.Client, error) {
	if jp := vm.ProxyJumpParams; jp != nil {
		jumpAddr := jp.VRackIP // prefer vRack for cross-DC routing
		if jumpAddr == "" {
			jumpAddr = jp.LanIP
		}
		if jumpAddr == "" {
			jumpAddr = jp.Name
		}
		jumpPort := jp.Port
		if jumpPort == 0 {
			jumpPort = 22
		}
		return fleetssh.DialViaProxy(
			jumpAddr, jumpPort, jp.User, jp.SSHKeyPath, jp.KnownHostsPath,
			vm.Host, vm.Port, vm.User, vm.KeyPath, vm.KnownHostsPath,
		)
	}
	return fleetssh.Dial(vm.Host, vm.Port, vm.User, vm.KeyPath, vm.KnownHostsPath)
}

// shellQuote wraps s in single quotes for safe use in a bash command string.
// Any single-quote characters inside s are properly escaped.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Result holds the output of a remote script execution.
type Result struct {
	Output string
	Err    error
}

// Runner executes deployment scripts on remote VMs.
type Runner struct{}

// New returns a new Runner.
func New() *Runner { return &Runner{} }

// Deploy runs chain/component/script.sh on vm.
//
//   - chain:     e.g. "akash"
//   - component: e.g. "node" | "validator" | "provider" | "relayer"
//   - script:    e.g. "install" | "configure" | "service"
//   - dryRun:    passes --dry-run flag to the script
//   - env:       additional KEY=VALUE pairs prepended to the command
func (r *Runner) Deploy(vm config.VM, chain, component, script string, dryRun bool, env map[string]string) Result {
	return r.deploy(vm, chain, "", component, script, dryRun, env)
}

// DeployWithFallback runs chain/component/script.sh, or fallbackChain's script
// when the chain-specific script does not exist on the VM. The existence check
// and execution happen in a single remote shell command so the script is run
// at most once (no double-broadcast if the chain script fails mid-execution).
func (r *Runner) DeployWithFallback(vm config.VM, chain, fallbackChain, component, script string, dryRun bool, env map[string]string) Result {
	if !safeSegment.MatchString(fallbackChain) {
		return Result{Err: fmt.Errorf("runner: invalid fallback chain parameters (alphanumeric, hyphen, underscore only)")}
	}
	return r.deploy(vm, chain, fallbackChain, component, script, dryRun, env)
}

func (r *Runner) deploy(vm config.VM, chain, fallbackChain, component, script string, dryRun bool, env map[string]string) Result {
	// Validate path-segment parameters to prevent traversal and shell injection.
	if !safeSegment.MatchString(chain) || !safeSegment.MatchString(component) || !safeSegment.MatchString(script) {
		return Result{Err: fmt.Errorf("runner: invalid script parameters (alphanumeric, hyphen, underscore only)")}
	}

	c, err := dialVM(vm)
	if err != nil {
		return Result{Err: fmt.Errorf("runner: ssh Deploy dial: %w", err)}
	}
	defer c.Close()

	scriptPath := fmt.Sprintf("$HOME/vOps/scripts/chains/%s/%s/%s.sh", chain, component, script)

	var envStr string
	var stdinData string
	var stdinPrefix string
	for k, v := range env {
		// Validate env key: must be a valid shell identifier.
		if !safeSegment.MatchString(k) {
			return Result{Err: fmt.Errorf("runner: invalid env key %q (alphanumeric and underscore only)", k)}
		}
		// Secrets are passed via stdin instead of the remote command line so
		// they are not visible in process argv / ps on the remote host.
		if k == "KEYRING_PASSWORD" {
			stdinData = v + "\n"
			stdinPrefix = "IFS= read -r KEYRING_PASSWORD; export KEYRING_PASSWORD; "
			continue
		}
		// Use single-quote escaping to prevent command substitution in values.
		envStr += fmt.Sprintf("%s=%s ", k, shellQuote(v))
	}

	dryRunFlag := ""
	if dryRun {
		dryRunFlag = " --dry-run"
	}

	var cmd string
	if fallbackChain != "" && fallbackChain != chain {
		fallbackPath := fmt.Sprintf("$HOME/vOps/scripts/chains/%s/%s/%s.sh", fallbackChain, component, script)
		cmd = fmt.Sprintf(`if [ -f "%s" ]; then bash "%s"%s; else bash "%s"%s; fi`,
			scriptPath, scriptPath, dryRunFlag, fallbackPath, dryRunFlag)
	} else {
		cmd = fmt.Sprintf(`bash "%s"%s`, scriptPath, dryRunFlag)
	}
	if envStr != "" {
		cmd = envStr + cmd
	}
	if stdinPrefix != "" {
		cmd = stdinPrefix + cmd
	}

	if stdinData != "" {
		out, err := c.RunInput(cmd, stdinData)
		return Result{Output: out, Err: err}
	}
	out, err := c.Run(cmd)
	return Result{Output: out, Err: err}
}

// RunCmd executes an arbitrary command on vm (for diagnostics / one-offs).
//
// Deprecated: RunCmd accepts an unrestricted command string and bypasses the
// allowlist enforced by Deploy. Do not add new callers.
// Future: replace with an explicit allowlist or remove entirely.
func (r *Runner) RunCmd(vm config.VM, cmd string) Result {
	c, err := dialVM(vm)
	if err != nil {
		return Result{Err: fmt.Errorf("runner: ssh RunCmd dial: %w", err)}
	}
	defer c.Close()

	out, err := c.Run(cmd)
	return Result{Output: out, Err: err}
}
