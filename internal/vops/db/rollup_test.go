package db_test

import (
	"testing"
	"time"

	"github.com/vNodesV/vOps/internal/vops/db"
)

func TestRollupRebuildAndCharts(t *testing.T) {
	d := openTestDB(t)
	day := time.Now().UTC().Format("2006-01-02")
	ts := day + "T12:00:00Z"

	events := []*db.RequestEvent{
		{Archive: "a.tar.gz", Ts: ts, IP: "1.1.1.1", Method: "GET", Path: "/rpc/status", Host: "rpc.example", Route: "RPC", Status: "COMPLETED", Country: "US", ASN: "AS1"},
		{Archive: "a.tar.gz", Ts: ts, IP: "2.2.2.2", Method: "POST", Path: "/api/tx", Host: "api.example", Route: "API", Status: "FAILED", Country: "FR", ASN: "AS2"},
		{Archive: "a.tar.gz", Ts: ts, IP: "1.1.1.1", Method: "GET", Path: "/websocket", Host: "rpc.example", Route: "WSS", Status: "COMPLETED", Country: "US", ASN: "AS1"},
	}
	for _, e := range events {
		if _, err := d.Exec(`INSERT INTO request_events
			(archive, ts, request_id, ip, method, path, host, route, status, country, asn, user_agent)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			e.Archive, e.Ts, "", e.IP, e.Method, e.Path, e.Host, e.Route, e.Status, e.Country, e.ASN, ""); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
	if _, err := d.Exec(`INSERT INTO ratelimit_events
		(archive, ts, ip, reason) VALUES (?,?,?,?)`, "a.tar.gz", ts, "1.1.1.1", "rps"); err != nil {
		t.Fatalf("insert rl: %v", err)
	}
	// Two IP accounts for the account-based charts.
	for _, acc := range []*db.IPAccount{
		{IP: "1.1.1.1", FirstSeen: ts, LastSeen: ts, TotalRequests: 10, Status: "active", Country: "US", ASN: "AS1", OpenPorts: "[80,443]", ThreatScore: -1, AbuseScore: -1, VTMalicious: -1, Hostnames: "[]", Tags: "[]", ThreatFlags: "[]", Services: "{}"},
		{IP: "2.2.2.2", FirstSeen: ts, LastSeen: ts, TotalRequests: 5, Status: "flagged", Country: "FR", ASN: "AS2", OpenPorts: "[22]", ThreatScore: 60, AbuseScore: 25, VTMalicious: -1, Hostnames: "[]", Tags: "[]", ThreatFlags: "[]", Services: "{}"},
	} {
		if err := d.UpsertIPAccount(acc); err != nil {
			t.Fatalf("upsert account: %v", err)
		}
	}

	if err := d.RebuildDay(day); err != nil {
		t.Fatalf("rebuild day: %v", err)
	}

	series, err := d.ChartRequestsOverTime(30)
	if err != nil {
		t.Fatalf("requests over time: %v", err)
	}
	if len(series.Labels) != 30 || series.Labels[29] != day {
		t.Fatalf("labels = %v", series.Labels)
	}
	if series.Series[0].Values[29] != 3 {
		t.Errorf("requests today = %v, want 3", series.Series[0].Values[29])
	}
	if series.Series[1].Values[29] != 3 {
		t.Errorf("total requests = %v, want 3", series.Series[1].Values[29])
	}

	hosts, err := d.ChartTrafficByHost(30)
	if err != nil || len(hosts.Series) != 2 {
		t.Fatalf("traffic by host: %v series=%d", err, len(hosts.Series))
	}
	outcomes, err := d.ChartOutcomeOverTime(30)
	if err != nil || len(outcomes.Series) != 2 {
		t.Fatalf("outcomes: %v series=%d", err, len(outcomes.Series))
	}
	ws, err := d.ChartWSvsHTTP(30)
	if err != nil || len(ws.Series) != 2 {
		t.Fatalf("ws vs http: %v", err)
	}
	for _, s := range ws.Series {
		if s.Name == "WebSocket" && s.Values[29] != 1 {
			t.Errorf("ws today = %v, want 1", s.Values[29])
		}
		if s.Name == "HTTP" && s.Values[29] != 2 {
			t.Errorf("http today = %v, want 2", s.Values[29])
		}
	}
	reasons, err := d.ChartRatelimitReasons(30)
	if err != nil || len(reasons) != 1 || reasons[0].Label != "rps" || reasons[0].Value != 1 {
		t.Fatalf("ratelimit reasons: %v %+v", err, reasons)
	}
	ports, err := d.ChartPortExposure(10)
	if err != nil || len(ports) != 3 {
		t.Fatalf("port exposure: %v %+v", err, ports)
	}
	coverage, err := d.ChartIntelCoverage()
	if err != nil || len(coverage) != 4 {
		t.Fatalf("intel coverage: %v %+v", err, coverage)
	}
	if _, err := d.ChartThreatDistribution(); err != nil {
		t.Fatalf("threat distribution: %v", err)
	}
	if _, err := d.ChartOSINTFreshness(); err != nil {
		t.Fatalf("osint freshness: %v", err)
	}
}

func TestHourlyRollupsAndRangeCharts(t *testing.T) {
	d := openTestDB(t)
	ts := time.Now().UTC().Truncate(time.Minute).Format("2006-01-02T15:04:05Z")
	hourKey := ts[:13]

	for _, e := range []*db.RequestEvent{
		{Archive: "h.tar.gz", Ts: ts, IP: "1.1.1.1", Method: "GET", Path: "/rpc", Host: "rpc.example", Route: "RPC", Status: "COMPLETED", Country: "US", ASN: "AS1"},
		{Archive: "h.tar.gz", Ts: ts, IP: "2.2.2.2", Method: "POST", Path: "/api", Host: "api.example", Route: "API", Status: "COMPLETED", Country: "FR", ASN: "AS2"},
		{Archive: "h.tar.gz", Ts: ts, IP: "1.1.1.1", Method: "GET", Path: "/ws", Host: "rpc.example", Route: "WSS", Status: "COMPLETED", Country: "US", ASN: "AS1"},
	} {
		if _, err := d.Exec(`INSERT INTO request_events
			(archive, ts, request_id, ip, method, path, host, route, status, country, asn, user_agent)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			e.Archive, e.Ts, "", e.IP, e.Method, e.Path, e.Host, e.Route, e.Status, e.Country, e.ASN, ""); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
	if _, err := d.Exec(`INSERT INTO ratelimit_events (archive, ts, ip, reason) VALUES (?,?,?,?)`,
		"h.tar.gz", ts, "1.1.1.1", "rps"); err != nil {
		t.Fatalf("insert rl: %v", err)
	}
	if err := d.UpsertIPAccount(&db.IPAccount{
		IP: "1.1.1.1", FirstSeen: ts, LastSeen: ts, TotalRequests: 2, Status: "active",
		Country: "US", ASN: "AS1", OpenPorts: "[]", ThreatScore: -1, AbuseScore: -1,
		VTMalicious: -1, Hostnames: "[]", Tags: "[]", ThreatFlags: "[]", Services: "{}",
	}); err != nil {
		t.Fatalf("upsert account: %v", err)
	}

	if err := d.RebuildHours([]string{hourKey}); err != nil {
		t.Fatalf("rebuild hour: %v", err)
	}
	var ws int64
	if err := d.QueryRow(`SELECT ws_requests FROM hourly_stats WHERE hour = ?`, hourKey).Scan(&ws); err != nil {
		t.Fatalf("hourly_stats: %v", err)
	}
	if ws != 1 {
		t.Errorf("ws_requests = %d, want 1", ws)
	}

	s24, err := d.ChartRequestsLast24h()
	if err != nil {
		t.Fatalf("requests 24h: %v", err)
	}
	if len(s24.Labels) != 24 || len(s24.Series) != 2 {
		t.Fatalf("requests 24h shape: labels=%d series=%d", len(s24.Labels), len(s24.Series))
	}
	if s24.Series[0].Values[23] != 3 || s24.Series[1].Values[23] != 3 {
		t.Errorf("requests 24h last bucket: new=%v total=%v, want 3/3", s24.Series[0].Values[23], s24.Series[1].Values[23])
	}

	s1h, err := d.ChartRequestsLastHour()
	if err != nil {
		t.Fatalf("requests 1h: %v", err)
	}
	var sum1h float64
	for _, v := range s1h.Series[0].Values {
		sum1h += v
	}
	if len(s1h.Labels) != 12 || len(s1h.Series) != 2 || sum1h != 3 || s1h.Series[1].Values[11] != 3 {
		t.Errorf("requests 1h: labels=%d series=%d sum=%v total=%v, want 12/2/3/3", len(s1h.Labels), len(s1h.Series), sum1h, s1h.Series[1].Values[11])
	}

	ips24, err := d.ChartIPsLast24h()
	if err != nil {
		t.Fatalf("ips 24h: %v", err)
	}
	if len(ips24.Series) != 2 {
		t.Errorf("ips 24h series count = %d, want 2", len(ips24.Series))
	}
	if ips24.Series[0].Values[23] != 1 || ips24.Series[1].Values[23] != 1 {
		t.Errorf("ips 24h last bucket: new=%v total=%v, want 1/1", ips24.Series[0].Values[23], ips24.Series[1].Values[23])
	}

	ips1h, err := d.ChartIPsLastHour()
	if err != nil {
		t.Fatalf("ips 1h: %v", err)
	}
	var ipsSum float64
	for _, v := range ips1h.Series[0].Values {
		ipsSum += v
	}
	if len(ips1h.Series) != 2 || ipsSum != 1 || ips1h.Series[1].Values[11] != 1 {
		t.Errorf("ips 1h: series=%d sum=%v total=%v, want 2/1/1", len(ips1h.Series), ipsSum, ips1h.Series[1].Values[11])
	}

	if err := d.BackfillHourly(2); err != nil {
		t.Fatalf("backfill hourly: %v", err)
	}
}
