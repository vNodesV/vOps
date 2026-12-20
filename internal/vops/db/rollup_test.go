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
