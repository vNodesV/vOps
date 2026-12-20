// Package web provides an embedded HTTP server for the vOps dashboard.
//
// It serves a React 19 + TypeScript SPA (built by Vite into dist/) embedded
// via go:embed for single-binary deployment. All /api/* and /settings/api/*
// routes are served by Go handlers; all other GET routes serve the SPA index.html
// so that React Router can handle client-side navigation.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	gossh "golang.org/x/crypto/ssh"

	"github.com/vNodesV/vOps/internal/fleet"
	"github.com/vNodesV/vOps/internal/fleet/api"
	fleetconfig "github.com/vNodesV/vOps/internal/fleet/config"
	fleetstatus "github.com/vNodesV/vOps/internal/fleet/status"
	"github.com/vNodesV/vOps/internal/logging"
	"github.com/vNodesV/vOps/internal/vops/config"
	"github.com/vNodesV/vOps/internal/vops/ctxkeys"
	"github.com/vNodesV/vOps/internal/vops/db"
	"github.com/vNodesV/vOps/internal/vops/ingest"
	"github.com/vNodesV/vOps/internal/vops/intel"
	"github.com/vNodesV/vOps/internal/vops/multiprox"
	"github.com/vNodesV/vOps/internal/vops/services"
	"github.com/vNodesV/vOps/internal/vops/units"
	"github.com/vNodesV/vOps/internal/vops/valedit"
	"github.com/vNodesV/vOps/internal/vops/vm"
	"github.com/vNodesV/vOps/internal/vprox"
)

//go:embed static dist
var webFS embed.FS

// Server is the vOps HTTP server. It owns the ServeMux and references
// to the database and enrichment subsystems.
type Server struct {
	db           *db.DB
	enricher     *intel.Enricher
	ingester     *ingest.Ingester
	cfg          config.Config
	home         string
	cfgPath      string // resolved path to vops.toml (may be legacy or new layout)
	version      string // binary version string, set at startup
	commit       string // git commit SHA (short), set at startup
	buildDate    string // build date (YYYY-MM-DD), set at startup
	httpSrv      *http.Server
	fleet        *api.Handlers // nil when fleet module is not configured
	fleetSvc     *fleet.Service
	vmMgr        *vm.Handlers // nil when no hypervisor hosts are configured
	svcMgr       *services.Handlers
	unitsMgr     *units.Handlers
	valeditMgr   *valedit.Handlers
	multiproxMgr *multiprox.Handlers
	unitsPoller  *units.Poller
	vmCache      *fleetstatus.VMCache // nil when fleet module is not configured
	debug        *DebugRing           // SSH command debug recorder

	// Session state for dashboard login.
	sessions     map[string]time.Time // token → expiry
	sessionUsers map[string]string    // token → authenticated username
	sessionMu    sync.RWMutex

	// Brute-force protection: per-IP failed login tracking.
	loginMu       sync.Mutex
	loginAttempts map[string]*loginAttempt

	// Probe host cache (M-5): EndpointSummary is expensive on large DBs; cache
	// for 30 s to avoid a full scan on every /api/v1/probe call.
	probeHostCache   []db.EndpointStat
	probeHostCacheAt time.Time
	probeHostCacheMu sync.RWMutex

	// In-memory auto-ban store for rate-limit offenders.
	autoBan *autoBanStore

	// Embedded vProx controller — nil when vProx is not configured.
	// Injected after construction via SetProxyController.
	proxyCtrl *vprox.Controller
}

// loginAttempt tracks failed login attempts for a single source IP.
type loginAttempt struct {
	count       int       // failed attempts since last reset
	lastAttempt time.Time // time of the most recent failed attempt
	lockedUntil time.Time
}

// New creates a Server, registers all routes, and returns a server ready to Start().
// fleetSvc is optional — pass nil to disable the fleet module routes.
func New(d *db.DB, enricher *intel.Enricher, ingester *ingest.Ingester, cfg config.Config, fleetSvc *fleet.Service, cfgPath, appVersion, appCommit, appBuildDate string) (*Server, error) {
	// Build a sub-filesystem over the embedded dist/ directory so the SPA
	// handler can serve Vite build artifacts directly.
	distFS, err := fs.Sub(webFS, "dist")
	if err != nil {
		return nil, fmt.Errorf("web: embed dist sub: %w", err)
	}

	s := &Server{
		db:            d,
		enricher:      enricher,
		ingester:      ingester,
		cfg:           cfg,
		home:          config.FindHome(),
		cfgPath:       cfgPath,
		version:       appVersion,
		commit:        appCommit,
		buildDate:     appBuildDate,
		sessions:      make(map[string]time.Time),
		sessionUsers:  make(map[string]string),
		loginAttempts: make(map[string]*loginAttempt),
		debug:         &DebugRing{},
	}
	s.autoBan = newAutoBanStore("", cfg.VOps.Intel.BanWhitelist) // NOPASSWD required; see sudoers config
	if fleetSvc != nil {
		s.fleet = api.New(fleetSvc, d.DB)
		s.fleet.SetDebug(s.debug)
		s.fleet.SetInfraDir(cfg.VOps.Push.InfraDir)
		s.fleetSvc = fleetSvc

		// Background VM status cache — polls all VMs every 60 s so that
		// HandleVMStatus returns instantly instead of SSHing on every request.
		s.vmCache = fleetstatus.NewVMCache()
		if d.DB != nil {
			s.vmCache.SetOnPoll(func(vms []fleetstatus.VMStatus) {
				for _, vm := range vms {
					if !vm.Online {
						continue
					}
					_ = db.InsertVMMetric(d.DB, vm.Name,
						vm.CPUPct, vm.MemPct, vm.StoragePct,
						vm.LoadAvg, vm.AptCount,
					)
				}
			})
		}
		s.fleet.SetVMCache(s.vmCache)
		// Always create the VM manager so routes are available even when no
		// hypervisor hosts are configured yet; it returns empty lists until
		// infra is saved and fleet config is reloaded.
		// Pass fleetSvc (not a config snapshot) so HandleListHosts always
		// reflects the current in-memory fleet config after a settings save.
		s.vmMgr = vm.NewHandlers(
			fleetSvc,
			d.DB,
			22,
			cfg.VOps.Push.Defaults.KeyPath,
			cfg.VOps.Push.Defaults.KnownHostsPath,
		)
		s.vmMgr.SetDebug(s.debug)
		s.vmMgr.SetAllowedOrigin(fmt.Sprintf("%s:%d", cfg.VOps.BindAddress, cfg.VOps.Port))
		if cfg.VOps.Push.Defaults.KnownHostsPath == "" {
			logging.Print("WRN", "vops/startup", "fleet SSH host key verification is disabled — set known_hosts_path in vops.toml to harden fleet connections")
		}
	}

	s.svcMgr = services.NewHandlers(d.DB)
	s.unitsMgr = units.NewHandlers(d.DB)
	s.valeditMgr = valedit.NewHandlers(d.DB)
	mpKey := multiprox.LoadOrGenerateKey(s.home + "/config/vops.key")
	s.multiproxMgr = multiprox.New(d.DB, mpKey)

	// Build the units poller — uses fleetSvc to resolve VM LAN IPs.
	lanIPFunc := func(vmName string) string {
		if fleetSvc == nil {
			return ""
		}
		vm := fleetSvc.FindVM(vmName)
		if vm == nil {
			return ""
		}
		return vm.DisplayLanIP()
	}
	s.unitsPoller = units.NewPoller(d.DB, lanIPFunc, 30*time.Second)

	mux := http.NewServeMux()

	// Login/logout routes — exempt from session check.
	mux.HandleFunc("POST /login", s.handleLoginSubmit)
	mux.HandleFunc("POST /logout", s.handleLogout)

	// Public metadata — no session required (used by login page before auth).
	mux.HandleFunc("GET /api/v1/version", s.handleAPIVersion)

	// Debug console routes — session-protected.
	mux.Handle("GET /api/v1/debug/mode", s.requireSession(http.HandlerFunc(s.handleAPIDebugMode)))
	mux.Handle("POST /api/v1/debug/mode", s.requireSession(http.HandlerFunc(s.handleAPIDebugMode)))
	mux.Handle("GET /api/v1/debug/events", s.requireSession(http.HandlerFunc(s.handleAPIDebugEvents)))

	// Static assets — exempt from session check.
	// Serve only the "static/" subtree to prevent path traversal to dist/.
	staticSub, err := fs.Sub(webFS, "static")
	if err != nil {
		return nil, fmt.Errorf("web: embed static sub: %w", err)
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))

	// Vite-built JS/CSS bundles — served directly from dist/assets/, no session required.
	// These must be session-exempt: the login page loads them before the user authenticates.
	assetsSub, err := fs.Sub(distFS, "assets")
	if err != nil {
		return nil, fmt.Errorf("web: embed dist/assets sub: %w", err)
	}
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServer(http.FS(assetsSub))))

	// SPA handler — serves the React app for all page routes.
	// GET /login is served without session check so users can access the login page.
	// GET /settings/wizard serves the embedded configwizard HTML (bypasses React Router).
	// GET / (catch-all) enforces session; Go redirects to /login if unauthenticated.
	spa := buildSPAHandler(distFS, s.cfg.VOps.BasePath, func() string { return s.cfg.VOps.UI.Theme })
	mux.HandleFunc("GET /login", spa)
	mux.Handle("GET /settings/wizard", s.requireSession(http.HandlerFunc(s.handleWizardPage)))
	mux.Handle("GET /", s.requireSession(http.HandlerFunc(spa)))

	// When base_path is set (e.g. "/vops" for sub-path proxy without prefix stripping),
	// also register the base_path-prefixed login and root routes without session checks.
	// Without this, the redirect to "<base_path>/login" hits the catch-all GET /,
	// which requires a session and immediately redirects again → infinite loop.
	if bp := s.cfg.VOps.BasePath; bp != "" {
		mux.HandleFunc("POST "+bp+"/login", s.handleLoginSubmit)
		mux.HandleFunc("GET "+bp+"/login", spa)
	}
	mux.Handle("GET /settings/api/config/current", s.requireSession(http.HandlerFunc(s.handleAPISettingsCurrent)))
	mux.Handle("POST /settings/api/config/import", s.requireSession(http.HandlerFunc(s.handleAPISettingsImport)))
	mux.Handle("POST /settings/api/config/remove", s.requireSession(http.HandlerFunc(s.handleAPISettingsRemove)))
	mux.Handle("POST /settings/api/config/apply", s.requireSession(http.HandlerFunc(s.handleAPISettingsApply)))
	mux.Handle("POST /settings/api/config/ports", s.requireSession(http.HandlerFunc(s.handleAPISettingsSave("ports"))))
	mux.Handle("POST /settings/api/config/settings", s.requireSession(http.HandlerFunc(s.handleAPISettingsSave("settings"))))
	mux.Handle("POST /settings/api/config/chain", s.requireSession(http.HandlerFunc(s.handleAPISettingsSave("chain"))))
	mux.Handle("POST /settings/api/config/vops", s.requireSession(http.HandlerFunc(s.handleAPISettingsSave("vops"))))
	mux.Handle("POST /settings/api/config/intel-keys", s.requireSession(http.HandlerFunc(s.handleAPIIntelKeys)))
	mux.Handle("POST /settings/api/config/fleet", s.requireSession(http.HandlerFunc(s.handleAPISettingsSave("fleet"))))
	mux.Handle("POST /settings/api/config/infra", s.requireSession(http.HandlerFunc(s.handleAPISettingsSave("infra"))))
	mux.Handle("POST /settings/api/config/backup", s.requireSession(http.HandlerFunc(s.handleAPISettingsSave("backup"))))
	mux.Handle("POST /settings/api/config/done", s.requireSession(http.HandlerFunc(s.handleAPISettingsDone)))
	mux.Handle("POST /settings/api/config/preferences", s.requireSession(http.HandlerFunc(s.handleAPISettingsPreferences)))
	mux.Handle("GET /settings/api/gen-api-key", s.requireSession(http.HandlerFunc(s.handleAPIGenAPIKey)))
	mux.Handle("POST /settings/api/hash-password", s.requireSession(http.HandlerFunc(s.handleAPIHashPassword)))
	mux.Handle("GET /settings/api/ssh-pub-key", s.requireSession(http.HandlerFunc(s.handleAPIGetSSHPubKey)))
	mux.Handle("POST /settings/api/gen-ssh-key", s.requireSession(http.HandlerFunc(s.handleAPIGenSSHKey)))

	// API routes — session-protected.
	mux.Handle("POST /api/v1/ingest", s.requireIngestAuth(http.HandlerFunc(s.handleAPIIngest)))
	mux.Handle("GET /api/v1/ingest/stats", s.requireIngestAuth(http.HandlerFunc(s.handleAPIArchiveStats)))
	mux.Handle("POST /api/v1/ingest/backup", s.requireIngestAuth(http.HandlerFunc(s.handleAPIBackupAndIngest)))
	mux.Handle("GET /api/v1/accounts", s.requireSession(http.HandlerFunc(s.handleAPIAccountList)))
	mux.Handle("GET /api/v1/accounts/{ip}", s.requireSession(http.HandlerFunc(s.handleAPIAccountDetail)))
	mux.Handle("POST /api/v1/enrich/{ip}", s.requireSession(http.HandlerFunc(s.handleAPIEnrich)))
	mux.Handle("POST /api/v1/osint/{ip}", s.requireSession(http.HandlerFunc(s.handleAPIosint)))
	mux.Handle("POST /api/v1/investigate/{ip}", s.requireSession(http.HandlerFunc(s.handleAPIInvestigate)))
	mux.Handle("POST /api/v1/block/{ip}", s.requireSession(http.HandlerFunc(s.handleAPIBlock)))
	mux.Handle("POST /api/v1/unblock/{ip}", s.requireSession(http.HandlerFunc(s.handleAPIUnblock)))
	mux.Handle("POST /api/v1/sever/{ip}", s.requireSession(http.HandlerFunc(s.handleAPISever)))
	mux.Handle("POST /api/v1/ufw/sync", s.requireSession(http.HandlerFunc(s.handleAPIUFWSync)))
	mux.Handle("GET /api/v1/stats", s.requireSession(http.HandlerFunc(s.handleAPIStats)))
	mux.Handle("GET /api/v1/chart", s.requireSession(http.HandlerFunc(s.handleAPIChart)))
	mux.Handle("GET /api/v1/probe", s.requireSession(http.HandlerFunc(s.handleAPIProbe)))

	// POST /api/v1/fleet/vms/scan is always registered so the UI never gets a
	// 405 Method Not Allowed from the Go 1.22 mux catch-all GET / pattern.
	// When fleet is not yet configured it returns 503 with a human-readable message.
	mux.Handle("POST /api/v1/fleet/vms/scan", s.requireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.fleet == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": "Fleet not configured — add a [[host]] entry in config/infra/<datacenter>.toml and restart vOps.",
			})
			return
		}
		s.fleet.HandleHypervisorScan(w, r)
	})))

	// Fleet module routes — only registered when fleet is configured.
	if s.fleet != nil {
		mux.Handle("GET /api/v1/fleet/vms",
			s.requireSession(http.HandlerFunc(s.fleet.HandleVMs)))
		mux.Handle("GET /api/v1/fleet/vms/status",
			s.requireSession(http.HandlerFunc(s.fleet.HandleVMStatus)))
		mux.Handle("GET /api/v1/fleet/chains",
			s.requireSession(http.HandlerFunc(s.fleet.HandleChains)))
		mux.Handle("GET /api/v1/fleet/chains/{chain}",
			s.requireSession(http.HandlerFunc(s.fleet.HandleChainStatus)))
		mux.Handle("GET /api/v1/fleet/deployments",
			s.requireSession(http.HandlerFunc(s.fleet.HandleDeployments)))
		mux.Handle("POST /api/v1/fleet/deploy",
			s.requireSession(http.HandlerFunc(s.fleet.HandleDeploy)))
		mux.Handle("GET /api/v1/fleet/chains/registered",
			s.requireSession(http.HandlerFunc(s.fleet.HandleRegisteredChains)))
		mux.Handle("POST /api/v1/fleet/chains/registered",
			s.requireSession(http.HandlerFunc(s.fleet.HandleRegisteredChains)))
		mux.Handle("DELETE /api/v1/fleet/chains/registered/{chain}",
			s.requireSession(http.HandlerFunc(s.fleet.HandleRegisteredChainDelete)))
		// POST alias for Apache environments that block DELETE method pass-through.
		mux.Handle("POST /api/v1/fleet/chains/registered/{chain}",
			s.requireSession(http.HandlerFunc(s.fleet.HandleRegisteredChainDelete)))
		mux.Handle("POST /api/v1/fleet/poll",
			s.requireSession(http.HandlerFunc(s.fleet.HandlePoll)))
		mux.Handle("POST /api/v1/fleet/vms/{name}/upgrade",
			s.requireSession(http.HandlerFunc(s.fleet.HandleVMUpgrade)))
		mux.Handle("GET /api/v1/fleet/vms/{name}/history",
			s.requireSession(http.HandlerFunc(s.fleet.HandleVMHistory)))
		mux.Handle("POST /api/v1/fleet/vms/register",
			s.requireSession(http.HandlerFunc(s.fleet.HandleRegisterDiscoveredVM)))
		mux.Handle("POST /api/v1/fleet/hosts/scan",
			s.requireSession(http.HandlerFunc(s.fleet.HandleHostScan)))
		mux.Handle("GET /api/v1/fleet/hosts",
			s.requireSession(http.HandlerFunc(s.fleet.HandleListHosts)))
		mux.Handle("POST /api/v1/fleet/hosts/{name}/upgrade",
			s.requireSession(http.HandlerFunc(s.fleet.HandleHostUpgrade)))
		mux.Handle("GET /api/v1/audit",
			s.requireSession(http.HandlerFunc(s.fleet.HandleListAudit)))
	}

	// VM Manager routes — only registered when hypervisor hosts are configured.
	if s.vmMgr != nil {
		mux.Handle("GET /api/v1/vm/hosts",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleListHosts)))
		mux.Handle("GET /api/v1/vm/hosts/{host}/domains",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleListDomains)))
		mux.Handle("POST /api/v1/vm/hosts/{host}/domains/{domain}/action",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleDomainAction)))
		mux.Handle("GET /api/v1/vm/hosts/{host}/domains/{domain}/stats",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleDomainStats)))
		mux.Handle("GET /api/v1/vm/hosts/{host}/domains/{domain}/snapshots",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleListSnapshots)))
		mux.Handle("POST /api/v1/vm/hosts/{host}/domains/{domain}/snapshots",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleCreateSnapshot)))
		mux.Handle("POST /api/v1/vm/hosts/{host}/domains/{domain}/snapshots/{snap}/revert",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleRevertSnapshot)))
		mux.Handle("DELETE /api/v1/vm/hosts/{host}/domains/{domain}/snapshots/{snap}",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleDeleteSnapshot)))
		// POST alias for DELETE — useful behind Apache reverse proxies.
		mux.Handle("POST /api/v1/vm/hosts/{host}/domains/{domain}/snapshots/{snap}/delete",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleDeleteSnapshot)))
		// VM lifecycle management.
		mux.Handle("DELETE /api/v1/vm/hosts/{host}/domains/{domain}",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleDeleteDomain)))
		mux.Handle("POST /api/v1/vm/hosts/{host}/domains/{domain}/delete",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleDeleteDomain)))
		mux.Handle("POST /api/v1/vm/hosts/{host}/domains/{domain}/resize",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleResizeDomain)))
		mux.Handle("POST /api/v1/vm/hosts/{host}/domains",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleCreateDomain)))
		// Network inspection.
		mux.Handle("GET /api/v1/vm/hosts/{host}/networks",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleListNetworks)))
		mux.Handle("GET /api/v1/vm/hosts/{host}/domains/{domain}/interfaces",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleDomainInterfaces)))
		// Disk management.
		mux.Handle("GET /api/v1/vm/hosts/{host}/domains/{domain}/disks",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleListDisks)))
		mux.Handle("POST /api/v1/vm/hosts/{host}/domains/{domain}/disks/resize",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleResizeDisk)))
		// QEMU guest agent.
		mux.Handle("GET /api/v1/vm/hosts/{host}/domains/{domain}/agent",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleGuestAgent)))
		mux.Handle("GET /api/v1/vm/hosts/{host}/domains/{domain}/agent/install",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleInstallGuestAgent)))
		// WebSocket shell — bidirectional SSH PTY session to a hypervisor host.
		mux.Handle("GET /api/v1/vm/shell",
			s.requireSession(http.HandlerFunc(s.vmMgr.HandleShell)))
	}

	// WebSocket shell — bidirectional SSH PTY session to a fleet VM (ProxyJump-aware).
	// Requires fleetSvc; gracefully returns 503 when fleet is not configured.
	mux.Handle("GET /api/v1/fleet/vmshell",
		s.requireSession(http.HandlerFunc(s.HandleVMShell)))

	// Intel auto-ban routes.
	mux.Handle("GET /api/v1/intel/banned",
		s.requireSession(http.HandlerFunc(s.handleAPIBannedList)))
	mux.Handle("DELETE /api/v1/intel/banned/{ip}",
		s.requireSession(http.HandlerFunc(s.handleAPIBannedUnban)))
	mux.Handle("POST /api/v1/intel/banned/{ip}/unban",
		s.requireSession(http.HandlerFunc(s.handleAPIBannedUnban)))

	// Services registry routes.
	// NOTE: These routes expose full CRUD for the services table, but no
	// background ingestion loop yet populates it automatically. Services are
	// managed exclusively via the API / SPA. See BRIEF.md §Services for the
	// planned polling integration.
	mux.Handle("GET /api/v1/services",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleList)))
	mux.Handle("POST /api/v1/services",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleCreate)))
	mux.Handle("GET /api/v1/services/{id}",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleGet)))
	mux.Handle("PUT /api/v1/services/{id}",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleUpdate)))
	// POST alias for Apache environments that block PUT method pass-through.
	mux.Handle("POST /api/v1/services/{id}/update",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleUpdate)))
	mux.Handle("DELETE /api/v1/services/{id}",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleDelete)))
	// POST alias for Apache environments that block DELETE method pass-through.
	mux.Handle("POST /api/v1/services/{id}/delete",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleDelete)))
	mux.Handle("POST /api/v1/services/{id}/status",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandlePushStatus)))
	mux.Handle("GET /api/v1/services/schema",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleSchema)))
	mux.Handle("GET /api/v1/services/{id}/eta",
		s.requireSession(http.HandlerFunc(s.svcMgr.HandleETA)))

	// Units registry routes.
	mux.Handle("GET /api/v1/units",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandleList)))
	// Create wraps units.HandleCreate + auto-mirror validators into services (vAleditor).
	mux.Handle("POST /api/v1/units",
		s.requireSession(http.HandlerFunc(s.handleUnitCreateWithMirror)))
	mux.Handle("GET /api/v1/units/{name}",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandleGet)))
	// Update wraps units.HandleUpdate + re-mirror validators into services (vAleditor).
	mux.Handle("PUT /api/v1/units/{name}",
		s.requireSession(http.HandlerFunc(s.handleUnitUpdateWithMirror)))
	// POST alias for Apache environments that block PUT method pass-through.
	mux.Handle("POST /api/v1/units/{name}/update",
		s.requireSession(http.HandlerFunc(s.handleUnitUpdateWithMirror)))
	mux.Handle("DELETE /api/v1/units/{name}",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandleDelete)))
	// POST alias for Apache environments that block DELETE method pass-through.
	mux.Handle("POST /api/v1/units/{name}/delete",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandleDelete)))
	mux.Handle("POST /api/v1/units/{name}/status",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandlePushStatus)))
	mux.Handle("GET /api/v1/units/{name}/status",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandleCurrentStatus)))
	mux.Handle("GET /api/v1/units/{name}/status/history",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandleStatusHistory)))
	mux.Handle("GET /api/v1/units/{name}/logs",
		s.requireSession(http.HandlerFunc(s.handleUnitLogStream)))
	mux.Handle("POST /api/v1/units/{name}/deploy",
		s.requireSession(http.HandlerFunc(s.handleUnitDeploy)))
	// DB reset endpoints — clear status history or wipe all units (fresh start).
	mux.Handle("POST /api/v1/units/reset-status",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandleResetStatus)))
	mux.Handle("POST /api/v1/units/reset-all",
		s.requireSession(http.HandlerFunc(s.unitsMgr.HandleResetAll)))

	// vAleditor — on-chain validator metadata editor (wallet + SSH).
	mux.Handle("GET /api/v1/valedit",
		s.requireSession(http.HandlerFunc(s.valeditMgr.HandleList)))
	mux.Handle("GET /api/v1/valedit/{name}",
		s.requireSession(http.HandlerFunc(s.valeditMgr.HandleGet)))
	mux.Handle("POST /api/v1/valedit/sync",
		s.requireSession(http.HandlerFunc(s.valeditMgr.HandleSync)))
	mux.Handle("POST /api/v1/valedit/{name}/preview",
		s.requireSession(http.HandlerFunc(s.handleValeditPreview)))
	mux.Handle("POST /api/v1/valedit/{name}/broadcast",
		s.requireSession(http.HandlerFunc(s.handleValeditBroadcast)))

	// Multi-vProx instance management routes.
	mux.Handle("GET /api/v1/multiprox",
		s.requireSession(http.HandlerFunc(s.multiproxMgr.HandleList)))
	mux.Handle("POST /api/v1/multiprox",
		s.requireSession(http.HandlerFunc(s.multiproxMgr.HandleCreate)))
	mux.Handle("DELETE /api/v1/multiprox/{name}",
		s.requireSession(http.HandlerFunc(s.multiproxMgr.HandleDelete)))
	mux.Handle("POST /api/v1/multiprox/{name}/delete",
		s.requireSession(http.HandlerFunc(s.multiproxMgr.HandleDelete)))
	mux.Handle("POST /api/v1/multiprox/{name}/ping",
		s.requireSession(http.HandlerFunc(s.multiproxMgr.HandlePing)))
	mux.Handle("POST /api/v1/multiprox/ping-all",
		s.requireSession(http.HandlerFunc(s.multiproxMgr.HandlePingAll)))
	mux.Handle("PUT /api/v1/multiprox/{name}",
		s.requireSession(http.HandlerFunc(s.multiproxMgr.HandleUpdate)))
	mux.Handle("POST /api/v1/multiprox/{name}/update",
		s.requireSession(http.HandlerFunc(s.multiproxMgr.HandleUpdate)))

	// Embedded vProx proxy management routes.
	mux.Handle("GET /api/v1/proxy/status",
		s.requireSession(http.HandlerFunc(s.handleProxyStatus)))
	mux.Handle("POST /api/v1/proxy/start",
		s.requireSession(http.HandlerFunc(s.handleProxyStart)))
	mux.Handle("POST /api/v1/proxy/stop",
		s.requireSession(http.HandlerFunc(s.handleProxyStop)))
	mux.Handle("POST /api/v1/proxy/restart",
		s.requireSession(http.HandlerFunc(s.handleProxyRestart)))
	mux.Handle("GET /api/v1/proxy/config",
		s.requireSession(http.HandlerFunc(s.handleProxyConfig)))
	mux.Handle("POST /api/v1/proxy/config",
		s.requireSession(http.HandlerFunc(s.handleProxyConfig)))
	mux.Handle("GET /api/v1/proxy/logs",
		s.requireSession(http.HandlerFunc(s.handleProxyLogs)))

	readTimeout := time.Duration(cfg.VOps.Server.ReadTimeoutSec) * time.Second
	writeTimeout := time.Duration(cfg.VOps.Server.WriteTimeoutSec) * time.Second

	s.httpSrv = &http.Server{
		Addr:         fmt.Sprintf("%s:%d", cfg.VOps.BindAddress, cfg.VOps.Port),
		Handler:      s.debugHTTPMiddleware(withRequestID(securityHeaders(withCSRF(mux, cfg.VOps.BasePath, s.validAPIKey)))),
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
	}

	if cfg.VOps.Intel.AutoBanEnabled {
		threshold := cfg.VOps.Intel.AutoBanThreshold
		if threshold <= 0 {
			threshold = defaultAutoBanThreshold
		}
		banDur := time.Duration(cfg.VOps.Intel.BanDurationSeconds) * time.Second
		if banDur <= 0 && !cfg.VOps.Intel.BanPermanent {
			banDur = defaultBanDuration
		}
		isPermanent := cfg.VOps.Intel.BanPermanent
		go func() {
			t := time.NewTicker(2 * time.Minute)
			defer t.Stop()
			for range t.C {
				s.autoBanSweep(threshold, banDur, isPermanent)
			}
		}()
	}

	// Background session sweep — removes orphaned expired tokens every hour.
	go func() {
		t := time.NewTicker(1 * time.Hour)
		defer t.Stop()
		for range t.C {
			now := time.Now()
			s.sessionMu.Lock()
			for token, expiry := range s.sessions {
				if now.After(expiry) {
					delete(s.sessions, token)
					delete(s.sessionUsers, token)
				}
			}
			s.sessionMu.Unlock()
		}
	}()

	return s, nil
}

// SetProxyController injects an optional vProx controller into the web server.
// Call this after New() and before Start(). Passing nil is a no-op.
func (s *Server) SetProxyController(c *vprox.Controller) {
	if c != nil {
		s.proxyCtrl = c
	}
}

// Start begins listening on the configured port. It blocks until the
// server is shut down or encounters a fatal error.
func (s *Server) Start() error {
	if !s.authEnabled() {
		logging.Print("WRN", "web", "⚠ AUTH DISABLED — no AllowedGroups or PasswordHash configured. "+
			"Dashboard login is bypassed. Set AllowedGroups or PasswordHash in vops.toml to enable authentication.")
	}
	s.unitsPoller.Start()
	if s.vmCache != nil {
		s.vmCache.Start(func() *fleetconfig.Config {
			if s.fleetSvc == nil {
				return nil
			}
			return s.fleetSvc.Config()
		}, 60*time.Second)
	}
	return s.httpSrv.ListenAndServe()
}

// requireSession redirects to /login if no valid session cookie is present.
// Auth is skipped when neither PAM groups nor a legacy password hash is configured.
func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authEnabled() {
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie("vops_session")
		if err != nil || !s.validSession(cookie.Value) {
			if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/settings/api/") {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			http.Redirect(w, r, s.cfg.VOps.BasePath+"/login", http.StatusFound)
			return
		}
		// Inject the authenticated username (not the opaque token) as the
		// audit actor so downstream handlers attribute actions to the operator.
		s.sessionMu.RLock()
		username := s.sessionUsers[cookie.Value]
		s.sessionMu.RUnlock()
		if username == "" {
			username = "unknown"
		}
		ctx := context.WithValue(r.Context(), ctxkeys.Actor, username)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requireIngestAuth allows either a valid session OR a matching X-API-Key header.
// This is the machine-to-machine path: vProx (or a script) can POST logs to
// /api/v1/ingest without a browser session by presenting the configured
// [vops.auth] api_key. If no API key is configured, falls back to session auth.
func (s *Server) requireIngestAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key := strings.TrimSpace(r.Header.Get("X-API-Key")); key != "" && s.validAPIKey(key) {
			ctx := context.WithValue(r.Context(), ctxkeys.Actor, "api")
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		s.requireSession(next).ServeHTTP(w, r)
	})
}

// validAPIKey reports whether key matches the configured [vops.auth] api_key
// using a constant-time comparison. A configured empty key disables API-key auth.
func (s *Server) validAPIKey(key string) bool {
	cfgKey := s.cfg.VOps.Auth.APIKey
	if cfgKey == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(key), []byte(cfgKey)) == 1
}

// newSession creates a new opaque session token (32 bytes of entropy) with 24h TTL for username.
func (s *Server) newSession(username string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("web: newSession rand: %w", err)
	}
	token := hex.EncodeToString(raw)
	s.sessionMu.Lock()
	s.sessions[token] = time.Now().Add(24 * time.Hour)
	s.sessionUsers[token] = username
	s.sessionMu.Unlock()
	return token, nil
}

// validSession reports whether token exists and has not expired.
// Expired tokens are removed from the map to prevent unbounded growth.
func (s *Server) validSession(token string) bool {
	s.sessionMu.RLock()
	expiry, ok := s.sessions[token]
	s.sessionMu.RUnlock()
	if !ok {
		return false
	}
	if time.Now().After(expiry) {
		s.sessionMu.Lock()
		delete(s.sessions, token)
		delete(s.sessionUsers, token)
		s.sessionMu.Unlock()
		return false
	}
	return true
}

// deleteSession removes a session token.
func (s *Server) deleteSession(token string) {
	s.sessionMu.Lock()
	delete(s.sessions, token)
	delete(s.sessionUsers, token)
	s.sessionMu.Unlock()
}

// authEnabled reports whether dashboard login is required.
func (s *Server) authEnabled() bool {
	return len(s.cfg.VOps.Auth.AllowedGroups) > 0 || s.cfg.VOps.Auth.PasswordHash != ""
}

// checkCredentials authenticates username + password.
//
// Primary path (PAM via SSH): dials localhost sshd, which evaluates the
// credentials through the system PAM stack.  On success the user's group
// membership is verified against AuthConfig.AllowedGroups.
//
// Fallback (legacy bcrypt): used only when AllowedGroups is empty and a
// PasswordHash is present in the config (backward-compatible with existing
// single-user deployments).
func (s *Server) checkCredentials(username, password string) bool {
	auth := s.cfg.VOps.Auth

	if len(auth.AllowedGroups) > 0 {
		return s.pamCheckCredentials(username, password, auth.AllowedGroups, auth.SSHPort)
	}

	// Legacy bcrypt fallback for deployments that haven't migrated to PAM.
	if auth.PasswordHash != "" {
		if username != auth.Username {
			return false
		}
		return bcrypt.CompareHashAndPassword([]byte(auth.PasswordHash), []byte(password)) == nil
	}
	return false
}

// pamCheckCredentials dials localhost sshd with password auth (which invokes
// the system PAM stack), then checks the authenticated user's groups.
// It is safe to call from a hot path — it opens and immediately closes a
// short-lived SSH connection with a 5 s timeout.
func (s *Server) pamCheckCredentials(username, password string, allowedGroups []string, sshPort int) bool {
	if sshPort == 0 {
		sshPort = 22
	}
	sshCfg := &gossh.ClientConfig{
		User:            username,
		Auth:            []gossh.AuthMethod{gossh.Password(password)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec // localhost-only dial
		Timeout:         5 * time.Second,
	}
	client, err := gossh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", sshPort), sshCfg)
	if err != nil {
		// Authentication failure or sshd unavailable.
		return false
	}
	defer client.Close()

	sess, err := client.NewSession()
	if err != nil {
		return false
	}
	defer sess.Close()

	out, err := sess.Output("id -Gn")
	if err != nil {
		return false
	}

	userGroups := strings.Fields(string(out))
	for _, allowed := range allowedGroups {
		for _, g := range userGroups {
			if g == allowed {
				return true
			}
		}
	}
	return false
}

// checkLoginLock returns (true, retryAfterSeconds) when clientIP is locked out,
// (false, 0) otherwise. Stale entries older than 30 min are pruned on each call.
func (s *Server) checkLoginLock(clientIP string) (locked bool, retryAfter int) {
	const lockDuration = 5 * time.Minute
	const staleCutoff = 30 * time.Minute

	s.loginMu.Lock()
	defer s.loginMu.Unlock()

	now := time.Now()
	// Prune stale entries.
	for ip, att := range s.loginAttempts {
		if att.lockedUntil.IsZero() {
			// Not locked — prune if no failure recorded in the last 30 min.
			if now.Sub(att.lastAttempt) > staleCutoff {
				delete(s.loginAttempts, ip)
			}
			continue
		}
		// Locked — prune once the lock has been expired for > 30 min.
		if now.Sub(att.lockedUntil) > staleCutoff {
			delete(s.loginAttempts, ip)
		}
	}

	att, ok := s.loginAttempts[clientIP]
	if !ok || att.lockedUntil.IsZero() {
		return false, 0
	}
	if now.Before(att.lockedUntil) {
		remaining := int(att.lockedUntil.Sub(now).Seconds()) + 1
		return true, remaining
	}
	// Lock expired — reset.
	att.count = 0
	att.lockedUntil = time.Time{}
	return false, 0
}

// recordLoginFailure increments the failed attempt counter for clientIP.
// After 5 failures, the IP is locked out for 5 minutes.
func (s *Server) recordLoginFailure(clientIP string) {
	const maxAttempts = 5
	const lockDuration = 5 * time.Minute

	s.loginMu.Lock()
	defer s.loginMu.Unlock()

	att, ok := s.loginAttempts[clientIP]
	if !ok {
		att = &loginAttempt{}
		s.loginAttempts[clientIP] = att
	}
	att.count++
	att.lastAttempt = time.Now()
	if att.count >= maxAttempts {
		att.lockedUntil = time.Now().Add(lockDuration)
		att.count = 0
	}
}

// clearLoginAttempts resets the failure counter for clientIP on successful login.
func (s *Server) clearLoginAttempts(clientIP string) {
	s.loginMu.Lock()
	delete(s.loginAttempts, clientIP)
	s.loginMu.Unlock()
}

// withRequestID ensures every request carries a correlation ID in both the
// incoming request header (X-Request-ID) and the outgoing response header.
// If the upstream reverse proxy forwards an existing ID it is reused; otherwise
// a new compact hex ID is generated. Handlers can read it via
// logging.EnsureRequestID(r) without redundant generation.
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := logging.EnsureRequestID(r)
		logging.SetResponseRequestID(w, id)
		next.ServeHTTP(w, r)
	})
}

// securityHeaders adds standard HTTP security headers to every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		// connect-src allows public chain REST/RPC for Keplr/Rabby wallet path (vAleditor).
		h.Set("Content-Security-Policy",
			"default-src 'self';"+
				" script-src 'self';"+
				" style-src 'self' 'unsafe-inline' https://fonts.googleapis.com;"+
				" img-src 'self' data:;"+
				" connect-src 'self' https: http: wss: ws: https://cosmos.directory;"+
				" font-src 'self' https://fonts.gstatic.com;")
		next.ServeHTTP(w, r)
	})
}

// Shutdown performs a graceful shutdown, waiting for in-flight requests
// to complete or the context to expire. Also stops background pollers.
func (s *Server) Shutdown(ctx context.Context) error {
	s.unitsPoller.Stop()
	if s.vmCache != nil {
		s.vmCache.Stop()
	}
	return s.httpSrv.Shutdown(ctx)
}

// handleAPIVersion returns build metadata — public endpoint, no session required.
// Used by the login page to display the current version and build info.
func (s *Server) handleAPIVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"version":    s.version,
		"commit":     s.commit,
		"build_date": s.buildDate,
	})
}

// buildSPAHandler returns an http.HandlerFunc that serves the React SPA.
//
// Requests for files that exist in distFS (JS bundles, CSS, images) are served
// directly. All other paths fall back to index.html so that React Router can
// handle client-side navigation.
//
// basePath is injected as <meta name="vops-base" content="..."> into index.html
// so the SPA client can build correct API URLs when served under a sub-path proxy
// (e.g. Apache ProxyPass /vlog/ → http://127.0.0.1:8889/ with prefix stripping).
//
// themeFunc is called per-request to inject the current theme as
// <meta name="vops-theme" content="..."> so the SPA can apply it before first paint.
func buildSPAHandler(distFS fs.FS, basePath string, themeFunc func() string) http.HandlerFunc {
	// Pre-read and patch index.html once at startup for the static basePath meta.
	indexHTML, err := fs.ReadFile(distFS, "index.html")
	if err != nil {
		panic("web: dist/index.html missing from embed: " + err.Error())
	}
	metaTag := `<meta name="vops-base" content="` + basePath + `">`
	// Inject <base> so Vite's relative './assets/...' URLs resolve from the app
	// root rather than the current route directory (nested routes like
	// /accounts/:ip would otherwise resolve to /accounts/assets/... and 404).
	baseHref := basePath
	if baseHref == "" {
		baseHref = "/"
	} else {
		baseHref += "/"
	}
	baseTag := `<base href="` + baseHref + `">`
	basePatched := bytes.ReplaceAll(indexHTML, []byte("</head>"), []byte(baseTag+metaTag+"</head>"))

	fileServer := http.FileServer(http.FS(distFS))
	return func(w http.ResponseWriter, r *http.Request) {
		// Normalise the URL path and resolve the file name relative to dist/.
		upath := path.Clean("/" + strings.TrimPrefix(r.URL.Path, "/"))
		name := strings.TrimPrefix(upath, "/")
		if name == "" {
			name = "."
		}

		// If the file exists in dist/ and is not a directory, serve it directly.
		f, err := distFS.Open(name)
		if err == nil {
			st, statErr := f.Stat()
			f.Close()
			if statErr == nil && !st.IsDir() {
				// Vite content-hashes JS/CSS filenames → safe to cache forever.
				if strings.HasPrefix(upath, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		// Inject active theme per-request so CSS can apply it before first paint.
		theme := themeFunc()
		themeMeta := `<meta name="vops-theme" content="` + theme + `">`
		patchedHTML := bytes.ReplaceAll(basePatched, []byte("</head>"), []byte(themeMeta+"</head>"))

		// Fallback: serve patched index.html for all React Router paths.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(patchedHTML))
	}
}
