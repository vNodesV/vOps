package valedit

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vNodesV/vOps/internal/logging"
)

// UnitLite is the subset of a units row needed for services mirroring.
type UnitLite struct {
	Name       string
	ChainName  string
	ChainID    string
	NodeType   string
	VMName     string
	Datacenter string
	Valoper    string
	RPCPort    int
}

// UpsertValidatorService mirrors a validator unit into the services table.
// services is a side registry only — units remain source of truth.
// Idempotent: UPDATE by name, else INSERT.
func UpsertValidatorService(db *sql.DB, u UnitLite) error {
	if db == nil {
		return fmt.Errorf("valedit: nil db")
	}
	if strings.TrimSpace(u.Name) == "" {
		return fmt.Errorf("valedit: empty unit name")
	}
	if !strings.EqualFold(u.NodeType, "validator") {
		return nil
	}

	rpcPort := u.RPCPort
	if rpcPort == 0 {
		rpcPort = 26657
	}

	// Merge onto existing config so operator overrides (wallet_key_name, rest_url) survive.
	cfg := map[string]any{}
	var existing string
	var existingType string
	err := db.QueryRow(`SELECT service_type, config FROM services WHERE name = ?`, u.Name).
		Scan(&existingType, &existing)
	if err == nil && existing != "" {
		_ = json.Unmarshal([]byte(existing), &cfg)
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	// Only fill defaults when missing — never clobber operator-set wallet_key_name / rest_url.
	if _, ok := cfg["rpc_url"]; !ok {
		cfg["rpc_url"] = fmt.Sprintf("http://127.0.0.1:%d", rpcPort)
	}
	if _, ok := cfg["moniker"]; !ok {
		cfg["moniker"] = u.Name
	}
	if u.Valoper != "" {
		cfg["valoper"] = u.Valoper
	}
	if _, ok := cfg["wallet_key_name"]; !ok {
		cfg["wallet_key_name"] = u.Name
	}

	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)

	if existingType != "" {
		if existingType != "validator" {
			logging.Print("WRN", "valedit", "mirror skipped: service name exists with different type",
				logging.F("name", u.Name), logging.F("type", existingType))
			return nil
		}
		_, err = db.Exec(`
			UPDATE services SET vm_name=?, datacenter=?, chain_id=?, config=?, updated_at=?
			WHERE name=? AND service_type='validator'`,
			u.VMName, u.Datacenter, u.ChainID, string(cfgJSON), now, u.Name,
		)
		return err
	}

	_, err = db.Exec(`
		INSERT INTO services (name, service_type, vm_name, datacenter, chain_id, state, config, created_at, updated_at)
		VALUES (?, 'validator', ?, ?, ?, 'unknown', ?, ?, ?)`,
		u.Name, u.VMName, u.Datacenter, u.ChainID, string(cfgJSON), now, now,
	)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		logging.Print("WRN", "valedit", "mirror insert race", logging.F("name", u.Name))
		return nil
	}
	return err
}

// SyncAllValidators upserts services rows for every unit with node_type=validator.
func SyncAllValidators(db *sql.DB) (int, error) {
	rows, err := db.Query(`
		SELECT name, chain_name, chain_id, node_type, vm_name, datacenter, valoper, rpc_port
		FROM units WHERE node_type = 'validator'`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	n := 0
	for rows.Next() {
		var u UnitLite
		if err := rows.Scan(&u.Name, &u.ChainName, &u.ChainID, &u.NodeType, &u.VMName, &u.Datacenter, &u.Valoper, &u.RPCPort); err != nil {
			continue
		}
		if err := UpsertValidatorService(db, u); err != nil {
			logging.Print("ERR", "valedit", "sync unit failed", logging.F("name", u.Name), logging.F("err", err))
			continue
		}
		n++
	}
	return n, rows.Err()
}
