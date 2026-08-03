package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/vNodesV/vOps/internal/logging"
	"github.com/vNodesV/vOps/internal/vops/valedit"
)

// handleUnitCreateWithMirror wraps units.HandleCreate and, on success, upserts
// a services row when node_type=validator (vAleditor auto-populate).
func (s *Server) handleUnitCreateWithMirror(w http.ResponseWriter, r *http.Request) {
	s.runUnitWriteWithMirror(w, r, s.unitsMgr.HandleCreate)
}

// handleUnitUpdateWithMirror wraps units.HandleUpdate and re-mirrors validators.
func (s *Server) handleUnitUpdateWithMirror(w http.ResponseWriter, r *http.Request) {
	s.runUnitWriteWithMirror(w, r, s.unitsMgr.HandleUpdate)
}

func (s *Server) runUnitWriteWithMirror(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	_ = r.Body.Close()

	// Name may be in body (create) or path (update).
	name := r.PathValue("name")
	if name == "" {
		var n struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(body, &n)
		name = strings.TrimSpace(n.Name)
	}

	rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
	r.Body = io.NopCloser(bytes.NewReader(body))
	next(rec, r)

	if rec.code != http.StatusCreated && rec.code != http.StatusOK {
		return
	}
	if name == "" || s.db == nil || s.db.DB == nil {
		return
	}

	// Always re-load from DB so partial updates cannot blank mirror fields.
	var u valedit.UnitLite
	err = s.db.DB.QueryRow(`
		SELECT name, chain_name, chain_id, node_type, vm_name, datacenter, valoper, rpc_port
		FROM units WHERE name = ?`, name).
		Scan(&u.Name, &u.ChainName, &u.ChainID, &u.NodeType, &u.VMName, &u.Datacenter, &u.Valoper, &u.RPCPort)
	if err != nil {
		return
	}
	if !strings.EqualFold(u.NodeType, "validator") {
		return
	}
	if err := valedit.UpsertValidatorService(s.db.DB, u); err != nil {
		logging.Print("WRN", "valedit", "auto-mirror after unit write failed",
			logging.F("name", u.Name), logging.F("err", err))
	}
}

// statusRecorder captures the status code while still writing through.
type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}
