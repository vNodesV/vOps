package web

// valedit_ssh.go — SSH preview/broadcast for MsgEditValidator via fleet runner.Deploy.
// Keeps fleet dependency out of the valedit package (same pattern as units_ssh.go).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	fleetconfig "github.com/vNodesV/vOps/internal/fleet/config"
	"github.com/vNodesV/vOps/internal/logging"
	"github.com/vNodesV/vOps/internal/vops/valedit"
)

// In-flight broadcast lock per validator name (double-submit guard).
var (
	valeditMu    sync.Mutex
	valeditInFlt = map[string]time.Time{}
)

var safeKeyName = regexp.MustCompile(`^[a-zA-Z0-9._@/-]{1,128}$`)
var safeFee = regexp.MustCompile(`^[0-9]+[a-zA-Z][a-zA-Z0-9/-]{0,127}$`)
var safeRate = regexp.MustCompile(`^0(\.[0-9]{1,18})?$|^1(\.0{1,18})?$`)
var safeChainSeg = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func (s *Server) handleValeditPreview(w http.ResponseWriter, r *http.Request) {
	s.runValeditSSH(w, r, true)
}

func (s *Server) handleValeditBroadcast(w http.ResponseWriter, r *http.Request) {
	s.runValeditSSH(w, r, false)
}

func (s *Server) runValeditSSH(w http.ResponseWriter, r *http.Request, dryRun bool) {
	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}

	var fields valedit.EditFields
	if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	// Clear the password after the request completes (decoded struct is local).
	defer func() { fields.KeyringPassword = "" }()

	if !dryRun && !fields.Confirm {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "confirm:true required for broadcast"})
		return
	}

	if err := validateEditFields(fields); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if s.valeditMgr == nil {
		http.Error(w, "valedit not configured", http.StatusServiceUnavailable)
		return
	}
	entry, err := s.valeditMgr.LoadUnitForEdit(name)
	if err != nil {
		http.Error(w, "validator unit not found", http.StatusNotFound)
		return
	}

	if s.fleetSvc == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "fleet service not available"})
		return
	}

	vm := s.fleetSvc.FindVM(entry.VMName)
	if vm == nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "vm not found: " + entry.VMName})
		return
	}

	chain := entry.ChainName
	if !safeChainSeg.MatchString(chain) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid chain_name"})
		return
	}

	keyName := entry.WalletKey
	if keyName == "" {
		keyName = entry.Name
	}
	if !safeKeyName.MatchString(keyName) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "invalid wallet_key_name"})
		return
	}

	backend := fields.KeyringBackend
	if backend == "" {
		backend = "file"
	}
	if backend != "file" && backend != "test" && backend != "os" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "keyring_backend must be file|test|os"})
		return
	}

	env := map[string]string{
		"CHAIN_ID":        entry.ChainID,
		"KEY_NAME":        keyName,
		"KEYRING_BACKEND": backend,
		"PORT_RPC":        fmt.Sprintf("%d", entry.RPCPort),
	}
	if entry.BinaryPath != "" {
		env["BINARY"] = entry.BinaryPath
	}
	if entry.ConfigDir != "" {
		env["NODE_HOME"] = entry.ConfigDir
	}
	if fields.Moniker != "" {
		env["NEW_MONIKER"] = fields.Moniker
	}
	if fields.Website != "" {
		env["NEW_WEBSITE"] = fields.Website
	}
	if fields.SecurityContact != "" {
		env["NEW_SECURITY_CONTACT"] = fields.SecurityContact
	}
	if fields.Details != "" {
		env["NEW_DETAILS"] = fields.Details
	}
	if fields.Identity != "" {
		env["NEW_IDENTITY"] = fields.Identity
	}
	if fields.CommissionRate != "" {
		env["COMMISSION_RATE"] = fields.CommissionRate
	}
	if fields.Fees != "" {
		env["FEES"] = fields.Fees
	}
	if fields.GasPrices != "" {
		env["GAS_PRICES"] = fields.GasPrices
	}
	if fields.KeyringPassword != "" {
		env["KEYRING_PASSWORD"] = fields.KeyringPassword
		// Never keep the secret in the handler struct after copying to env.
		fields.KeyringPassword = ""
	}
	defer func() { env["KEYRING_PASSWORD"] = "" }()

	if dryRun {
		result := deployEditValidator(s, *vm, chain, true, env)
		out := result.Output
		status := http.StatusOK
		errMsg := ""
		if result.Err != nil {
			status = http.StatusBadGateway
			errMsg = "deploy failed"
			logging.Print("ERR", "valedit", "preview deploy failed", logging.F("name", name), logging.F("err", result.Err))
		}
		writeJSONStatus(w, status, map[string]any{
			"ok":      result.Err == nil,
			"dry_run": true,
			"output":  out,
			"error":   errMsg,
			"command": "edit_validator --dry-run",
		})
		return
	}

	// ── Broadcast SSE ────────────────────────────────────────────────────────
	// Double-submit lock.
	valeditMu.Lock()
	if t, ok := valeditInFlt[name]; ok && time.Since(t) < 2*time.Minute {
		valeditMu.Unlock()
		http.Error(w, "edit already in progress", http.StatusConflict)
		return
	}
	valeditInFlt[name] = time.Now()
	valeditMu.Unlock()
	defer func() {
		valeditMu.Lock()
		delete(valeditInFlt, name)
		valeditMu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	var wMu sync.Mutex
	send := func(step, msg string) {
		b, _ := json.Marshal(map[string]string{"step": step, "msg": msg})
		wMu.Lock()
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
		wMu.Unlock()
	}

	if s.fleetSvc == nil || vm == nil {
		send("error", "fleet service or vm not available")
		return
	}

	send("start", fmt.Sprintf("Broadcasting edit-validator for %s on %s …", name, entry.VMName))
	// Keepalive while Deploy blocks; wait for the goroutine to exit before
	// returning so it cannot write to the ResponseWriter after the handler ends.
	done := make(chan struct{})
	keepaliveDone := make(chan struct{})
	go func() {
		defer close(keepaliveDone)
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				wMu.Lock()
				fmt.Fprintf(w, ": ping\n\n")
				flusher.Flush()
				wMu.Unlock()
			}
		}
	}()

	result := deployEditValidator(s, *vm, chain, false, env)
	close(done)
	<-keepaliveDone

	// Never echo keyring password.
	out := result.Output
	for _, line := range strings.Split(out, "\n") {
		send("log", line)
	}
	if result.Err != nil {
		logging.Print("ERR", "valedit", "broadcast failed", logging.F("name", name), logging.F("err", result.Err))
		send("error", "broadcast failed")
		return
	}
	send("complete", "edit-validator submitted")
	logging.Print("INF", "valedit", "broadcast ok", logging.F("name", name), logging.F("vm", entry.VMName))
}

// deployEditValidator runs chains/{chain}/validator/edit_validator.sh, falling
// back to chains/generic/validator/edit_validator.sh only when the chain
// script does not exist on the VM. The existence check and execution run in
// one remote shell command so a failed broadcast is never re-executed.
func deployEditValidator(s *Server, vm fleetconfig.VM, chain string, dryRun bool, env map[string]string) struct {
	Output string
	Err    error
} {
	var r struct {
		Output string
		Err    error
	}
	if chain == "generic" {
		res := s.fleetSvc.Runner().Deploy(vm, chain, "validator", "edit_validator", dryRun, env)
		r.Output, r.Err = res.Output, res.Err
		return r
	}
	res := s.fleetSvc.Runner().DeployWithFallback(vm, chain, "generic", "validator", "edit_validator", dryRun, env)
	r.Output, r.Err = res.Output, res.Err
	return r
}

func validateEditFields(f valedit.EditFields) error {
	has := f.Moniker != "" || f.Website != "" || f.SecurityContact != "" ||
		f.Details != "" || f.Identity != "" || f.CommissionRate != ""
	if !has {
		return fmt.Errorf("at least one edit field required")
	}
	if len(f.Moniker) > 70 {
		return fmt.Errorf("moniker too long")
	}
	if len(f.Details) > 2000 || len(f.Website) > 500 || len(f.SecurityContact) > 500 || len(f.Identity) > 128 {
		return fmt.Errorf("field too long")
	}
	if f.CommissionRate != "" && !safeRate.MatchString(f.CommissionRate) {
		return fmt.Errorf("commission_rate must be decimal 0-1")
	}
	if f.Fees != "" && !safeFee.MatchString(f.Fees) {
		return fmt.Errorf("invalid fees format")
	}
	if f.GasPrices != "" {
		// e.g. 0.025ncheq or 0.01uatom
		if !regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[a-zA-Z][a-zA-Z0-9/-]{0,127}$`).MatchString(f.GasPrices) {
			return fmt.Errorf("invalid gas_prices format")
		}
	}
	return nil
}

func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
