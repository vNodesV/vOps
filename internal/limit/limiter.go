package limit

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/vNodesV/vOps/internal/geo"
	applog "github.com/vNodesV/vOps/internal/logging"
)

// OnRateLimitHit is called (if non-nil) each time a 429 response is served.
// Wire up in main.go: limit.OnRateLimitHit = metrics.RecordRateLimitHit
var OnRateLimitHit func()

// RateSpec defines a requests-per-second (RPS) budget and a burst size.
type RateSpec struct {
	RPS   float64
	Burst int
}

// AutoRule controls automatic IP quarantine (auto-override) behavior.
type AutoRule struct {
	Threshold int           // N requests
	Window    time.Duration // within this time window
	Penalty   RateSpec      // apply this override
	TTL       time.Duration // for this long
}

// IPLimiter is an IP-aware rate limiter middleware with per-IP overrides.
type IPLimiter struct {
	defaults  RateSpec
	overrides sync.Map // ip(string) -> RateSpec (manual + auto)

	// limiter pool per ip.
	pool sync.Map // ip(string) -> *rate.Limiter

	// elevated-but-bounded limiter pool for referer-bypass requests.
	refererPool sync.Map // ip(string) -> *rate.Limiter
	refererSeen sync.Map // ip(string) -> time.Time (last use)

	// auto-quarantine
	autoRule    *AutoRule
	autoState   sync.Map // ip -> *strikeState
	autoExpiry  sync.Map // ip -> time.Time (when to remove override)
	enforceAuto bool     // true when autoRule != nil

	// sampled "allow" logs
	allowLogEvery time.Duration
	lastAllowLog  sync.Map // ip -> time.Time

	// sweeper
	sweepDone chan struct{} // closed to stop sweeper goroutine

	// logging
	logger     *log.Logger
	logFile    *os.File
	mirrorMain bool // also echo important events into main log (global log package)

	// client IP extraction
	trustProxy     bool         // prefer CF-Connecting-IP / Forwarded / X-Forwarded-For
	trustedProxies []*net.IPNet // SEC-H3: CIDR allowlist; XFF trusted only from these sources
	ipHeader       string       // explicit header (e.g., X-Real-IP)

	// behavior
	enforceDefaults       bool            // if true, defaults also 429 via Allow(); else Wait()
	bypassIPs             map[string]bool // IPs that skip rate limiting entirely
	refererBypassPrefixes []string        // elevated-budget rate limit when Referer matches a prefix

	// JSONL filter
	logImportantOnly bool

	// time source
	now func() time.Time
}

type strikeState struct {
	mu        sync.Mutex
	count     int
	windowEnd time.Time
}

// Option configures an IPLimiter.
type Option func(*IPLimiter)

// WithLogPath sets the JSONL log path (default: $VPROX_HOME/data/logs/rate-limit.jsonl).
//
// Log format (JSONL - one JSON object per line):
//
//	{
//	  "ts": "2025-01-15T10:30:45.123456Z",
//	  "level": "ERROR|WARN|INFO|DEBUG",
//	  "event": "429|auto-override-add|auto-override-expire|allow-sample|...",
//	  "reason": "429|auto-override-add|auto-override-expire|allow-sample|...",
//	  "ip": "192.0.2.1",
//	  "country": "US",
//	  "asn": "AS1234",
//	  "method": "GET",
//	  "path": "/rpc",
//	  "host": "api.example.com",
//	  "user_agent": "curl/7.64.1",
//	  "ua": "curl/7.64.1",
//	  "rps": 25.0,
//	  "burst": 100
//	}
//
// Mirror log (when enabled) writes to main log in standard format:
//
//	ts="..." level="ERROR" component="limiter" event="429" reason="429" ip="192.0.2.1" country="US" asn="AS1234" method="GET" path="/rpc" host="api.example.com" rps=25 burst=100 ua="curl/7.64.1"
func WithLogPath(p string) Option {
	return func(l *IPLimiter) {
		if l.logFile != nil {
			_ = l.logFile.Close()
			l.logFile = nil
		}
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			log.Printf("[limit] warn: cannot open log file %q: %v", p, err)
			return
		}
		l.logFile = f
		l.logger = log.New(f, "", 0)
	}
}

// WithTrustProxy enables proxy-aware IP detection (default: false).
func WithTrustProxy(trust bool) Option {
	return func(l *IPLimiter) { l.trustProxy = trust }
}

// WithIPHeader uses a specific header for client IP first (e.g., "X-Real-IP").
func WithIPHeader(header string) Option {
	return func(l *IPLimiter) { l.ipHeader = header }
}

// WithTrustedProxies sets the CIDR list of trusted reverse proxies.
// When set, proxy headers (X-Forwarded-For, CF-Connecting-IP, Forwarded)
// are only trusted if RemoteAddr falls within one of these networks.
// If trustProxy is true but this list is empty, current behavior is preserved
// (all proxy headers trusted) with a one-time startup warning.
func WithTrustedProxies(cidrs []string) Option {
	return func(l *IPLimiter) {
		for _, cidr := range cidrs {
			_, network, err := net.ParseCIDR(cidr)
			if err != nil {
				log.Printf("[limit] warn: invalid trusted_proxy CIDR %q: %v", cidr, err)
				continue
			}
			l.trustedProxies = append(l.trustedProxies, network)
		}
	}
}

// WithNow overrides the time source (primarily for tests).
func WithNow(f func() time.Time) Option {
	return func(l *IPLimiter) { l.now = f }
}

// WithDefaultActionDrop makes defaults enforce 429 instead of Wait().
func WithDefaultActionDrop() Option {
	return func(l *IPLimiter) { l.enforceDefaults = true }
}

// WithBypassIPs registers IPs that skip rate limiting entirely (e.g. trusted crawlers).
func WithBypassIPs(ips []string) Option {
	return func(l *IPLimiter) {
		l.bypassIPs = make(map[string]bool, len(ips))
		for _, ip := range ips {
			if net.ParseIP(strings.TrimSpace(ip)) != nil {
				l.bypassIPs[strings.TrimSpace(ip)] = true
			}
		}
	}
}

// WithRefererBypassPrefixes registers URL prefixes that receive an elevated
// (but still bounded) rate budget when the request's Referer header matches a
// prefix (e.g., "https://ping.pub/"). Referer is client-controlled, so this is
// intentionally NOT an unlimited bypass: matching requests get 10x the default
// rate and 5x the default burst, and are still subject to a hard 429 ceiling.
func WithRefererBypassPrefixes(prefixes []string) Option {
	return func(l *IPLimiter) {
		for _, p := range prefixes {
			p = strings.TrimSpace(p)
			if p != "" {
				l.refererBypassPrefixes = append(l.refererBypassPrefixes, p)
			}
		}
	}
}

// WithAllowLogEvery enables sampled "allow" logging (e.g., 5*time.Second). 0 disables.
func WithAllowLogEvery(d time.Duration) Option {
	return func(l *IPLimiter) { l.allowLogEvery = d }
}

// WithAutoQuarantine enables auto adding IPs that exceed a threshold in a window.
func WithAutoQuarantine(rule AutoRule) Option {
	return func(l *IPLimiter) {
		l.autoRule = &rule
		l.enforceAuto = true
	}
}

// WithLogOnlyImportant filters JSONL to ERROR/WARN events: 429, auto-add, auto-expire, wait-canceled.
// INFO and DEBUG events are only logged when this option is not set.
func WithLogOnlyImportant() Option {
	return func(l *IPLimiter) { l.logImportantOnly = true }
}

// WithMirrorToMainLog mirrors important limiter events to main.log via the global logger.
//
// Format: ts=<...> level=<...> component="limiter" event=<TYPE> reason=<TYPE> ip=<...> ...
// where level is ERROR, WARN, INFO, or DEBUG based on event type.
func WithMirrorToMainLog() Option {
	return func(l *IPLimiter) { l.mirrorMain = true }
}

// New creates an IPLimiter with global defaults and per-IP overrides.
func New(defaults RateSpec, overrides map[string]RateSpec, opts ...Option) *IPLimiter {
	l := &IPLimiter{
		defaults:   defaults,
		trustProxy: false,
		ipHeader:   "",
		now:        time.Now,
		sweepDone:  make(chan struct{}),
	}
	// default logger to stderr; replaced by WithLogPath below
	l.logger = log.New(os.Stderr, "", 0)
	// ensure default log path unless overridden
	WithLogPath(defaultLogPath())(l)

	for ip, spec := range overrides {
		l.overrides.Store(ip, spec)
	}
	for _, opt := range opts {
		opt(l)
	}
	// Eager startup check: warn once at construction if trust_proxy is on but no
	// trusted_proxies CIDR list is configured. This is visible in the startup log
	// before any requests arrive, which is the correct time to surface it.
	if l.trustProxy && len(l.trustedProxies) == 0 {
		log.Printf("[limit] WARN: trust_proxy enabled but no trusted_proxies configured — trusting all proxy headers")
	}
	go l.sweepLoop()
	return l
}

func defaultLogPath() string {
	if v := strings.TrimSpace(os.Getenv("VOPS_HOME")); v != "" {
		return filepath.Join(v, "data", "logs", "rate-limit.jsonl")
	}
	if v := strings.TrimSpace(os.Getenv("VPROX_HOME")); v != "" { // legacy
		return filepath.Join(v, "data", "logs", "rate-limit.jsonl")
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return filepath.Join(h, ".vOps", "data", "logs", "rate-limit.jsonl")
	}
	return "logs/rate-limit.jsonl"
}

// maskIP redacts the host-specific portion of an IP for debug/non-audit logs.
// IPv4: "1.2.3.4" → "1.2.3.x"   IPv6: "2001:db8::1" → "2001:db8::x"
func maskIP(ip string) string {
	if i := strings.LastIndex(ip, "."); i != -1 {
		return ip[:i+1] + "x"
	}
	if i := strings.LastIndex(ip, ":"); i != -1 {
		return ip[:i+1] + "x"
	}
	return "[masked]"
}

// ----- status context plumbing -----
type ctxKey int

const ctxStatusKey ctxKey = iota

// StatusOf returns "ok" if no status was set by the limiter.
func StatusOf(r *http.Request) string {
	if v := r.Context().Value(ctxStatusKey); v != nil {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return "ok"
}

// Middleware wraps an http.Handler with IP rate limiting + auto-quarantine.
func (l *IPLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := applog.EnsureRequestID(r)
		applog.SetResponseRequestID(w, requestID)

		ip := l.clientIP(r)

		// Bypass list: skip rate limiting entirely for trusted IPs.
		if l.bypassIPs[ip] {
			r = r.WithContext(context.WithValue(r.Context(), ctxStatusKey, "bypass"))
			next.ServeHTTP(w, r)
			return
		}

		// Referer-elevated budget: Referer is spoofable, so matching requests
		// get a higher bounded rate rather than an unlimited bypass.
		if len(l.refererBypassPrefixes) > 0 {
			referer := r.Header.Get("Referer")
			for _, prefix := range l.refererBypassPrefixes {
				if referer != "" && strings.HasPrefix(referer, prefix) {
					rl := l.refererLimiterFor(ip)
					if !rl.Allow() {
						l.logAccessLimited(ip, r, "RATE_LIMIT_EXCEEDED")
						w.Header().Set("Retry-After", "1")
						w.Header().Set("X-RateLimit-Status", "blocked")
						http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
						l.logEvent(ip, r, "429")
						if OnRateLimitHit != nil {
							OnRateLimitHit()
						}
						return
					}
					w.Header().Set("X-RateLimit-Status", "elevated")
					r = r.WithContext(context.WithValue(r.Context(), ctxStatusKey, "bypass"))
					next.ServeHTTP(w, r)
					return
				}
			}
		}

		// expire any auto override
		l.autoMaybeExpire(ip, r)
		// count for auto rule
		l.autoMaybeFlag(ip, r)

		lim := l.limiterFor(ip)

		// optional debug line
		if os.Getenv("LIMIT_DEBUG") == "1" {
			dbg := map[string]any{
				"ts":           l.now().UTC().Format(time.RFC3339Nano),
				"level":        "DEBUG",
				"event":        "limiter-debug",
				"request_id":   requestID,
				"ip":           maskIP(ip),
				"has_override": l.hasOverride(ip),
				"path":         r.URL.Path,
				"method":       r.Method,
			}
			if b, _ := json.Marshal(dbg); b != nil {
				l.logger.Println(string(b))
			}
		}

		// STRICT MODE for overrides (manual or auto): use Allow() => 429
		if l.hasOverride(ip) {
			if !lim.Allow() {
				l.logAccessLimited(ip, r, "RATE_LIMIT_EXCEEDED")
				w.Header().Set("Retry-After", "1")
				w.Header().Set("X-RateLimit-Status", "blocked")
				http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
				l.logEvent(ip, r, "429")
				if OnRateLimitHit != nil {
					OnRateLimitHit()
				}
				return
			}
			w.Header().Set("X-RateLimit-Status", "limited")
			r = r.WithContext(context.WithValue(r.Context(), ctxStatusKey, "limited"))
			next.ServeHTTP(w, r)
			l.maybeLogAllow(ip, r)
			return
		}

		// DEFAULTS: either Allow() (drop) or Wait() (smooth)
		if l.enforceDefaults {
			if !lim.Allow() {
				l.logAccessLimited(ip, r, "RATE_LIMIT_EXCEEDED")
				w.Header().Set("Retry-After", "1")
				w.Header().Set("X-RateLimit-Status", "blocked")
				http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
				l.logEvent(ip, r, "429")
				if OnRateLimitHit != nil {
					OnRateLimitHit()
				}
				return
			}
			// Allowed under defaults → status=ok
			w.Header().Set("X-RateLimit-Status", "ok")
			r = r.WithContext(context.WithValue(r.Context(), ctxStatusKey, "ok"))
			next.ServeHTTP(w, r)
			l.maybeLogAllow(ip, r)
			return
		}

		// Smoothing mode (no 429; Wait blocks until token available).
		if err := lim.Wait(r.Context()); err != nil {
			l.logAccessLimited(ip, r, "REQUEST_CANCELED")
			w.Header().Set("X-RateLimit-Status", "blocked")
			http.Error(w, "request canceled", http.StatusTooManyRequests)
			l.logEvent(ip, r, "wait-canceled")
			if OnRateLimitHit != nil {
				OnRateLimitHit()
			}
			return
		}
		w.Header().Set("X-RateLimit-Status", "ok")
		r = r.WithContext(context.WithValue(r.Context(), ctxStatusKey, "ok"))
		next.ServeHTTP(w, r)
		l.maybeLogAllow(ip, r)
	})
}

// SetOverride adds/updates a per-IP RateSpec at runtime (resets cached limiter).
func (l *IPLimiter) SetOverride(ip string, spec RateSpec) error {
	if net.ParseIP(ip) == nil {
		return errors.New("invalid ip")
	}
	l.overrides.Store(ip, spec)
	l.pool.Delete(ip)
	return nil
}

// DeleteOverride removes a per-IP override (falls back to defaults).
func (l *IPLimiter) DeleteOverride(ip string) {
	l.overrides.Delete(ip)
	l.pool.Delete(ip)
}

// Close releases resources (e.g., log file).
func (l *IPLimiter) Close() error {
	close(l.sweepDone)
	if l.logFile != nil {
		return l.logFile.Close()
	}
	return nil
}

// sweepLoop periodically evicts stale entries from sync.Maps to prevent
// unbounded memory growth (~5 min interval).
func (l *IPLimiter) sweepLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			l.sweep()
		case <-l.sweepDone:
			return
		}
	}
}

func (l *IPLimiter) sweep() {
	now := l.now()
	staleThreshold := now.Add(-10 * time.Minute)

	// Evict expired auto-overrides and their state
	l.autoExpiry.Range(func(key, val any) bool {
		ip := key.(string)
		exp := val.(time.Time)
		if now.After(exp) {
			l.autoExpiry.Delete(ip)
			l.autoState.Delete(ip)
			l.overrides.Delete(ip)
			l.pool.Delete(ip) // force fresh limiter on next request
		}
		return true
	})

	// Evict stale allow-log timestamps
	l.lastAllowLog.Range(func(key, val any) bool {
		ts := val.(time.Time)
		if ts.Before(staleThreshold) {
			l.lastAllowLog.Delete(key)
		}
		return true
	})

	// Evict idle referer-bypass limiter entries (no use in 10 minutes).
	l.refererSeen.Range(func(key, val any) bool {
		ip := key.(string)
		if ts, ok := val.(time.Time); ok && ts.Before(staleThreshold) {
			l.refererSeen.Delete(ip)
			l.refererPool.Delete(ip)
		}
		return true
	})

	// Evict idle pool entries (IPs with no override and no recent activity).
	// We can't track "last used" without adding overhead, so we evict entries
	// that have no override and no auto-state — they'll be recreated on demand.
	l.pool.Range(func(key, val any) bool {
		ip := key.(string)
		if _, hasOverride := l.overrides.Load(ip); hasOverride {
			return true // keep: has override
		}
		if _, hasAuto := l.autoState.Load(ip); hasAuto {
			return true // keep: has auto state
		}
		l.pool.Delete(ip)
		return true
	})

	// SEC-M6: evict stale autoState entries — IPs whose strike window expired
	// and that have no active auto-override (never escalated or already expired).
	if l.enforceAuto {
		l.autoState.Range(func(key, val any) bool {
			ip := key.(string)
			if _, hasExpiry := l.autoExpiry.Load(ip); hasExpiry {
				return true // keep: active auto-override will clean up on expiry
			}
			s := val.(*strikeState)
			s.mu.Lock()
			stale := !s.windowEnd.IsZero() && now.After(s.windowEnd)
			s.mu.Unlock()
			if stale {
				l.autoState.Delete(ip)
			}
			return true
		})
	}
}

// --- internals ---

func (l *IPLimiter) hasOverride(ip string) bool {
	_, ok := l.overrides.Load(ip)
	return ok
}

func (l *IPLimiter) limiterFor(ip string) *rate.Limiter {
	if v, ok := l.pool.Load(ip); ok {
		return v.(*rate.Limiter)
	}
	spec := l.defaults
	if o, ok := l.overrides.Load(ip); ok {
		spec = o.(RateSpec)
	}
	// guard: burst must be >= 1 for Allow/Wait to function
	if spec.Burst < 1 {
		spec.Burst = 1
	}
	lim := rate.NewLimiter(rate.Limit(spec.RPS), spec.Burst)
	actual, _ := l.pool.LoadOrStore(ip, lim)
	return actual.(*rate.Limiter)
}

// refererLimiterFor returns the bounded elevated-budget limiter for a
// referer-bypass request (10x default RPS, 5x default burst).
func (l *IPLimiter) refererLimiterFor(ip string) *rate.Limiter {
	l.refererSeen.Store(ip, l.now())
	if v, ok := l.refererPool.Load(ip); ok {
		return v.(*rate.Limiter)
	}
	rps := l.defaults.RPS * 10
	if rps < 10 {
		rps = 10
	}
	burst := l.defaults.Burst * 5
	if burst < 20 {
		burst = 20
	}
	lim := rate.NewLimiter(rate.Limit(rps), burst)
	actual, _ := l.refererPool.LoadOrStore(ip, lim)
	return actual.(*rate.Limiter)
}

func (l *IPLimiter) clientIP(r *http.Request) string {
	proxyTrusted := l.trustProxy && l.isProxyTrusted(r)

	// 0) Cloudflare direct hint
	if proxyTrusted {
		if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); v != "" {
			if p := parseFirstIP(v); p != "" {
				return p
			}
		}
	}
	// 1) explicit header
	if l.ipHeader != "" {
		if ip := strings.TrimSpace(r.Header.Get(l.ipHeader)); ip != "" {
			if p := parseFirstIP(ip); p != "" {
				return p
			}
		}
	}
	if proxyTrusted {
		// 2) Forwarded
		if fwd := r.Header.Get("Forwarded"); fwd != "" {
			if ip := forwardedForIP(fwd); ip != "" {
				return ip
			}
		}
		// 3) X-Forwarded-For
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if len(parts) > 0 {
				if ip := strings.TrimSpace(parts[0]); ip != "" {
					if p := parseFirstIP(ip); p != "" {
						return p
					}
				}
			}
		}
	}
	// 4) RemoteAddr
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// isProxyTrusted returns true if the direct connection IP (RemoteAddr) is in
// the configured trusted_proxies CIDR list. If no list is configured, falls
// back to trusting all proxy headers (backward compat).
func (l *IPLimiter) isProxyTrusted(r *http.Request) bool {
	if len(l.trustedProxies) == 0 {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, network := range l.trustedProxies {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func forwardedForIP(h string) string {
	// RFC 7239: Forwarded header has comma-separated hops, each with
	// semicolon-separated parameters. Take the first hop, then extract "for=".
	hops := strings.Split(h, ",")
	for _, hop := range hops {
		params := strings.Split(strings.TrimSpace(hop), ";")
		for _, seg := range params {
			kv := strings.SplitN(strings.TrimSpace(seg), "=", 2)
			if len(kv) != 2 || !strings.EqualFold(kv[0], "for") {
				continue
			}
			val := strings.Trim(kv[1], `"`)
			val = strings.TrimPrefix(val, "[")
			val = strings.TrimSuffix(val, "]")
			if host, _, err := net.SplitHostPort(val); err == nil {
				val = host
			}
			if p := parseFirstIP(val); p != "" {
				return p
			}
		}
	}
	return ""
}

func parseFirstIP(s string) string {
	host := s
	if strings.Contains(s, ":") && !strings.Contains(s, "]") && countRune(s, ':') > 1 {
		if net.ParseIP(s) != nil {
			return s
		}
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		host = h
	}
	if net.ParseIP(host) != nil {
		return host
	}
	return ""
}

func countRune(s string, r rune) int {
	n := 0
	for _, c := range s {
		if c == r {
			n++
		}
	}
	return n
}

func (l *IPLimiter) policyString(ip string) string {
	spec := l.defaults
	if o, ok := l.overrides.Load(ip); ok {
		spec = o.(RateSpec)
	}
	return strings.TrimSpace(formatPolicy(ip, spec))
}

func formatPolicy(ip string, spec RateSpec) string {
	return "ip=" + ip + "; rps=" + formatFloat(spec.RPS) + "; burst=" + itoa(spec.Burst)
}

func formatFloat(f float64) string {
	return strings.TrimRight(strings.TrimRight(strconvFormatFloat(f, 'f', 2, 64), "0"), ".")
}

func itoa(i int) string { return strconvItoa(i) }

// Small wrappers to avoid pulling fmt just for numbers.
func strconvItoa(i int) string { return (*itoaTable)(nil).i(i) }

type itoaTable struct{}

func (*itoaTable) i(i int) string { return string(intToBytes(i)) }

func strconvFormatFloat(f float64, fmt byte, prec, bitSize int) string {
	return strconv.FormatFloat(f, fmt, prec, bitSize)
}

func intToBytes(i int) []byte {
	return []byte(strconv.Itoa(i))
}

// --------- Auto-quarantine ----------

func (l *IPLimiter) autoMaybeFlag(ip string, r *http.Request) {
	if !l.enforceAuto || ip == "" {
		return
	}
	now := l.now()

	v, _ := l.autoState.LoadOrStore(ip, &strikeState{})
	s := v.(*strikeState)

	s.mu.Lock()
	defer s.mu.Unlock()

	// start / roll window
	if now.After(s.windowEnd) || s.windowEnd.IsZero() {
		s.windowEnd = now.Add(l.autoRule.Window)
		s.count = 0
	}
	s.count++

	if s.count >= l.autoRule.Threshold {
		// apply penalty override
		_ = l.SetOverride(ip, l.autoRule.Penalty)
		l.autoExpiry.Store(ip, now.Add(l.autoRule.TTL))
		l.logEvent(ip, r, "auto-override-add")
		// reset strikes for a fresh window after quarantine
		s.count = 0
		s.windowEnd = now.Add(l.autoRule.Window)
	}
}

func (l *IPLimiter) autoMaybeExpire(ip string, r *http.Request) {
	if !l.enforceAuto || ip == "" {
		return
	}
	if exp, ok := l.autoExpiry.Load(ip); ok {
		if t, ok2 := exp.(time.Time); ok2 && l.now().After(t) {
			l.DeleteOverride(ip)
			l.autoExpiry.Delete(ip)
			l.logEvent(ip, r, "auto-override-expire")
		}
	}
}

// --------- Logging ----------

func (l *IPLimiter) maybeLogAllow(ip string, r *http.Request) {
	if l.allowLogEvery <= 0 {
		return
	}
	now := l.now()
	if last, ok := l.lastAllowLog.Load(ip); ok {
		if t, ok2 := last.(time.Time); ok2 && now.Sub(t) < l.allowLogEvery {
			return
		}
	}
	l.lastAllowLog.Store(ip, now)
	l.logEvent(ip, r, "allow-sample")
}

func (l *IPLimiter) shouldLog(reason string) bool {
	if !l.logImportantOnly {
		return true
	}
	switch reason {
	case "429", "auto-override-add", "auto-override-expire", "wait-canceled":
		return true
	default:
		return false
	}
}

func (l *IPLimiter) logEventLevel(reason string) string {
	switch reason {
	case "429", "wait-canceled":
		return "ERROR"
	case "auto-override-add":
		return "WARN"
	case "auto-override-expire", "allow-sample":
		return "INFO"
	default:
		return "DEBUG"
	}
}

func (l *IPLimiter) logEvent(ip string, r *http.Request, reason string) {
	if !l.shouldLog(reason) {
		return
	}
	country := strings.TrimSpace(r.Header.Get("CF-IPCountry"))
	if country == "" {
		country = geo.Country(ip)
	}
	asn := geo.ASN(ip)
	if strings.TrimSpace(country) == "" {
		country = "--"
	}
	if strings.TrimSpace(asn) == "" {
		asn = "--"
	}

	spec := l.defaults
	if o, ok := l.overrides.Load(ip); ok {
		spec = o.(RateSpec)
	}

	ts := l.now().UTC()
	level := l.logEventLevel(reason)

	// Structured JSONL record for rate-limit.jsonl
	type ev struct {
		Timestamp string  `json:"ts"`
		Level     string  `json:"level"`
		Event     string  `json:"event"`
		Reason    string  `json:"reason"`
		RequestID string  `json:"request_id,omitempty"`
		IP        string  `json:"ip"`
		Country   string  `json:"country,omitempty"`
		ASN       string  `json:"asn,omitempty"`
		Method    string  `json:"method"`
		Path      string  `json:"path"`
		Host      string  `json:"host"`
		UserAgent string  `json:"user_agent,omitempty"`
		UA        string  `json:"ua,omitempty"`
		RPS       float64 `json:"rps"`
		Burst     int     `json:"burst"`
	}
	ua := r.Header.Get("User-Agent")
	requestID := applog.RequestIDFrom(r)
	rec := ev{
		Timestamp: ts.Format(time.RFC3339Nano),
		Level:     level,
		Event:     reason,
		Reason:    reason,
		RequestID: requestID,
		IP:        ip,
		Country:   country,
		ASN:       asn,
		Method:    r.Method,
		Path:      r.URL.Path,
		Host:      r.Host,
		UserAgent: ua,
		UA:        ua,
		RPS:       spec.RPS,
		Burst:     spec.Burst,
	}
	if b, err := json.Marshal(rec); err == nil {
		l.logger.Println(string(b))
	}

	// Standard mirror logging to main log
	if l.mirrorMain {
		if ua == "" {
			ua = "-"
		}
		normReason := limiterReasonLabel(reason)
		fields := []applog.Field{
			applog.F("reason", normReason),
			applog.F("request_id", requestID),
			applog.F("ip", ip),
			applog.F("country", country),
			applog.F("asn", asn),
			applog.F("method", r.Method),
			applog.F("path", r.URL.Path),
			applog.F("host", r.Host),
			applog.F("rps", spec.RPS),
			applog.F("burst", spec.Burst),
			applog.F("ua", ua),
		}
		if reason == "429" || reason == "wait-canceled" {
			fields = append(fields, applog.F("status", "limited"))
		}
		applog.Print(level, "limiter", limiterEventMessage(reason),
			fields...,
		)
	}
}

func (l *IPLimiter) logAccessLimited(ip string, r *http.Request, reason string) {
	requestID := applog.RequestIDFrom(r)
	if requestID == "" {
		requestID = applog.EnsureRequestID(r)
	}
	country := strings.TrimSpace(r.Header.Get("CF-IPCountry"))
	if country == "" {
		country = geo.Country(ip)
	}
	if strings.TrimSpace(country) == "" {
		country = "--"
	}
	ua := r.Header.Get("User-Agent")
	if ua == "" {
		ua = "-"
	}
	host := r.Host
	route := limiterRouteFromPath(r.URL.Path)
	applog.Print("INFO", "access", "request",
		applog.F("request_id", requestID),
		applog.F("host", host),
		applog.F("route", route),
		applog.F("proxied", false),
		applog.F("request", r.URL.RequestURI()),
		applog.F("method", r.Method),
		applog.F("ip", ip),
		applog.F("ua", ua),
		applog.F("country", country),
		applog.F("status", "limited"),
		applog.F("reason", strings.ToUpper(strings.TrimSpace(reason))),
	)
}

func limiterRouteFromPath(path string) string {
	if strings.HasPrefix(path, "/rpc") {
		return "rpc"
	}
	if strings.HasPrefix(path, "/rest") {
		return "rest"
	}
	if strings.HasPrefix(path, "/api") {
		return "api"
	}
	if strings.HasPrefix(path, "/grpc-web") {
		return "grpc-web"
	}
	if strings.HasPrefix(path, "/grpc") {
		return "grpc"
	}
	if path == "/websocket" {
		return "websocket"
	}
	return "direct"
}

func limiterReasonLabel(reason string) string {
	switch strings.TrimSpace(reason) {
	case "429":
		return "RATE_LIMIT_EXCEEDED"
	case "wait-canceled":
		return "REQUEST_CANCELED"
	case "auto-override-add":
		return "AUTO_OVERRIDE_ADD"
	case "auto-override-expire":
		return "AUTO_OVERRIDE_EXPIRE"
	case "allow-sample":
		return "ALLOW_SAMPLE"
	default:
		v := strings.ToUpper(strings.TrimSpace(reason))
		v = strings.ReplaceAll(v, "-", "_")
		if v == "" {
			return "UNKNOWN"
		}
		return v
	}
}

func limiterEventMessage(reason string) string {
	switch strings.TrimSpace(reason) {
	case "429":
		return "rate limit exceeded"
	case "wait-canceled":
		return "request canceled by limiter"
	case "auto-override-add":
		return "auto override added"
	case "auto-override-expire":
		return "auto override expired"
	case "allow-sample":
		return "allow sample"
	default:
		v := strings.TrimSpace(reason)
		if v == "" {
			return "limiter event"
		}
		return strings.ReplaceAll(v, "-", " ")
	}
}
