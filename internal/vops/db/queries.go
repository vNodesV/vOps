package db

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// escapeSQLLike escapes SQL LIKE metacharacters (%, _, \) so that user-supplied
// search terms are matched literally. Must be used with ESCAPE '\' in the query.
func escapeSQLLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// ---------------------------------------------------------------------------
// Domain structs
// ---------------------------------------------------------------------------

// IPAccount mirrors the ip_accounts table.
type IPAccount struct {
	IP              string
	FirstSeen       string
	LastSeen        string
	TotalRequests   int64
	RatelimitEvents int64
	Country         string
	ASN             string
	Org             string
	Hostnames       string // JSON array
	OpenPorts       string // JSON array of ints
	Services        string // JSON object
	VTMalicious     int64
	VTData          string
	AbuseScore      int64
	AbuseData       string
	ShodanData      string
	ThreatScore     int64
	ThreatFlags     string // JSON array
	IntelUpdatedAt  string
	Notes           string
	Tags            string // JSON array
	Status          string
	// OSINT fields (populated by OSINTStream)
	RDNS           string  // comma-joined PTR records
	AbuseEmail     string  // abuse contact email
	Moniker        string  // Cosmos RPC moniker
	ChainID        string  // Cosmos chain/network ID
	PingMs         float64 // TCP latency to first open port (-1 = untested)
	Protocol       string  // "https", "http", or ""
	OSINTUpdatedAt string
}

// RequestEvent mirrors the request_events table.
type RequestEvent struct {
	ID        int64
	Archive   string
	Ts        string
	RequestID string
	IP        string
	Method    string
	Path      string
	Host      string
	Route     string
	Status    string
	Country   string
	ASN       string
	UserAgent string
}

// RateLimitEvent mirrors the ratelimit_events table.
type RateLimitEvent struct {
	ID        int64
	Archive   string
	Ts        string
	RequestID string
	IP        string
	Event     string
	Reason    string
	Method    string
	Path      string
	Host      string
	Country   string
	ASN       string
	UserAgent string
	RPS       float64
	Burst     int64
}

// IngestedArchive mirrors the ingested_archives table.
type IngestedArchive struct {
	Filename       string
	IngestedAt     string
	RequestCount   int64
	RatelimitCount int64
	SizeBytes      int64
}

// BlockedIP mirrors the blocked_ips table.
type BlockedIP struct {
	ID         int64
	IP         string
	BlockedAt  string
	Reason     string
	UFWApplied bool
}

// ---------------------------------------------------------------------------
// IP accounts
// ---------------------------------------------------------------------------

// UpsertIPAccount inserts or updates the given IP account row.
// Uses ON CONFLICT DO UPDATE so existing fields not in the VALUES clause
// are preserved (unlike INSERT OR REPLACE which resets unset columns).
func (d *DB) UpsertIPAccount(a *IPAccount) error {
	if _, err := d.Exec(upsertIPAccountSQL, ipAccountUpsertArgs(a)...); err != nil {
		return fmt.Errorf("upsert ip_account %s: %w", a.IP, err)
	}
	return nil
}

// UpsertIPAccountTx is like UpsertIPAccount but executes inside tx.
func UpsertIPAccountTx(tx *sql.Tx, a *IPAccount) error {
	if _, err := tx.Exec(upsertIPAccountSQL, ipAccountUpsertArgs(a)...); err != nil {
		return fmt.Errorf("upsert ip_account %s: %w", a.IP, err)
	}
	return nil
}

func ipAccountUpsertArgs(a *IPAccount) []any {
	return []any{
		a.IP, a.FirstSeen, a.LastSeen, a.TotalRequests, a.RatelimitEvents,
		a.Country, a.ASN, a.Org, a.Hostnames, a.OpenPorts, a.Services,
		a.VTMalicious, a.VTData, a.AbuseScore, a.AbuseData, a.ShodanData,
		a.ThreatScore, a.ThreatFlags, a.IntelUpdatedAt,
		a.Notes, a.Tags, a.Status,
		a.RDNS, a.AbuseEmail, a.Moniker, a.ChainID, a.PingMs, a.Protocol, a.OSINTUpdatedAt,
	}
}

const upsertIPAccountSQL = `INSERT INTO ip_accounts (
		ip, first_seen, last_seen, total_requests, ratelimit_events,
		country, asn, org, hostnames, open_ports, services,
		vt_malicious, vt_data, abuse_score, abuse_data, shodan_data,
		threat_score, threat_flags, intel_updated_at,
		notes, tags, status,
		rdns, abuse_email, moniker, chain_id, ping_ms, protocol, osint_updated_at
	) VALUES (
		?, ?, ?, ?, ?,
		?, ?, ?, ?, ?, ?,
		?, ?, ?, ?, ?,
		?, ?, ?,
		?, ?, ?,
		?, ?, ?, ?, ?, ?, ?
	) ON CONFLICT(ip) DO UPDATE SET
		-- Go binds zero values ("" / 0 / -1 sentinels), not SQL NULL, so plain
		-- COALESCE would never preserve existing data on partial upserts.
		first_seen        = CASE WHEN first_seen <> '' THEN first_seen ELSE excluded.first_seen END,
		last_seen         = CASE WHEN excluded.last_seen <> '' THEN excluded.last_seen ELSE last_seen END,
		total_requests    = CASE WHEN excluded.total_requests <> 0 THEN excluded.total_requests ELSE total_requests END,
		ratelimit_events  = CASE WHEN excluded.ratelimit_events <> 0 THEN excluded.ratelimit_events ELSE ratelimit_events END,
		country           = CASE WHEN excluded.country <> '' THEN excluded.country ELSE country END,
		asn               = CASE WHEN excluded.asn <> '' THEN excluded.asn ELSE asn END,
		org               = CASE WHEN excluded.org <> '' THEN excluded.org ELSE org END,
		hostnames         = CASE WHEN excluded.hostnames <> '' THEN excluded.hostnames ELSE hostnames END,
		open_ports        = CASE WHEN excluded.open_ports <> '' THEN excluded.open_ports ELSE open_ports END,
		services          = CASE WHEN excluded.services <> '' THEN excluded.services ELSE services END,
		vt_malicious      = CASE WHEN excluded.vt_malicious >= 0 THEN excluded.vt_malicious ELSE vt_malicious END,
		vt_data           = CASE WHEN excluded.vt_data <> '' THEN excluded.vt_data ELSE vt_data END,
		abuse_score       = CASE WHEN excluded.abuse_score >= 0 THEN excluded.abuse_score ELSE abuse_score END,
		abuse_data        = CASE WHEN excluded.abuse_data <> '' THEN excluded.abuse_data ELSE abuse_data END,
		shodan_data       = CASE WHEN excluded.shodan_data <> '' THEN excluded.shodan_data ELSE shodan_data END,
		threat_score      = CASE WHEN excluded.threat_score >= 0 THEN excluded.threat_score ELSE threat_score END,
		threat_flags      = CASE WHEN excluded.threat_flags <> '' THEN excluded.threat_flags ELSE threat_flags END,
		intel_updated_at  = CASE WHEN excluded.intel_updated_at <> '' THEN excluded.intel_updated_at ELSE intel_updated_at END,
		notes             = CASE WHEN excluded.notes <> '' THEN excluded.notes ELSE notes END,
		tags              = CASE WHEN excluded.tags <> '' THEN excluded.tags ELSE tags END,
		status            = CASE WHEN excluded.status <> '' THEN excluded.status ELSE status END,
		rdns              = CASE WHEN excluded.rdns <> '' THEN excluded.rdns ELSE rdns END,
		abuse_email       = CASE WHEN excluded.abuse_email <> '' THEN excluded.abuse_email ELSE abuse_email END,
		moniker           = CASE WHEN excluded.moniker <> '' THEN excluded.moniker ELSE moniker END,
		chain_id          = CASE WHEN excluded.chain_id <> '' THEN excluded.chain_id ELSE chain_id END,
		ping_ms           = CASE WHEN excluded.ping_ms >= 0 THEN excluded.ping_ms ELSE ping_ms END,
		protocol          = CASE WHEN excluded.protocol <> '' THEN excluded.protocol ELSE protocol END,
		osint_updated_at  = CASE WHEN excluded.osint_updated_at <> '' THEN excluded.osint_updated_at ELSE osint_updated_at END`

// GetIPAccount returns the account for ip, or (nil, nil) if not found.
func (d *DB) GetIPAccount(ip string) (*IPAccount, error) {
	const q = `SELECT
		ip, first_seen, last_seen, total_requests, ratelimit_events,
		country, asn, org, hostnames, open_ports, services,
		vt_malicious, vt_data, abuse_score, abuse_data, shodan_data,
		threat_score, threat_flags, intel_updated_at,
		notes, tags, status,
		rdns, abuse_email, moniker, chain_id, ping_ms, protocol, osint_updated_at
	FROM ip_accounts WHERE ip = ?`

	a := &IPAccount{}
	err := d.QueryRow(q, ip).Scan(
		&a.IP, &a.FirstSeen, &a.LastSeen, &a.TotalRequests, &a.RatelimitEvents,
		&a.Country, &a.ASN, &a.Org, &a.Hostnames, &a.OpenPorts, &a.Services,
		&a.VTMalicious, &a.VTData, &a.AbuseScore, &a.AbuseData, &a.ShodanData,
		&a.ThreatScore, &a.ThreatFlags, &a.IntelUpdatedAt,
		&a.Notes, &a.Tags, &a.Status,
		&a.RDNS, &a.AbuseEmail, &a.Moniker, &a.ChainID, &a.PingMs, &a.Protocol, &a.OSINTUpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get ip_account %s: %w", ip, err)
	}
	return a, nil
}

// validIPAccountSortCols is the allowlist of columns that may appear in ORDER BY
// for ip_accounts queries.  Any value not in this map is rejected (H-9/M-3).
var validIPAccountSortCols = map[string]struct{}{
	"ip": {}, "country": {}, "org": {}, "total_requests": {},
	"ratelimit_events": {}, "threat_score": {}, "status": {}, "last_seen": {},
}

// ListIPAccounts returns up to limit accounts starting at offset.
// sortCol and sortDir are validated against an internal allowlist as
// defense-in-depth (the caller already validates, but this prevents any
// future caller from bypassing the guard — H-9/M-3).
func (d *DB) ListIPAccounts(sortCol, sortDir string, limit, offset int) ([]*IPAccount, error) {
	if _, ok := validIPAccountSortCols[sortCol]; !ok {
		sortCol = "last_seen"
	}
	if sortDir != "ASC" && sortDir != "DESC" {
		sortDir = "DESC"
	}
	q := fmt.Sprintf(`SELECT
		ip, first_seen, last_seen, total_requests, ratelimit_events,
		country, asn, org, hostnames, open_ports, services,
		vt_malicious, vt_data, abuse_score, abuse_data, shodan_data,
		threat_score, threat_flags, intel_updated_at,
		notes, tags, status
	FROM ip_accounts ORDER BY %s %s LIMIT ? OFFSET ?`, sortCol, sortDir)

	rows, err := d.Query(q, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list ip_accounts: %w", err)
	}
	defer rows.Close()

	out := make([]*IPAccount, 0)
	for rows.Next() {
		a := &IPAccount{}
		if err := rows.Scan(
			&a.IP, &a.FirstSeen, &a.LastSeen, &a.TotalRequests, &a.RatelimitEvents,
			&a.Country, &a.ASN, &a.Org, &a.Hostnames, &a.OpenPorts, &a.Services,
			&a.VTMalicious, &a.VTData, &a.AbuseScore, &a.AbuseData, &a.ShodanData,
			&a.ThreatScore, &a.ThreatFlags, &a.IntelUpdatedAt,
			&a.Notes, &a.Tags, &a.Status,
		); err != nil {
			return nil, fmt.Errorf("list ip_accounts scan: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SearchIPAccounts returns accounts whose ip or country match the query string
// (case-insensitive LIKE). sortCol and sortDir are validated against an internal
// allowlist as defense-in-depth (H-9/M-3).
func (d *DB) SearchIPAccounts(query, sortCol, sortDir string, limit, offset int) ([]*IPAccount, error) {
	if _, ok := validIPAccountSortCols[sortCol]; !ok {
		sortCol = "last_seen"
	}
	if sortDir != "ASC" && sortDir != "DESC" {
		sortDir = "DESC"
	}
	pat := "%" + escapeSQLLike(query) + "%"
	q := fmt.Sprintf(`SELECT
		ip, first_seen, last_seen, total_requests, ratelimit_events,
		country, asn, org, hostnames, open_ports, services,
		vt_malicious, vt_data, abuse_score, abuse_data, shodan_data,
		threat_score, threat_flags, intel_updated_at,
		notes, tags, status
	FROM ip_accounts
	WHERE ip LIKE ? ESCAPE '\' OR country LIKE ? ESCAPE '\' OR CAST(rowid AS TEXT) LIKE ? ESCAPE '\'
	ORDER BY %s %s LIMIT ? OFFSET ?`, sortCol, sortDir)

	rows, err := d.Query(q, pat, pat, pat, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("search ip_accounts: %w", err)
	}
	defer rows.Close()

	out := make([]*IPAccount, 0)
	for rows.Next() {
		a := &IPAccount{}
		if err := rows.Scan(
			&a.IP, &a.FirstSeen, &a.LastSeen, &a.TotalRequests, &a.RatelimitEvents,
			&a.Country, &a.ASN, &a.Org, &a.Hostnames, &a.OpenPorts, &a.Services,
			&a.VTMalicious, &a.VTData, &a.AbuseScore, &a.AbuseData, &a.ShodanData,
			&a.ThreatScore, &a.ThreatFlags, &a.IntelUpdatedAt,
			&a.Notes, &a.Tags, &a.Status,
		); err != nil {
			return nil, fmt.Errorf("search ip_accounts scan: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CountSearchIPAccounts returns the total number of accounts matching query.
func (d *DB) CountSearchIPAccounts(query string) (int64, error) {
	pat := "%" + escapeSQLLike(query) + "%"
	var n int64
	err := d.QueryRow(
		`SELECT COUNT(*) FROM ip_accounts WHERE ip LIKE ? ESCAPE '\' OR country LIKE ? ESCAPE '\' OR CAST(rowid AS TEXT) LIKE ? ESCAPE '\'`,
		pat, pat, pat,
	).Scan(&n)
	return n, err
}

// ---------------------------------------------------------------------------
// Blocked IPs
// ---------------------------------------------------------------------------

// BlockIP inserts a blocked_ips row and sets ip_accounts.status to "blocked",
// both inside a single transaction to prevent partial state on crash.
func (d *DB) BlockIP(ip, reason string) error {
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("block ip %s: begin tx: %w", ip, err)
	}
	defer tx.Rollback() // no-op after commit

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.Exec(
		`INSERT INTO blocked_ips (ip, blocked_at, reason) VALUES (?, ?, ?)`,
		ip, now, reason,
	); err != nil {
		return fmt.Errorf("block ip %s: %w", ip, err)
	}
	if _, err := tx.Exec(
		`UPDATE ip_accounts SET status = 'blocked' WHERE ip = ?`, ip,
	); err != nil {
		return fmt.Errorf("block ip update status %s: %w", ip, err)
	}
	return tx.Commit()
}

// UnblockIP removes the blocked_ips row and resets ip_accounts.status to "unknown"
// (only if it was "blocked"), both inside a single transaction.
func (d *DB) UnblockIP(ip string) error {
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("unblock ip %s: begin tx: %w", ip, err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM blocked_ips WHERE ip = ?`, ip); err != nil {
		return fmt.Errorf("unblock ip %s: %w", ip, err)
	}
	if _, err := tx.Exec(
		`UPDATE ip_accounts SET status = 'unknown' WHERE ip = ? AND status = 'blocked'`, ip,
	); err != nil {
		return fmt.Errorf("unblock ip update status %s: %w", ip, err)
	}
	return tx.Commit()
}

// IsBlocked returns true if ip has an entry in the blocked_ips table.
func (d *DB) IsBlocked(ip string) (bool, error) {
	var n int
	err := d.QueryRow(`SELECT COUNT(*) FROM blocked_ips WHERE ip = ?`, ip).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("is blocked %s: %w", ip, err)
	}
	return n > 0, nil
}

// ListBlockedIPs returns all blocked IPs ordered by blocked_at descending.
func (d *DB) ListBlockedIPs() ([]BlockedIP, error) {
	const q = `SELECT id, ip, blocked_at, reason, ufw_applied
		FROM blocked_ips ORDER BY blocked_at DESC`
	rows, err := d.Query(q)
	if err != nil {
		return nil, fmt.Errorf("list blocked_ips: %w", err)
	}
	defer rows.Close()
	out := make([]BlockedIP, 0)
	for rows.Next() {
		var b BlockedIP
		if err := rows.Scan(&b.ID, &b.IP, &b.BlockedAt, &b.Reason, &b.UFWApplied); err != nil {
			return nil, fmt.Errorf("scan blocked_ip: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Request events
// ---------------------------------------------------------------------------

// InsertRequestEvent inserts a single request event row.
func (d *DB) InsertRequestEvent(e *RequestEvent) error {
	const q = `INSERT INTO request_events (
		archive, ts, request_id, ip, method, path, host, route,
		status, country, asn, user_agent
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := d.Exec(q,
		e.Archive, e.Ts, e.RequestID, e.IP, e.Method, e.Path, e.Host, e.Route,
		e.Status, e.Country, e.ASN, e.UserAgent,
	)
	if err != nil {
		return fmt.Errorf("insert request_event: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Rate-limit events
// ---------------------------------------------------------------------------

// InsertRateLimitEvent inserts a single rate-limit event row.
func (d *DB) InsertRateLimitEvent(e *RateLimitEvent) error {
	const q = `INSERT INTO ratelimit_events (
		archive, ts, request_id, ip, event, reason, method, path, host,
		country, asn, user_agent, rps, burst
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := d.Exec(q,
		e.Archive, e.Ts, e.RequestID, e.IP, e.Event, e.Reason,
		e.Method, e.Path, e.Host,
		e.Country, e.ASN, e.UserAgent, e.RPS, e.Burst,
	)
	if err != nil {
		return fmt.Errorf("insert ratelimit_event: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Ingested archives
// ---------------------------------------------------------------------------

// IsArchiveIngested returns true if filename has already been ingested.
func (d *DB) IsArchiveIngested(filename string) (bool, error) {
	var n int
	err := d.QueryRow(
		`SELECT COUNT(*) FROM ingested_archives WHERE filename = ?`, filename,
	).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("check ingested %s: %w", filename, err)
	}
	return n > 0, nil
}

// MarkArchiveIngested records the archive as ingested.
func (d *DB) MarkArchiveIngested(a *IngestedArchive) error {
	const q = `INSERT OR REPLACE INTO ingested_archives (
		filename, ingested_at, request_count, ratelimit_count, size_bytes
	) VALUES (?, ?, ?, ?, ?)`
	_, err := d.Exec(q,
		a.Filename, a.IngestedAt, a.RequestCount, a.RatelimitCount, a.SizeBytes,
	)
	if err != nil {
		return fmt.Errorf("mark ingested %s: %w", a.Filename, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Intel cache
// ---------------------------------------------------------------------------

// UpsertIntelCache inserts or replaces a cached intelligence result.
func (d *DB) UpsertIntelCache(ip, source, fetchedAt, data string) error {
	const q = `INSERT OR REPLACE INTO intel_cache (ip, source, fetched_at, data)
		VALUES (?, ?, ?, ?)`
	_, err := d.Exec(q, ip, source, fetchedAt, data)
	if err != nil {
		return fmt.Errorf("upsert intel_cache %s/%s: %w", ip, source, err)
	}
	return nil
}

// GetIntelCache returns cached intel for ip+source. If not found both
// fetchedAt and data are empty strings and err is nil.
func (d *DB) GetIntelCache(ip, source string) (fetchedAt, data string, err error) {
	err = d.QueryRow(
		`SELECT fetched_at, data FROM intel_cache WHERE ip = ? AND source = ?`,
		ip, source,
	).Scan(&fetchedAt, &data)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("get intel_cache %s/%s: %w", ip, source, err)
	}
	return fetchedAt, data, nil
}

// ListRequestEventsByIP returns the most recent limit request events for ip.
func (d *DB) ListRequestEventsByIP(ip string, limit int) ([]*RequestEvent, error) {
	const q = `SELECT id, archive, ts, request_id, ip, method, path, host, route,
		status, country, asn, user_agent
	FROM request_events WHERE ip = ? ORDER BY ts DESC LIMIT ?`
	rows, err := d.Query(q, ip, limit)
	if err != nil {
		return nil, fmt.Errorf("list request_events ip=%s: %w", ip, err)
	}
	defer rows.Close()
	out := make([]*RequestEvent, 0)
	for rows.Next() {
		e := &RequestEvent{}
		if err := rows.Scan(&e.ID, &e.Archive, &e.Ts, &e.RequestID, &e.IP, &e.Method,
			&e.Path, &e.Host, &e.Route, &e.Status, &e.Country, &e.ASN, &e.UserAgent); err != nil {
			return nil, fmt.Errorf("scan request_event: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListRateLimitEventsByIP returns the most recent limit rate-limit events for ip.
func (d *DB) ListRateLimitEventsByIP(ip string, limit int) ([]*RateLimitEvent, error) {
	const q = `SELECT id, archive, ts, request_id, ip, event, reason, method, path, host,
		country, asn, user_agent, rps, burst
	FROM ratelimit_events WHERE ip = ? ORDER BY ts DESC LIMIT ?`
	rows, err := d.Query(q, ip, limit)
	if err != nil {
		return nil, fmt.Errorf("list ratelimit_events ip=%s: %w", ip, err)
	}
	defer rows.Close()
	out := make([]*RateLimitEvent, 0)
	for rows.Next() {
		e := &RateLimitEvent{}
		if err := rows.Scan(&e.ID, &e.Archive, &e.Ts, &e.RequestID, &e.IP, &e.Event,
			&e.Reason, &e.Method, &e.Path, &e.Host, &e.Country, &e.ASN, &e.UserAgent,
			&e.RPS, &e.Burst); err != nil {
			return nil, fmt.Errorf("scan ratelimit_event: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListBlockedAccounts returns all ip_accounts with status='blocked',
// ordered by last_seen descending.
func (d *DB) ListBlockedAccounts() ([]*IPAccount, error) {
	const q = `SELECT
		ip, first_seen, last_seen, total_requests, ratelimit_events,
		country, asn, org, hostnames, open_ports, services,
		vt_malicious, vt_data, abuse_score, abuse_data, shodan_data,
		threat_score, threat_flags, intel_updated_at, notes, tags, status
	FROM ip_accounts WHERE status = 'blocked' ORDER BY last_seen DESC`
	rows, err := d.Query(q)
	if err != nil {
		return nil, fmt.Errorf("list blocked accounts: %w", err)
	}
	defer rows.Close()
	out := make([]*IPAccount, 0)
	for rows.Next() {
		a := &IPAccount{}
		if err := rows.Scan(
			&a.IP, &a.FirstSeen, &a.LastSeen, &a.TotalRequests, &a.RatelimitEvents,
			&a.Country, &a.ASN, &a.Org, &a.Hostnames, &a.OpenPorts, &a.Services,
			&a.VTMalicious, &a.VTData, &a.AbuseScore, &a.AbuseData, &a.ShodanData,
			&a.ThreatScore, &a.ThreatFlags, &a.IntelUpdatedAt, &a.Notes, &a.Tags, &a.Status,
		); err != nil {
			return nil, fmt.Errorf("scan blocked account: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Only accounts with threat_score >= 0 are included.
func (d *DB) ListTopThreatAccounts(limit int) ([]*IPAccount, error) {
	const q = `SELECT
		ip, first_seen, last_seen, total_requests, ratelimit_events,
		country, asn, org, hostnames, open_ports, services,
		vt_malicious, vt_data, abuse_score, abuse_data, shodan_data,
		threat_score, threat_flags, intel_updated_at, notes, tags, status
	FROM ip_accounts WHERE threat_score >= 0 ORDER BY threat_score DESC LIMIT ?`
	rows, err := d.Query(q, limit)
	if err != nil {
		return nil, fmt.Errorf("list top threat accounts: %w", err)
	}
	defer rows.Close()
	out := make([]*IPAccount, 0)
	for rows.Next() {
		a := &IPAccount{}
		if err := rows.Scan(
			&a.IP, &a.FirstSeen, &a.LastSeen, &a.TotalRequests, &a.RatelimitEvents,
			&a.Country, &a.ASN, &a.Org, &a.Hostnames, &a.OpenPorts, &a.Services,
			&a.VTMalicious, &a.VTData, &a.AbuseScore, &a.AbuseData, &a.ShodanData,
			&a.ThreatScore, &a.ThreatFlags, &a.IntelUpdatedAt, &a.Notes, &a.Tags, &a.Status,
		); err != nil {
			return nil, fmt.Errorf("scan top threat account: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CountIPAccounts returns the total number of IP accounts.
func (d *DB) CountIPAccounts() (int64, error) {
	var n int64
	err := d.QueryRow(`SELECT COUNT(*) FROM ip_accounts`).Scan(&n)
	return n, err
}

// ListIngestedArchives returns up to limit ingested archives ordered by
// ingested_at descending. If limit <= 0 all rows are returned.
func (d *DB) ListIngestedArchives(limit int) ([]*IngestedArchive, error) {
	var (
		rows *sql.Rows
		err  error
	)
	const base = `SELECT filename, ingested_at, request_count, ratelimit_count, size_bytes
		FROM ingested_archives ORDER BY ingested_at DESC`
	if limit > 0 {
		rows, err = d.Query(base+` LIMIT ?`, limit)
	} else {
		rows, err = d.Query(base)
	}
	if err != nil {
		return nil, fmt.Errorf("list ingested_archives: %w", err)
	}
	defer rows.Close()

	out := make([]*IngestedArchive, 0)
	for rows.Next() {
		a := &IngestedArchive{}
		if err := rows.Scan(&a.Filename, &a.IngestedAt, &a.RequestCount, &a.RatelimitCount, &a.SizeBytes); err != nil {
			return nil, fmt.Errorf("scan ingested_archive: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PurgeIntelCache deletes cached intelligence entries.
// If ip is non-empty only entries for that IP are removed; if empty all
// entries are removed. Returns the number of rows deleted.
func (d *DB) PurgeIntelCache(ip string) (int64, error) {
	var res sql.Result
	var err error
	if ip != "" {
		res, err = d.Exec(`DELETE FROM intel_cache WHERE ip = ?`, ip)
	} else {
		res, err = d.Exec(`DELETE FROM intel_cache`)
	}
	if err != nil {
		return 0, fmt.Errorf("purge intel_cache: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ---------------------------------------------------------------------------
// Aggregate stats
// ---------------------------------------------------------------------------

// Stats returns high-level counts useful for the dashboard.
// Keys: total_ips, total_requests, total_ratelimit_events, total_archives,
// flagged_ips.
func (d *DB) Stats() (map[string]int64, error) {
	const q = `SELECT
		(SELECT COUNT(*) FROM ip_accounts),
		(SELECT COUNT(*) FROM request_events),
		(SELECT COUNT(*) FROM ratelimit_events),
		(SELECT COUNT(*) FROM ingested_archives),
		(SELECT COUNT(*) FROM ip_accounts WHERE threat_score > 0),
		(SELECT COUNT(*) FROM ip_accounts WHERE status = 'blocked')`
	var totalIPs, totalRequests, totalRatelimit, totalArchives, flaggedIPs, blockedIPs int64
	err := d.QueryRow(q).Scan(&totalIPs, &totalRequests, &totalRatelimit, &totalArchives, &flaggedIPs, &blockedIPs)
	if err != nil {
		return nil, fmt.Errorf("stats: %w", err)
	}
	return map[string]int64{
		"total_ips":              totalIPs,
		"total_requests":         totalRequests,
		"total_ratelimit_events": totalRatelimit,
		"total_archives":         totalArchives,
		"flagged_ips":            flaggedIPs,
		"blocked_ips":            blockedIPs,
	}, nil
}

// ---------------------------------------------------------------------------
// Chart data
// ---------------------------------------------------------------------------

// ChartPoint is a single label+value pair for chart rendering.
type ChartPoint struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
}

// IPsOverTime returns daily new-IP counts for the last days days,
// grouped by the date portion of first_seen.
func (d *DB) IPsOverTime(days int) ([]ChartPoint, error) {
	const q = `
		SELECT date(first_seen) AS day, COUNT(*) AS n
		FROM ip_accounts
		WHERE first_seen >= date('now', ?)
		GROUP BY day ORDER BY day`
	return d.timeSeriesQuery(q, fmt.Sprintf("-%d days", days))
}

// RequestsOverTime returns daily request counts for the last days days,
// grouped by the date portion of ts.
func (d *DB) RequestsOverTime(days int) ([]ChartPoint, error) {
	const q = `
		SELECT date(ts) AS day, COUNT(*) AS n
		FROM request_events
		WHERE ts >= date('now', ?)
		GROUP BY day ORDER BY day`
	return d.timeSeriesQuery(q, fmt.Sprintf("-%d days", days))
}

// RateLimitsOverTime returns daily rate-limit event counts for the last days days.
func (d *DB) RateLimitsOverTime(days int) ([]ChartPoint, error) {
	const q = `
		SELECT date(ts) AS day, COUNT(*) AS n
		FROM ratelimit_events
		WHERE ts >= date('now', ?)
		GROUP BY day ORDER BY day`
	return d.timeSeriesQuery(q, fmt.Sprintf("-%d days", days))
}

func (d *DB) timeSeriesQuery(q, arg string) ([]ChartPoint, error) {
	rows, err := d.Query(q, arg)
	if err != nil {
		return nil, fmt.Errorf("time series query: %w", err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var p ChartPoint
		var v int64
		if err := rows.Scan(&p.Label, &v); err != nil {
			return nil, fmt.Errorf("scan time series: %w", err)
		}
		p.Value = float64(v)
		out = append(out, p)
	}
	return out, rows.Err()
}

// TopCountries returns the top limit countries by IP count.
func (d *DB) TopCountries(limit int) ([]ChartPoint, error) {
	const q = `
		SELECT COALESCE(NULLIF(country,''), 'Unknown') AS c, COUNT(*) AS n
		FROM ip_accounts GROUP BY c ORDER BY n DESC LIMIT ?`
	return d.labelCountQuery(q, limit)
}

// StatusBreakdown returns the count of IPs per status value.
func (d *DB) StatusBreakdown() ([]ChartPoint, error) {
	const q = `
		SELECT COALESCE(NULLIF(status,''), 'unknown') AS s, COUNT(*) AS n
		FROM ip_accounts GROUP BY s ORDER BY n DESC`
	rows, err := d.Query(q)
	if err != nil {
		return nil, fmt.Errorf("status breakdown: %w", err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var p ChartPoint
		var v int64
		if err := rows.Scan(&p.Label, &v); err != nil {
			return nil, fmt.Errorf("scan status breakdown: %w", err)
		}
		p.Value = float64(v)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ThreatDistribution returns IP counts bucketed by threat score range.
func (d *DB) ThreatDistribution() ([]ChartPoint, error) {
	const q = `
		SELECT
			CASE
				WHEN threat_score < 0  THEN 'No Data'
				WHEN threat_score = 0  THEN 'Clean (0)'
				WHEN threat_score < 25 THEN 'Low (1-24)'
				WHEN threat_score < 50 THEN 'Medium (25-49)'
				WHEN threat_score < 75 THEN 'High (50-74)'
				ELSE 'Critical (75+)'
			END AS bucket,
			COUNT(*) AS n
		FROM ip_accounts GROUP BY bucket`
	rows, err := d.Query(q)
	if err != nil {
		return nil, fmt.Errorf("threat distribution: %w", err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var p ChartPoint
		var v int64
		if err := rows.Scan(&p.Label, &v); err != nil {
			return nil, fmt.Errorf("scan threat distribution: %w", err)
		}
		p.Value = float64(v)
		out = append(out, p)
	}
	return out, rows.Err()
}

// TopIPsByRequests returns the top limit IPs by total_requests.
func (d *DB) TopIPsByRequests(limit int) ([]ChartPoint, error) {
	const q = `SELECT ip, total_requests FROM ip_accounts ORDER BY total_requests DESC LIMIT ?`
	return d.labelCountQuery(q, limit)
}

// RequestsByCountry returns the top 10 countries by request count.
func (d *DB) RequestsByCountry(limit int) ([]ChartPoint, error) {
	const q = `
		SELECT COALESCE(NULLIF(country,''), 'Unknown') AS c, SUM(total_requests) AS n
		FROM ip_accounts GROUP BY c ORDER BY n DESC LIMIT ?`
	return d.labelCountQuery(q, limit)
}

func (d *DB) labelCountQuery(q string, limit int) ([]ChartPoint, error) {
	rows, err := d.Query(q, limit)
	if err != nil {
		return nil, fmt.Errorf("label count query: %w", err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var p ChartPoint
		var v int64
		if err := rows.Scan(&p.Label, &v); err != nil {
			return nil, fmt.Errorf("scan label count: %w", err)
		}
		p.Value = float64(v)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Multi-series chart data
// ---------------------------------------------------------------------------

// ChartSeries is a multi-line/multi-bar dataset for Chart.js.
type ChartSeries struct {
	Labels []string     `json:"labels"`
	Series []SeriesLine `json:"series"`
}

// SeriesLine is one dataset within a ChartSeries.
type SeriesLine struct {
	Name   string    `json:"name"`
	Color  string    `json:"color"`
	Values []float64 `json:"values"`
}

// IPsOverTimeMulti returns two series for the last days days:
//   - "New IPs"   — daily new accounts (first_seen on that day)
//   - "Total IPs" — true all-time running cumulative at end of each day
func (d *DB) IPsOverTimeMulti(days int) (*ChartSeries, error) {
	const q = `
WITH daily AS (
SELECT date(first_seen) AS day, COUNT(*) AS n
FROM ip_accounts GROUP BY day
),
cumul AS (
SELECT day, n,
SUM(n) OVER (ORDER BY day ROWS UNBOUNDED PRECEDING) AS total
FROM daily
)
SELECT day, n, total FROM cumul
WHERE day >= date('now', ?) ORDER BY day`
	rows, err := d.Query(q, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, fmt.Errorf("ips over time multi: %w", err)
	}
	defer rows.Close()

	labels := make([]string, 0)
	newVals := make([]float64, 0)
	totalVals := make([]float64, 0)
	for rows.Next() {
		var day string
		var n, total int64
		if err := rows.Scan(&day, &n, &total); err != nil {
			return nil, fmt.Errorf("scan ips over time multi: %w", err)
		}
		labels = append(labels, day)
		newVals = append(newVals, float64(n))
		totalVals = append(totalVals, float64(total))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &ChartSeries{
		Labels: labels,
		Series: []SeriesLine{
			{Name: "New IPs", Color: "#4e8cf7", Values: newVals},
			{Name: "Total IPs", Color: "#f97316", Values: totalVals},
		},
	}, nil
}

// ---------------------------------------------------------------------------
// Endpoint summary
// ---------------------------------------------------------------------------

// EndpointStat holds aggregated per-host metrics from request_events.
type EndpointStat struct {
	Host      string `json:"host"`
	Requests  int64  `json:"requests"`
	UniqueIPs int64  `json:"unique_ips"`
	LastSeen  string `json:"last_seen"`
}

// EndpointSummary returns per-host request stats ordered by request count.
func (d *DB) EndpointSummary(limit int) ([]EndpointStat, error) {
	const q = `
SELECT LOWER(host) AS host, COUNT(*) AS reqs, COUNT(DISTINCT ip) AS ips, MAX(ts) AS last_seen
FROM request_events
WHERE host != ''
GROUP BY LOWER(host) ORDER BY reqs DESC LIMIT ?`
	rows, err := d.Query(q, limit)
	if err != nil {
		return nil, fmt.Errorf("endpoint summary: %w", err)
	}
	defer rows.Close()
	out := make([]EndpointStat, 0)
	for rows.Next() {
		var e EndpointStat
		if err := rows.Scan(&e.Host, &e.Requests, &e.UniqueIPs, &e.LastSeen); err != nil {
			return nil, fmt.Errorf("scan endpoint stat: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// RequestsOverTimeMulti returns two series for the last days days:
//   - "New Requests"   — daily request count
//   - "Total Requests" — true all-time running cumulative at end of each day
func (d *DB) RequestsOverTimeMulti(days int) (*ChartSeries, error) {
	const q = `
WITH daily AS (
SELECT date(ts) AS day, COUNT(*) AS n
FROM request_events
WHERE ts >= date('now', ?)
GROUP BY day
),
cumul AS (
SELECT day, n,
SUM(n) OVER (ORDER BY day ROWS UNBOUNDED PRECEDING) AS total
FROM daily
)
SELECT day, n, total FROM cumul ORDER BY day`
	rows, err := d.Query(q, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, fmt.Errorf("requests over time multi: %w", err)
	}
	defer rows.Close()

	labels := make([]string, 0)
	newVals := make([]float64, 0)
	totalVals := make([]float64, 0)
	for rows.Next() {
		var day string
		var n, total int64
		if err := rows.Scan(&day, &n, &total); err != nil {
			return nil, fmt.Errorf("scan requests over time multi: %w", err)
		}
		labels = append(labels, day)
		newVals = append(newVals, float64(n))
		totalVals = append(totalVals, float64(total))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &ChartSeries{
		Labels: labels,
		Series: []SeriesLine{
			{Name: "New Requests", Color: "#22c55e", Values: newVals},
			{Name: "Total Requests", Color: "#a855f7", Values: totalVals},
		},
	}, nil
}

// HostTraffic holds per-host request counts split by protocol.
type HostTraffic struct {
	Host string `json:"host"`
	HTTP int64  `json:"http"`
	WS   int64  `json:"ws"`
}

// UpsertHostTraffic increments the HTTP or WS counter for host in host_traffic.
// isWS=true increments ws_count; isWS=false increments http_count.
// Called during archive ingestion for each parsed request event.
func (d *DB) UpsertHostTraffic(tx interface {
	Exec(query string, args ...any) (sql.Result, error)
}, host string, isWS bool) error {
	if host == "" {
		return nil
	}
	if isWS {
		_, err := tx.Exec(`INSERT INTO host_traffic (host, ws_count) VALUES (?, 1)
			ON CONFLICT(host) DO UPDATE SET ws_count = ws_count + 1`, host)
		return err
	}
	_, err := tx.Exec(`INSERT INTO host_traffic (host, http_count) VALUES (?, 1)
		ON CONFLICT(host) DO UPDATE SET http_count = http_count + 1`, host)
	return err
}

// CountRequestsByHost returns per-host pre-aggregated request counts from host_traffic.
func (d *DB) CountRequestsByHost() ([]HostTraffic, error) {
	const q = `SELECT host, http_count, ws_count FROM host_traffic ORDER BY http_count DESC`
	rows, err := d.Query(q)
	if err != nil {
		return nil, fmt.Errorf("count requests by host: %w", err)
	}
	defer rows.Close()
	out := make([]HostTraffic, 0)
	for rows.Next() {
		var t HostTraffic
		if err := rows.Scan(&t.Host, &t.HTTP, &t.WS); err != nil {
			return nil, fmt.Errorf("scan host traffic: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Archive summary
// ---------------------------------------------------------------------------

// ArchiveSummary holds aggregate stats across all ingested archives.
type ArchiveSummary struct {
	TotalArchives  int64  `json:"total_archives"`
	TotalBytes     int64  `json:"total_bytes"`
	TotalRequests  int64  `json:"total_requests"`
	TotalRateLimit int64  `json:"total_ratelimit"`
	LastIngestedAt string `json:"last_ingested_at"` // RFC3339, empty if none
	LastFilename   string `json:"last_filename"`
}

// ArchiveSummary returns aggregate stats from the ingested_archives table.
func (d *DB) ArchiveSummary() (*ArchiveSummary, error) {
	s := &ArchiveSummary{}

	row := d.QueryRow(`
SELECT
COUNT(*),
COALESCE(SUM(size_bytes),0),
COALESCE(SUM(request_count),0),
COALESCE(SUM(ratelimit_count),0),
COALESCE(MAX(ingested_at),''),
COALESCE((SELECT filename FROM ingested_archives ORDER BY ingested_at DESC LIMIT 1),'')
FROM ingested_archives`)

	return s, row.Scan(
		&s.TotalArchives,
		&s.TotalBytes,
		&s.TotalRequests,
		&s.TotalRateLimit,
		&s.LastIngestedAt,
		&s.LastFilename,
	)
}

// ListIPAccountsExceedingRatelimit returns IP accounts with ratelimit_events >= threshold.
// Only returns ip and ratelimit_events columns for efficiency.
func (d *DB) ListIPAccountsExceedingRatelimit(threshold int64, limit int) ([]*IPAccount, error) {
	const q = `SELECT ip, ratelimit_events FROM ip_accounts
           WHERE ratelimit_events >= ? ORDER BY ratelimit_events DESC LIMIT ?`
	rows, err := d.Query(q, threshold, limit)
	if err != nil {
		return nil, fmt.Errorf("list exceeding ratelimit: %w", err)
	}
	defer rows.Close()
	var out []*IPAccount
	for rows.Next() {
		a := &IPAccount{}
		if err := rows.Scan(&a.IP, &a.RatelimitEvents); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
