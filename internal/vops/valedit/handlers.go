// Package valedit implements the vAleditor module — list/sync validator units
// and expose on-chain metadata + wallet chain params for MsgEditValidator.
package valedit

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/vNodesV/vOps/internal/logging"
)

// Handlers serves valedit HTTP API (read + sync). SSH broadcast lives in web/.
type Handlers struct {
	db *sql.DB
	// ResolveREST optional: map unit name → public/LAN REST base for on-chain reads.
	// When nil, uses services.config.rest_url or rpc_url rewritten.
	ResolveREST func(unitName string) string
}

// NewHandlers creates valedit handlers.
func NewHandlers(db *sql.DB) *Handlers {
	return &Handlers{db: db}
}

// ValidatorEntry is one row in the vAleditor list.
type ValidatorEntry struct {
	Name         string         `json:"name"`
	ChainName    string         `json:"chain_name"`
	ChainID      string         `json:"chain_id"`
	NetworkType  string         `json:"network_type"`
	VMName       string         `json:"vm_name"`
	Datacenter   string         `json:"datacenter"`
	Valoper      string         `json:"valoper"`
	BinaryPath   string         `json:"binary_path"`
	ConfigDir    string         `json:"config_dir"`
	RPCPort      int            `json:"rpc_port"`
	APIPort      int            `json:"api_port"`
	ServiceName  string         `json:"service_name"`
	WalletKey    string         `json:"wallet_key_name"`
	RESTURL      string         `json:"rest_url"`
	RPCURL       string         `json:"rpc_url"`
	FeeDenom     string         `json:"fee_denom,omitempty"`
	GasPrice     string         `json:"gas_price,omitempty"`
	Explorer     string         `json:"explorer,omitempty"`
	Bech32Prefix string         `json:"bech32_prefix,omitempty"`
	OnChain      *OnChainMeta   `json:"on_chain,omitempty"`
	ServiceID    int64          `json:"service_id,omitempty"`
	ServiceCfg   map[string]any `json:"service_config,omitempty"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// loadServiceConfig returns services row config for a validator unit name.
func (h *Handlers) loadServiceConfig(name string) (id int64, cfg map[string]any) {
	cfg = map[string]any{}
	var raw string
	err := h.db.QueryRow(`
		SELECT id, config FROM services WHERE name = ? AND service_type = 'validator'`, name).
		Scan(&id, &raw)
	if err != nil {
		return 0, cfg
	}
	_ = json.Unmarshal([]byte(raw), &cfg)
	return id, cfg
}

func strCfg(cfg map[string]any, key string) string {
	if v, ok := cfg[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func (h *Handlers) buildEntry(name, chainName, chainID, networkType, vmName, dc, valoper, binaryPath, configDir, serviceName string, rpcPort, apiPort int) ValidatorEntry {
	sid, cfg := h.loadServiceConfig(name)
	e := ValidatorEntry{
		Name:        name,
		ChainName:   chainName,
		ChainID:     chainID,
		NetworkType: networkType,
		VMName:      vmName,
		Datacenter:  dc,
		Valoper:     valoper,
		BinaryPath:  binaryPath,
		ConfigDir:   configDir,
		RPCPort:     rpcPort,
		APIPort:     apiPort,
		ServiceName: serviceName,
		ServiceID:   sid,
		ServiceCfg:  cfg,
	}
	if e.Valoper == "" {
		e.Valoper = strCfg(cfg, "valoper")
	}
	e.WalletKey = strCfg(cfg, "wallet_key_name")
	if e.WalletKey == "" {
		e.WalletKey = name
	}
	e.RPCURL = strCfg(cfg, "rpc_url")
	e.RESTURL = strCfg(cfg, "rest_url")
	if e.RESTURL == "" {
		e.RESTURL = strCfg(cfg, "ref_rpc_url") // misnamed but sometimes used
	}
	if e.RESTURL == "" && h.ResolveREST != nil {
		e.RESTURL = h.ResolveREST(name)
	}
	e.FeeDenom = strCfg(cfg, "fee_denom")
	e.GasPrice = strCfg(cfg, "gas_price")
	e.Explorer = strCfg(cfg, "preferred_explorer")
	e.Bech32Prefix = Bech32PrefixFromValoper(e.Valoper)
	return e
}

// HandleList GET /api/v1/valedit
func (h *Handlers) HandleList(w http.ResponseWriter, r *http.Request) {
	rows, err := h.db.Query(`
		SELECT name, chain_name, chain_id, network_type, vm_name, datacenter,
			valoper, binary_path, config_dir, service_name, rpc_port, api_port
		FROM units WHERE node_type = 'validator' ORDER BY chain_name, name`)
	if err != nil {
		logging.Print("ERR", "valedit", "list failed", logging.F("err", err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	type rowT struct {
		name, chainName, chainID, networkType, vmName, dc, valoper, binaryPath, configDir, serviceName string
		rpcPort, apiPort                                                                               int
	}
	var raw []rowT
	for rows.Next() {
		var x rowT
		if err := rows.Scan(&x.name, &x.chainName, &x.chainID, &x.networkType, &x.vmName, &x.dc,
			&x.valoper, &x.binaryPath, &x.configDir, &x.serviceName, &x.rpcPort, &x.apiPort); err != nil {
			logging.Print("WRN", "valedit", "row scan failed", logging.F("err", err))
			continue
		}
		raw = append(raw, x)
	}
	if err := rows.Err(); err != nil {
		logging.Print("ERR", "valedit", "list rows", logging.F("err", err))
	}
	rows.Close()

	fetchLive := r.URL.Query().Get("live") != "0"
	out := make([]ValidatorEntry, len(raw))
	for i, x := range raw {
		out[i] = h.buildEntry(x.name, x.chainName, x.chainID, x.networkType, x.vmName, x.dc,
			x.valoper, x.binaryPath, x.configDir, x.serviceName, x.rpcPort, x.apiPort)
	}

	if fetchLive {
		// Bound on-chain metadata fetches: at most 8 concurrent requests and an
		// overall deadline so a slow/unreachable REST endpoint cannot stall the list.
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		sem := make(chan struct{}, 8)
		var wg sync.WaitGroup
		for i := range out {
			e := &out[i]
			if e.RESTURL == "" || e.Valoper == "" {
				continue
			}
			wg.Add(1)
			go func(e *ValidatorEntry) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-sem }()
				if !SafeRESTURL(e.RESTURL, true) {
					return
				}
				meta := FetchOnChainMeta(ctx, e.RESTURL, e.Valoper)
				e.OnChain = &meta
			}(e)
		}
		wg.Wait()
	}
	writeJSON(w, http.StatusOK, map[string]any{"validators": out})
}

// HandleGet GET /api/v1/valedit/{name}
func (h *Handlers) HandleGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required"})
		return
	}
	var chainName, chainID, networkType, vmName, dc, valoper, binaryPath, configDir, serviceName string
	var rpcPort, apiPort int
	err := h.db.QueryRow(`
		SELECT chain_name, chain_id, network_type, vm_name, datacenter,
			valoper, binary_path, config_dir, service_name, rpc_port, api_port
		FROM units WHERE name = ? AND node_type = 'validator'`, name).
		Scan(&chainName, &chainID, &networkType, &vmName, &dc,
			&valoper, &binaryPath, &configDir, &serviceName, &rpcPort, &apiPort)
	if err == sql.ErrNoRows {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "validator unit not found"})
		return
	}
	if err != nil {
		logging.Print("ERR", "valedit", "get failed", logging.F("err", err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	e := h.buildEntry(name, chainName, chainID, networkType, vmName, dc,
		valoper, binaryPath, configDir, serviceName, rpcPort, apiPort)

	// Prefer query ?rest_url= for one-shot override (must be SSRF-safe; private OK for ops).
	if q := strings.TrimSpace(r.URL.Query().Get("rest_url")); q != "" {
		if !SafeRESTURL(q, true) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid rest_url"})
			return
		}
		e.RESTURL = q
	}
	if e.RESTURL != "" && e.Valoper != "" && SafeRESTURL(e.RESTURL, true) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		meta := FetchOnChainMeta(ctx, e.RESTURL, e.Valoper)
		cancel()
		e.OnChain = &meta
	}

	// Wallet chain params for Keplr/Rabby suggestChain.
	wallet := map[string]any{
		"chain_id":      e.ChainID,
		"chain_name":    e.ChainName,
		"rpc":           e.RPCURL,
		"rest":          e.RESTURL,
		"bech32_prefix": e.Bech32Prefix,
		"fee_denom":     e.FeeDenom,
		"gas_price":     e.GasPrice,
		"coin_type":     118,
		"valoper":       e.Valoper,
	}
	writeJSON(w, http.StatusOK, map[string]any{"validator": e, "wallet": wallet})
}

// HandleSync POST /api/v1/valedit/sync — re-mirror all validator units → services.
func (h *Handlers) HandleSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	n, err := SyncAllValidators(h.db)
	if err != nil {
		logging.Print("ERR", "valedit", "sync failed", logging.F("err", err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "synced": n})
}

// EditFields are optional MsgEditValidator fields from the client.
type EditFields struct {
	Moniker         string `json:"moniker"`
	Identity        string `json:"identity"`
	Website         string `json:"website"`
	SecurityContact string `json:"security_contact"`
	Details         string `json:"details"`
	CommissionRate  string `json:"commission_rate"`
	// min_self_delegation is intentionally omitted — set at create-validator only (read-only in UI).
	Fees            string `json:"fees"`       // e.g. 5000ncheq
	GasPrices       string `json:"gas_prices"` // e.g. 0.025ncheq
	KeyringBackend  string `json:"keyring_backend"`
	KeyringPassword string `json:"keyring_password"`
	Confirm         bool   `json:"confirm"` // required true for broadcast
}

// LoadUnitForEdit loads unit + service config for SSH path (used by web handlers).
func (h *Handlers) LoadUnitForEdit(name string) (ValidatorEntry, error) {
	var chainName, chainID, networkType, vmName, dc, valoper, binaryPath, configDir, serviceName string
	var rpcPort, apiPort int
	err := h.db.QueryRow(`
		SELECT chain_name, chain_id, network_type, vm_name, datacenter,
			valoper, binary_path, config_dir, service_name, rpc_port, api_port
		FROM units WHERE name = ? AND node_type = 'validator'`, name).
		Scan(&chainName, &chainID, &networkType, &vmName, &dc,
			&valoper, &binaryPath, &configDir, &serviceName, &rpcPort, &apiPort)
	if err != nil {
		return ValidatorEntry{}, err
	}
	return h.buildEntry(name, chainName, chainID, networkType, vmName, dc,
		valoper, binaryPath, configDir, serviceName, rpcPort, apiPort), nil
}
