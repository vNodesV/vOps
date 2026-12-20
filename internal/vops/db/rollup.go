package db

// rollup.go — pre-aggregated daily rollups + fast dashboard chart queries.
//
// request_events holds tens of millions of rows on production; any GROUP BY
// over a 30-day window takes ~45s and times out behind the proxy. ingest
// rebuilds one day of aggregates per archive (the request log carries one
// timestamp per archive, so the cost is a single indexed range scan), and the
// chart endpoints read only the small daily_* tables.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

var chartColors = []string{
	"#4e8cf7", "#f97316", "#22c55e", "#a855f7", "#ef4444",
	"#eab308", "#06b6d4", "#ec4899", "#84cc16", "#6366f1",
}

// dayBounds returns the RFC3339 range [start, end) covering day (YYYY-MM-DD).
func dayBounds(day string) (string, string, error) {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return "", "", fmt.Errorf("rollup: bad day %q: %w", day, err)
	}
	return t.Format("2006-01-02") + "T00:00:00Z",
		t.AddDate(0, 0, 1).Format("2006-01-02") + "T00:00:00Z", nil
}

// dayLabels returns `days` consecutive UTC day labels ending today.
func dayLabels(days int) []string {
	if days < 1 {
		days = 1
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	out := make([]string, days)
	for i := 0; i < days; i++ {
		out[i] = today.AddDate(0, 0, -days+1+i).Format("2006-01-02")
	}
	return out
}

// RebuildDay recomputes daily_stats + daily_breakdown for one day from the
// raw event tables. Idempotent: existing rows for the day are replaced.
func (d *DB) RebuildDay(day string) error {
	start, end, err := dayBounds(day)
	if err != nil {
		return err
	}

	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("rollup: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM daily_stats WHERE day = ?`, day); err != nil {
		return fmt.Errorf("rollup: clear stats: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM daily_breakdown WHERE day = ?`, day); err != nil {
		return fmt.Errorf("rollup: clear breakdown: %w", err)
	}

	// One indexed range scan for all request dimensions.
	rows, err := tx.Query(`
		SELECT UPPER(COALESCE(NULLIF(status,''),'(none)')) AS status,
		       COALESCE(NULLIF(host,''),'(none)') AS host,
		       COALESCE(NULLIF(country,''),'(unknown)') AS country,
		       COALESCE(NULLIF(asn,''),'(unknown)') AS asn,
		       COALESCE(NULLIF(method,''),'(none)') AS method,
		       CASE WHEN lower(route) LIKE 'ws%' OR lower(route) = 'websocket' THEN 'ws' ELSE 'http' END AS proto,
		       COUNT(*)
		FROM request_events
		WHERE ts >= ? AND ts < ?
		GROUP BY 1, 2, 3, 4, 5, 6`, start, end)
	if err != nil {
		return fmt.Errorf("rollup: scan requests: %w", err)
	}

	var total, ws int64
	agg := map[string]map[string]int64{} // kind -> key -> n
	add := func(kind, key string, n int64) {
		m := agg[kind]
		if m == nil {
			m = map[string]int64{}
			agg[kind] = m
		}
		m[key] += n
	}
	for rows.Next() {
		var status, host, country, asn, method, proto string
		var n int64
		if err := rows.Scan(&status, &host, &country, &asn, &method, &proto, &n); err != nil {
			rows.Close()
			return fmt.Errorf("rollup: scan row: %w", err)
		}
		status = strings.ToUpper(status)
		host = strings.ToUpper(host)
		country = strings.ToUpper(country)
		asn = strings.ToUpper(asn)
		method = strings.ToUpper(method)
		total += n
		if proto == "ws" {
			ws += n
		}
		add("host", host, n)
		add("country", country, n)
		add("asn", asn, n)
		add("method", method, n)
		add("route", proto, n)
		add("status", status, n)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("rollup: rows: %w", err)
	}
	rows.Close()

	// Top paths only — cardinality is unbounded (scanner probes).
	pathRows, err := tx.Query(`
		SELECT path, COUNT(*) AS n FROM request_events
		WHERE ts >= ? AND ts < ? AND path <> ''
		GROUP BY path ORDER BY n DESC LIMIT 200`, start, end)
	if err != nil {
		return fmt.Errorf("rollup: scan paths: %w", err)
	}
	for pathRows.Next() {
		var p string
		var n int64
		if err := pathRows.Scan(&p, &n); err != nil {
			pathRows.Close()
			return fmt.Errorf("rollup: scan path: %w", err)
		}
		add("path", p, n)
	}
	if err := pathRows.Err(); err != nil {
		pathRows.Close()
		return fmt.Errorf("rollup: path rows: %w", err)
	}
	pathRows.Close()

	// Rate-limit events carry real per-event timestamps.
	var rlTotal int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM ratelimit_events WHERE ts >= ? AND ts < ?`,
		start, end).Scan(&rlTotal); err != nil {
		return fmt.Errorf("rollup: ratelimit total: %w", err)
	}
	rlRows, err := tx.Query(`
		SELECT COALESCE(NULLIF(reason,''),'(none)'), COUNT(*) FROM ratelimit_events
		WHERE ts >= ? AND ts < ? GROUP BY 1`, start, end)
	if err != nil {
		return fmt.Errorf("rollup: scan ratelimits: %w", err)
	}
	for rlRows.Next() {
		var reason string
		var n int64
		if err := rlRows.Scan(&reason, &n); err != nil {
			rlRows.Close()
			return fmt.Errorf("rollup: scan ratelimit: %w", err)
		}
		add("rl_reason", reason, n)
	}
	if err := rlRows.Err(); err != nil {
		rlRows.Close()
		return fmt.Errorf("rollup: ratelimit rows: %w", err)
	}
	rlRows.Close()

	if _, err := tx.Exec(`INSERT INTO daily_stats
		(day, requests, ratelimit, ws_requests)
		VALUES (?, ?, ?, ?)`,
		day, total, rlTotal, ws); err != nil {
		return fmt.Errorf("rollup: insert stats: %w", err)
	}

	stmt, err := tx.Prepare(`INSERT INTO daily_breakdown (day, kind, key, n) VALUES (?, ?, ?, ?)
		ON CONFLICT(day, kind, key) DO UPDATE SET n = excluded.n`)
	if err != nil {
		return fmt.Errorf("rollup: prepare breakdown: %w", err)
	}
	defer stmt.Close()
	for kind, m := range agg {
		for key, n := range m {
			if _, err := stmt.Exec(day, kind, key, n); err != nil {
				return fmt.Errorf("rollup: insert breakdown %s/%s: %w", kind, key, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("rollup: commit: %w", err)
	}
	return nil
}

// RebuildDays rebuilds the rollup for each distinct day in days (deduplicated).
func (d *DB) RebuildDays(days []string) error {
	seen := map[string]bool{}
	for _, day := range days {
		if day == "" || seen[day] {
			continue
		}
		seen[day] = true
		if err := d.RebuildDay(day); err != nil {
			return err
		}
	}
	return nil
}

// BackfillRollup rebuilds every day in the last `days` window that has events
// but no daily_stats row yet. Safe to run in a background goroutine.
func (d *DB) BackfillRollup(days int) error {
	for _, day := range dayLabels(days) {
		var have int
		if err := d.QueryRow(`SELECT COUNT(*) FROM daily_stats WHERE day = ?`, day).Scan(&have); err != nil {
			return fmt.Errorf("rollup: check day %s: %w", day, err)
		}
		if have > 0 {
			continue
		}
		start, end, err := dayBounds(day)
		if err != nil {
			return err
		}
		var any int
		if err := d.QueryRow(`SELECT 1 FROM request_events WHERE ts >= ? AND ts < ? LIMIT 1`,
			start, end).Scan(&any); err != nil {
			continue // no events that day
		}
		if err := d.RebuildDay(day); err != nil {
			return fmt.Errorf("rollup: backfill %s: %w", day, err)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Helpers for chart queries
// ---------------------------------------------------------------------------

// seriesFromDaily builds a multi-series chart from daily_stats for the window.
func (d *DB) seriesFromDaily(days int, cols map[string]string) (*ChartSeries, error) {
	labels := dayLabels(days)
	byDay := make(map[string]map[string]float64, len(labels))
	rows, err := d.Query(`SELECT day, `+colList(cols)+` FROM daily_stats WHERE day >= ?`,
		labels[0])
	if err != nil {
		return nil, fmt.Errorf("chart daily: %w", err)
	}
	defer rows.Close()
	names := colNames(cols)
	for rows.Next() {
		var day string
		vals := make([]float64, len(names))
		dest := make([]any, len(names)+1)
		dest[0] = &day
		for i := range vals {
			dest[i+1] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("chart daily scan: %w", err)
		}
		m := make(map[string]float64, len(names))
		for i, n := range names {
			m[n] = vals[i]
		}
		byDay[day] = m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := &ChartSeries{Labels: labels}
	for i, n := range names {
		vals := make([]float64, len(labels))
		for j, day := range labels {
			vals[j] = byDay[day][n]
		}
		out.Series = append(out.Series, SeriesLine{Name: n, Color: chartColors[i%len(chartColors)], Values: vals})
	}
	return out, nil
}

func colNames(cols map[string]string) []string {
	names := make([]string, 0, len(cols))
	for n := range cols {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func colList(cols map[string]string) string {
	names := colNames(cols)
	s := ""
	for i, n := range names {
		if i > 0 {
			s += ", "
		}
		s += cols[n]
	}
	return s
}

// breakdownSeries builds a multi-series chart from daily_breakdown, keeping the
// top `top` keys by total volume across the window.
func (d *DB) breakdownSeries(kind string, days, top int) (*ChartSeries, error) {
	labels := dayLabels(days)
	keys, err := d.topBreakdownKeys(kind, labels[0], top)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return &ChartSeries{Labels: labels, Series: []SeriesLine{}}, nil
	}
	pos := make(map[string]int, len(keys))
	for i, k := range keys {
		pos[k] = i
	}
	vals := make([][]float64, len(keys))
	for i := range vals {
		vals[i] = make([]float64, len(labels))
	}
	rows, err := d.Query(`SELECT day, key, n FROM daily_breakdown WHERE kind = ? AND day >= ?`, kind, labels[0])
	if err != nil {
		return nil, fmt.Errorf("chart breakdown %s: %w", kind, err)
	}
	defer rows.Close()
	dayPos := make(map[string]int, len(labels))
	for i, day := range labels {
		dayPos[day] = i
	}
	for rows.Next() {
		var day, key string
		var n int64
		if err := rows.Scan(&day, &key, &n); err != nil {
			return nil, err
		}
		if i, ok := dayPos[day]; ok {
			if k, ok := pos[key]; ok {
				vals[k][i] = float64(n)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := &ChartSeries{Labels: labels}
	for i, k := range keys {
		out.Series = append(out.Series, SeriesLine{Name: k, Color: chartColors[i%len(chartColors)], Values: vals[i]})
	}
	return out, nil
}

func (d *DB) topBreakdownKeys(kind, since string, top int) ([]string, error) {
	rows, err := d.Query(`SELECT key, SUM(n) AS s FROM daily_breakdown
		WHERE kind = ? AND day >= ? GROUP BY key ORDER BY s DESC LIMIT ?`, kind, since, top)
	if err != nil {
		return nil, fmt.Errorf("chart top %s: %w", kind, err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		var s int64
		if err := rows.Scan(&k, &s); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// breakdownPoints sums one breakdown kind across the window (bar/pie charts).
func (d *DB) breakdownPoints(kind string, days, top int) ([]ChartPoint, error) {
	labels := dayLabels(days)
	rows, err := d.Query(`SELECT key, SUM(n) AS s FROM daily_breakdown
		WHERE kind = ? AND day >= ? GROUP BY key ORDER BY s DESC LIMIT ?`, kind, labels[0], top)
	if err != nil {
		return nil, fmt.Errorf("chart points %s: %w", kind, err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var k string
		var s int64
		if err := rows.Scan(&k, &s); err != nil {
			return nil, err
		}
		out = append(out, ChartPoint{Label: k, Value: float64(s)})
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Traffic charts
// ---------------------------------------------------------------------------

func (d *DB) ChartRequestsOverTime(days int) (*ChartSeries, error) {
	base, err := d.seriesFromDaily(days, map[string]string{"New Requests": "requests"})
	if err != nil {
		return nil, err
	}
	total := make([]float64, len(base.Labels))
	var run float64
	for i, v := range base.Series[0].Values {
		run += v
		total[i] = run
	}
	base.Series = append(base.Series, SeriesLine{Name: "Total Requests", Color: chartColors[1], Values: total})
	return base, nil
}

func (d *DB) ChartRatelimitsByReason(days int) (*ChartSeries, error) {
	return d.breakdownSeries("rl_reason", days, 5)
}

func (d *DB) ChartTrafficByHost(days int) (*ChartSeries, error) {
	return d.breakdownSeries("host", days, 5)
}

func (d *DB) ChartOutcomeOverTime(days int) (*ChartSeries, error) {
	return d.breakdownSeries("status", days, 5)
}

func (d *DB) ChartMethodMix(days int) (*ChartSeries, error) {
	return d.breakdownSeries("method", days, 6)
}

func (d *DB) ChartWSvsHTTP(days int) (*ChartSeries, error) {
	return d.seriesFromDaily(days, map[string]string{
		"WebSocket": "ws_requests", "HTTP": "requests - ws_requests",
	})
}

func (d *DB) ChartTopCountriesOverTime(days int) (*ChartSeries, error) {
	return d.breakdownSeries("country", days, 5)
}

func (d *DB) ChartEndpointSummary(days int) ([]ChartPoint, error) {
	return d.breakdownPoints("path", days, 10)
}

func (d *DB) ChartTopASNsByRequests(days int) ([]ChartPoint, error) {
	return d.breakdownPoints("asn", days, 10)
}

func (d *DB) ChartRateLimitsByHour(days int) ([]ChartPoint, error) {
	labels := dayLabels(days)
	counts := make([]int64, 24)
	rows, err := d.Query(`SELECT CAST(strftime('%H', ts) AS INTEGER) AS h, COUNT(*)
		FROM ratelimit_events WHERE ts >= ? GROUP BY h`, labels[0]+"T00:00:00Z")
	if err != nil {
		return nil, fmt.Errorf("chart ratelimit hour: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var h int
		var n int64
		if err := rows.Scan(&h, &n); err != nil {
			return nil, err
		}
		if h >= 0 && h < 24 {
			counts[h] = n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ChartPoint, 0, 24)
	for h, n := range counts {
		out = append(out, ChartPoint{Label: fmt.Sprintf("%02d:00", h), Value: float64(n)})
	}
	return out, nil
}

func (d *DB) ChartStatusBreakdown(days int) ([]ChartPoint, error) {
	return d.breakdownPoints("status", days, 8)
}

func (d *DB) ChartTopIPsByRequests() ([]ChartPoint, error) {
	rows, err := d.Query(`SELECT ip, total_requests FROM ip_accounts
		ORDER BY total_requests DESC LIMIT 10`)
	if err != nil {
		return nil, fmt.Errorf("chart top ips: %w", err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var ip string
		var n int64
		if err := rows.Scan(&ip, &n); err != nil {
			return nil, err
		}
		out = append(out, ChartPoint{Label: ip, Value: float64(n)})
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// IP / threat charts
// ---------------------------------------------------------------------------

func (d *DB) ChartNewIPsByCountry(days int) (*ChartSeries, error) {
	labels := dayLabels(days)
	keys, err := d.topIPCountries(days, 5)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return &ChartSeries{Labels: labels, Series: []SeriesLine{}}, nil
	}
	pos := map[string]int{}
	for i, k := range keys {
		pos[k] = i
	}
	vals := make([][]float64, len(keys))
	for i := range vals {
		vals[i] = make([]float64, len(labels))
	}
	dayPos := map[string]int{}
	for i, day := range labels {
		dayPos[day] = i
	}
	rows, err := d.Query(`SELECT substr(first_seen,1,10) AS day,
		COALESCE(NULLIF(country,''),'(unknown)') AS country, COUNT(*)
		FROM ip_accounts WHERE first_seen >= ? GROUP BY day, country`, labels[0])
	if err != nil {
		return nil, fmt.Errorf("chart new ips by country: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var day, country string
		var n int64
		if err := rows.Scan(&day, &country, &n); err != nil {
			return nil, err
		}
		if i, ok := dayPos[day]; ok {
			if k, ok := pos[country]; ok {
				vals[k][i] = float64(n)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := &ChartSeries{Labels: labels}
	for i, k := range keys {
		out.Series = append(out.Series, SeriesLine{Name: k, Color: chartColors[i%len(chartColors)], Values: vals[i]})
	}
	return out, nil
}

func (d *DB) topIPCountries(days, top int) ([]string, error) {
	rows, err := d.Query(`SELECT COALESCE(NULLIF(country,''),'(unknown)') AS c, COUNT(*) AS n
		FROM ip_accounts WHERE first_seen >= ? GROUP BY c ORDER BY n DESC LIMIT ?`,
		dayLabels(days)[0], top)
	if err != nil {
		return nil, fmt.Errorf("chart ip countries: %w", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (d *DB) ChartThreatDistribution() ([]ChartPoint, error) {
	return d.scoreBuckets("threat_score")
}

func (d *DB) ChartAbuseDistribution() ([]ChartPoint, error) {
	return d.scoreBuckets("abuse_score")
}

func (d *DB) scoreBuckets(col string) ([]ChartPoint, error) {
	rows, err := d.Query(`SELECT ` + col + ` FROM ip_accounts WHERE ` + col + ` >= 0`)
	if err != nil {
		return nil, fmt.Errorf("chart %s: %w", col, err)
	}
	defer rows.Close()
	names := []string{"0", "1-24", "25-49", "50-74", "75-99", "100"}
	edges := []float64{1, 25, 50, 75, 100}
	counts := make([]int64, len(names))
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		for i, e := range edges {
			if float64(v) < e {
				counts[i]++
				goto next
			}
		}
		counts[len(names)-1]++
	next:
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ChartPoint, 0, len(names))
	for i, n := range names {
		out = append(out, ChartPoint{Label: n, Value: float64(counts[i])})
	}
	return out, nil
}

func (d *DB) ChartBlockedOverTime(days int) (*ChartSeries, error) {
	labels := dayLabels(days)
	byDay := map[string]float64{}
	rows, err := d.Query(`SELECT substr(blocked_at,1,10) AS day, COUNT(*)
		FROM blocked_ips WHERE blocked_at >= ? GROUP BY day`, labels[0])
	if err != nil {
		return nil, fmt.Errorf("chart blocked: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var n int64
		if err := rows.Scan(&day, &n); err != nil {
			return nil, err
		}
		byDay[day] = float64(n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	vals := make([]float64, len(labels))
	for i, day := range labels {
		vals[i] = byDay[day]
	}
	return &ChartSeries{
		Labels: labels,
		Series: []SeriesLine{{Name: "Blocked IPs", Color: chartColors[4], Values: vals}},
	}, nil
}

func (d *DB) ChartTopASNsByIPs(top int) ([]ChartPoint, error) {
	rows, err := d.Query(`SELECT COALESCE(NULLIF(asn,''),'(unknown)') AS a, COUNT(*) AS n
		FROM ip_accounts GROUP BY a ORDER BY n DESC LIMIT ?`, top)
	if err != nil {
		return nil, fmt.Errorf("chart top asn ips: %w", err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out = append(out, ChartPoint{Label: k, Value: float64(n)})
	}
	return out, rows.Err()
}

func (d *DB) ChartIntelCoverage() ([]ChartPoint, error) {
	var total, vt, abuse, shodan int64
	if err := d.QueryRow(`SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN vt_data <> '' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN abuse_data <> '' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN shodan_data <> '' THEN 1 ELSE 0 END),0)
		FROM ip_accounts`).Scan(&total, &vt, &abuse, &shodan); err != nil {
		return nil, fmt.Errorf("chart intel coverage: %w", err)
	}
	return []ChartPoint{
		{Label: "VirusTotal", Value: float64(vt)},
		{Label: "AbuseIPDB", Value: float64(abuse)},
		{Label: "Shodan", Value: float64(shodan)},
		{Label: "No intel", Value: float64(total - vt)},
	}, nil
}

func (d *DB) ChartPortExposure(top int) ([]ChartPoint, error) {
	rows, err := d.Query(`SELECT open_ports FROM ip_accounts WHERE open_ports <> ''`)
	if err != nil {
		return nil, fmt.Errorf("chart ports: %w", err)
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var ports []int
		if json.Unmarshal([]byte(raw), &ports) != nil {
			continue
		}
		for _, p := range ports {
			counts[strconv.Itoa(p)]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	type kv struct {
		k string
		n int64
	}
	list := make([]kv, 0, len(counts))
	for k, n := range counts {
		list = append(list, kv{k, n})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].n > list[j].n })
	if len(list) > top {
		list = list[:top]
	}
	out := make([]ChartPoint, 0, len(list))
	for _, e := range list {
		out = append(out, ChartPoint{Label: e.k, Value: float64(e.n)})
	}
	return out, nil
}

func (d *DB) ChartProtocolMix() ([]ChartPoint, error) {
	rows, err := d.Query(`SELECT COALESCE(NULLIF(protocol,''),'(unknown)') AS p, COUNT(*)
		FROM ip_accounts GROUP BY p ORDER BY 2 DESC LIMIT 10`)
	if err != nil {
		return nil, fmt.Errorf("chart protocol: %w", err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out = append(out, ChartPoint{Label: k, Value: float64(n)})
	}
	return out, rows.Err()
}

func (d *DB) ChartCountryDistribution(top int) ([]ChartPoint, error) {
	rows, err := d.Query(`SELECT COALESCE(NULLIF(country,''),'(unknown)') AS c, COUNT(*)
		FROM ip_accounts GROUP BY c ORDER BY 2 DESC LIMIT ?`, top)
	if err != nil {
		return nil, fmt.Errorf("chart countries: %w", err)
	}
	defer rows.Close()
	out := make([]ChartPoint, 0)
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out = append(out, ChartPoint{Label: k, Value: float64(n)})
	}
	return out, rows.Err()
}

func (d *DB) ChartOSINTFreshness() ([]ChartPoint, error) {
	now := time.Now().UTC()
	weekAgo := now.AddDate(0, 0, -7).Format(time.RFC3339)
	monthAgo := now.AddDate(0, 0, -30).Format(time.RFC3339)
	var fresh, month, stale, never int64
	if err := d.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN osint_updated_at >= ? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN osint_updated_at < ? AND osint_updated_at >= ? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN osint_updated_at <> '' AND osint_updated_at < ? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN osint_updated_at = '' THEN 1 ELSE 0 END),0)
		FROM ip_accounts`, weekAgo, weekAgo, monthAgo, monthAgo).
		Scan(&fresh, &month, &stale, &never); err != nil {
		return nil, fmt.Errorf("chart osint freshness: %w", err)
	}
	return []ChartPoint{
		{Label: "Last 7d", Value: float64(fresh)},
		{Label: "8-30d", Value: float64(month)},
		{Label: ">30d", Value: float64(stale)},
		{Label: "Never", Value: float64(never)},
	}, nil
}

func (d *DB) ChartRatelimitReasons(days int) ([]ChartPoint, error) {
	return d.breakdownPoints("rl_reason", days, 10)
}

// ---------------------------------------------------------------------------
// Hourly rollup + short-range (1h / 24h) charts
// ---------------------------------------------------------------------------

// hourKey is the hourly_stats primary key format (YYYY-MM-DDTHH, UTC).
const hourKeyLayout = "2006-01-02T15"

// hourBounds returns the RFC3339 range [start, end) covering hour (YYYY-MM-DDTHH).
func hourBounds(hour string) (string, string, error) {
	t, err := time.Parse(hourKeyLayout, hour)
	if err != nil {
		return "", "", fmt.Errorf("hourly rollup: bad hour %q: %w", hour, err)
	}
	return t.Format("2006-01-02T15:04:05Z"),
		t.Add(time.Hour).Format("2006-01-02T15:04:05Z"), nil
}

// hourBuckets returns `n` consecutive UTC hour keys ending with the current hour.
func hourBuckets(n int) []string {
	if n < 1 {
		n = 1
	}
	now := time.Now().UTC().Truncate(time.Hour)
	out := make([]string, n)
	for i := 0; i < n; i++ {
		out[i] = now.Add(time.Duration(-(n - 1 - i)) * time.Hour).Format(hourKeyLayout)
	}
	return out
}

// hourKeyLabel turns an hour key into a short chart label ("MM-DD HH:00").
func hourKeyLabel(key string) string {
	if len(key) != len("2006-01-02T15") {
		return key
	}
	return key[5:10] + " " + key[11:13] + ":00"
}

// RebuildHour recomputes hourly_stats for one hour from the raw event tables.
// Idempotent: the existing row is replaced.
func (d *DB) RebuildHour(hour string) error {
	start, end, err := hourBounds(hour)
	if err != nil {
		return err
	}

	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("hourly rollup: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var requests, ws int64
	if err := tx.QueryRow(`
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN lower(route) LIKE 'ws%' OR lower(route) = 'websocket' THEN 1 ELSE 0 END), 0)
		FROM request_events WHERE ts >= ? AND ts < ?`, start, end).Scan(&requests, &ws); err != nil {
		return fmt.Errorf("hourly rollup: scan requests: %w", err)
	}
	var rl int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM ratelimit_events WHERE ts >= ? AND ts < ?`,
		start, end).Scan(&rl); err != nil {
		return fmt.Errorf("hourly rollup: scan ratelimits: %w", err)
	}

	if _, err := tx.Exec(`INSERT INTO hourly_stats (hour, requests, ratelimit, ws_requests)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(hour) DO UPDATE SET
			requests = excluded.requests,
			ratelimit = excluded.ratelimit,
			ws_requests = excluded.ws_requests`,
		hour, requests, rl, ws); err != nil {
		return fmt.Errorf("hourly rollup: upsert %s: %w", hour, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("hourly rollup: commit: %w", err)
	}
	return nil
}

// RebuildHours rebuilds the hourly rollup for each distinct hour in hours.
func (d *DB) RebuildHours(hours []string) error {
	seen := map[string]bool{}
	for _, hour := range hours {
		if hour == "" || seen[hour] {
			continue
		}
		seen[hour] = true
		if err := d.RebuildHour(hour); err != nil {
			return err
		}
	}
	return nil
}

// BackfillHourly rebuilds the hourly rollup for the last `hours` hours. Hours
// with no events are recorded as zero rows so later startups skip them.
// Safe to run in a background goroutine.
func (d *DB) BackfillHourly(hours int) error {
	if hours < 1 {
		hours = 1
	}
	now := time.Now().UTC().Truncate(time.Hour)
	for i := 0; i < hours; i++ {
		key := now.Add(-time.Duration(i) * time.Hour).Format(hourKeyLayout)
		var have int
		if err := d.QueryRow(`SELECT COUNT(*) FROM hourly_stats WHERE hour = ?`, key).Scan(&have); err != nil {
			return fmt.Errorf("hourly rollup: check %s: %w", key, err)
		}
		if have > 0 {
			continue
		}
		start, end, err := hourBounds(key)
		if err != nil {
			return err
		}
		var any int
		if err := d.QueryRow(`SELECT 1 FROM request_events WHERE ts >= ? AND ts < ? LIMIT 1`,
			start, end).Scan(&any); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				if _, err2 := d.Exec(`INSERT INTO hourly_stats (hour, requests, ratelimit, ws_requests)
					VALUES (?, 0, 0, 0) ON CONFLICT(hour) DO NOTHING`, key); err2 != nil {
					return fmt.Errorf("hourly rollup: seed empty %s: %w", key, err2)
				}
				continue
			}
			return fmt.Errorf("hourly rollup: probe %s: %w", key, err)
		}
		if err := d.RebuildHour(key); err != nil {
			return err
		}
	}
	return nil
}

// ChartRequestsLast24h returns requests per hour over the last 24 hours plus
// the cumulative total across the window.
func (d *DB) ChartRequestsLast24h() (*ChartSeries, error) {
	keys := hourBuckets(24)
	byHour := make(map[string]float64, len(keys))
	rows, err := d.Query(`SELECT hour, requests FROM hourly_stats WHERE hour >= ?`, keys[0])
	if err != nil {
		return nil, fmt.Errorf("chart requests 24h: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var hour string
		var n int64
		if err := rows.Scan(&hour, &n); err != nil {
			return nil, err
		}
		byHour[hour] = float64(n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	labels := make([]string, len(keys))
	newVals := make([]float64, len(keys))
	totalVals := make([]float64, len(keys))
	var run float64
	for i, key := range keys {
		labels[i] = hourKeyLabel(key)
		v := byHour[key]
		newVals[i] = v
		run += v
		totalVals[i] = run
	}
	return &ChartSeries{
		Labels: labels,
		Series: []SeriesLine{
			{Name: "New Requests", Color: chartColors[0], Values: newVals},
			{Name: "Total Requests", Color: chartColors[1], Values: totalVals},
		},
	}, nil
}

// rangeBucketStart returns the start of the 12x5min window ending at the
// current 5-minute bucket.
func rangeBucketStart(now time.Time) time.Time {
	return now.UTC().Truncate(5 * time.Minute).Add(-55 * time.Minute)
}

// rangeBucketLabels returns the 12 "HH:MM" labels for the 1h window.
func rangeBucketLabels(start time.Time) []string {
	labels := make([]string, 12)
	for i := range labels {
		labels[i] = start.Add(time.Duration(i) * 5 * time.Minute).Format("15:04")
	}
	return labels
}

// ChartRequestsLastHour returns requests per 5-minute bucket over the last
// hour (scanned directly from the indexed ts column) plus the cumulative total.
func (d *DB) ChartRequestsLastHour() (*ChartSeries, error) {
	start := rangeBucketStart(time.Now())
	startTs := start.Format("2006-01-02T15:04:05Z")
	rows, err := d.Query(`SELECT substr(ts, 1, 16) AS minute, COUNT(*)
		FROM request_events WHERE ts >= ? GROUP BY minute`, startTs)
	if err != nil {
		return nil, fmt.Errorf("chart requests 1h: %w", err)
	}
	defer rows.Close()
	buckets := make([]float64, 12)
	for rows.Next() {
		var minute string
		var n int64
		if err := rows.Scan(&minute, &n); err != nil {
			return nil, err
		}
		t, err := time.Parse("2006-01-02T15:04", minute)
		if err != nil {
			continue
		}
		idx := int(t.Sub(start) / (5 * time.Minute))
		if idx >= 0 && idx < len(buckets) {
			buckets[idx] += float64(n)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	totalVals := make([]float64, len(buckets))
	var run float64
	for i, v := range buckets {
		run += v
		totalVals[i] = run
	}
	return &ChartSeries{
		Labels: rangeBucketLabels(start),
		Series: []SeriesLine{
			{Name: "New Requests", Color: chartColors[0], Values: buckets},
			{Name: "Total Requests", Color: chartColors[1], Values: totalVals},
		},
	}, nil
}

// ChartIPsLast24h returns new IPs per hour over the last 24 hours plus the
// cumulative total (all IPs seen up to each bucket).
func (d *DB) ChartIPsLast24h() (*ChartSeries, error) {
	keys := hourBuckets(24)
	startTs := keys[0] + ":00:00Z"
	var before float64
	if err := d.QueryRow(`SELECT COUNT(*) FROM ip_accounts WHERE first_seen <> '' AND first_seen < ?`,
		startTs).Scan(&before); err != nil {
		return nil, fmt.Errorf("chart ips 24h base: %w", err)
	}
	byHour := make(map[string]float64)
	rows, err := d.Query(`SELECT substr(first_seen, 1, 13) AS hour, COUNT(*)
		FROM ip_accounts WHERE first_seen >= ? GROUP BY hour`, startTs)
	if err != nil {
		return nil, fmt.Errorf("chart ips 24h: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var hour string
		var n int64
		if err := rows.Scan(&hour, &n); err != nil {
			return nil, err
		}
		byHour[hour] = float64(n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	labels := make([]string, len(keys))
	newVals := make([]float64, len(keys))
	totalVals := make([]float64, len(keys))
	run := before
	for i, key := range keys {
		labels[i] = hourKeyLabel(key)
		v := byHour[key]
		newVals[i] = v
		run += v
		totalVals[i] = run
	}
	return &ChartSeries{
		Labels: labels,
		Series: []SeriesLine{
			{Name: "New IPs", Color: chartColors[0], Values: newVals},
			{Name: "Total IPs", Color: chartColors[1], Values: totalVals},
		},
	}, nil
}

// ChartIPsLastHour returns new IPs per 5-minute bucket over the last hour plus
// the cumulative total.
func (d *DB) ChartIPsLastHour() (*ChartSeries, error) {
	start := rangeBucketStart(time.Now())
	startTs := start.Format("2006-01-02T15:04:05Z")
	var before float64
	if err := d.QueryRow(`SELECT COUNT(*) FROM ip_accounts WHERE first_seen <> '' AND first_seen < ?`,
		startTs).Scan(&before); err != nil {
		return nil, fmt.Errorf("chart ips 1h base: %w", err)
	}
	rows, err := d.Query(`SELECT substr(first_seen, 1, 16) AS minute, COUNT(*)
		FROM ip_accounts WHERE first_seen >= ? GROUP BY minute`, startTs)
	if err != nil {
		return nil, fmt.Errorf("chart ips 1h: %w", err)
	}
	defer rows.Close()
	buckets := make([]float64, 12)
	for rows.Next() {
		var minute string
		var n int64
		if err := rows.Scan(&minute, &n); err != nil {
			return nil, err
		}
		t, err := time.Parse("2006-01-02T15:04", minute)
		if err != nil {
			continue
		}
		idx := int(t.Sub(start) / (5 * time.Minute))
		if idx >= 0 && idx < len(buckets) {
			buckets[idx] += float64(n)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	totalVals := make([]float64, len(buckets))
	run := before
	for i, v := range buckets {
		run += v
		totalVals[i] = run
	}
	return &ChartSeries{
		Labels: rangeBucketLabels(start),
		Series: []SeriesLine{
			{Name: "New IPs", Color: chartColors[0], Values: buckets},
			{Name: "Total IPs", Color: chartColors[1], Values: totalVals},
		},
	}, nil
}
