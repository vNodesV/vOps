package valedit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// httpClient never follows redirects: redirect targets are not re-validated by
// SafeRESTURL, so a public URL redirecting to an internal/metadata endpoint
// would otherwise bypass the SSRF guard.
var httpClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// OnChainMeta is the editable validator description + commission from staking REST.
type OnChainMeta struct {
	Moniker           string `json:"moniker"`
	Identity          string `json:"identity"`
	Website           string `json:"website"`
	SecurityContact   string `json:"security_contact"`
	Details           string `json:"details"`
	CommissionRate    string `json:"commission_rate"`
	CommissionMax     string `json:"commission_max_rate"`
	CommissionMaxChg  string `json:"commission_max_change_rate"`
	MinSelfDelegation string `json:"min_self_delegation"`
	Jailed            bool   `json:"jailed"`
	Status            string `json:"status"`
	Tokens            string `json:"tokens,omitempty"`
	OperatorAddress   string `json:"operator_address,omitempty"`
	Error             string `json:"error,omitempty"`
}

// FetchOnChainMeta GETs /cosmos/staking/v1beta1/validators/{valoper}.
// restURL must already be validated (SSRF-safe) by the caller when user-supplied.
func FetchOnChainMeta(ctx context.Context, restURL, valoper string) OnChainMeta {
	var out OnChainMeta
	if restURL == "" || valoper == "" {
		out.Error = "missing rest_url or valoper"
		return out
	}
	restURL = strings.TrimRight(restURL, "/")
	u := restURL + "/cosmos/staking/v1beta1/validators/" + url.PathEscape(valoper)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		out.Error = "bad request"
		return out
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		out.Error = "rest unreachable"
		return out
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		out.Error = "read failed"
		return out
	}
	if resp.StatusCode != http.StatusOK {
		out.Error = fmt.Sprintf("rest status %d", resp.StatusCode)
		return out
	}

	var raw struct {
		Validator struct {
			OperatorAddress   string `json:"operator_address"`
			Jailed            bool   `json:"jailed"`
			Status            string `json:"status"`
			Tokens            string `json:"tokens"`
			MinSelfDelegation string `json:"min_self_delegation"`
			Description       struct {
				Moniker         string `json:"moniker"`
				Identity        string `json:"identity"`
				Website         string `json:"website"`
				SecurityContact string `json:"security_contact"`
				Details         string `json:"details"`
			} `json:"description"`
			Commission struct {
				CommissionRates struct {
					Rate          string `json:"rate"`
					MaxRate       string `json:"max_rate"`
					MaxChangeRate string `json:"max_change_rate"`
				} `json:"commission_rates"`
			} `json:"commission"`
		} `json:"validator"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		out.Error = "decode failed"
		return out
	}
	v := raw.Validator
	out.OperatorAddress = v.OperatorAddress
	out.Jailed = v.Jailed
	out.Status = v.Status
	out.Tokens = v.Tokens
	out.MinSelfDelegation = v.MinSelfDelegation
	out.Moniker = v.Description.Moniker
	out.Identity = v.Description.Identity
	out.Website = v.Description.Website
	out.SecurityContact = v.Description.SecurityContact
	out.Details = v.Description.Details
	out.CommissionRate = v.Commission.CommissionRates.Rate
	out.CommissionMax = v.Commission.CommissionRates.MaxRate
	out.CommissionMaxChg = v.Commission.CommissionRates.MaxChangeRate
	return out
}

// SafeRESTURL returns true if u is http(s) and host is not a loopback/link-local
// when allowPrivate is false. When allowPrivate is true (fleet-internal REST),
// private IPs are permitted but still require http/https scheme.
func SafeRESTURL(raw string, allowPrivate bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	// Block obvious credentials-in-URL.
	if u.User != nil {
		return false
	}
	validIP := func(ip net.IP) bool {
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return false
		}
		if !allowPrivate && (ip.IsLoopback() || ip.IsPrivate()) {
			return false
		}
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return validIP(ip)
	}
	lh := strings.ToLower(host)
	if !allowPrivate && (lh == "localhost" || strings.HasSuffix(lh, ".localhost") || lh == "metadata.google.internal") {
		return false
	}
	// Hostname — resolve now and validate every resolved address to catch
	// hostnames pointing at loopback/private/metadata addresses.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		if !validIP(a.IP) {
			return false
		}
	}
	return true
}

// Bech32PrefixFromValoper extracts account prefix from valoper address.
// e.g. cheqdvaloper1… → cheqd
func Bech32PrefixFromValoper(valoper string) string {
	idx := strings.Index(valoper, "valoper1")
	if idx <= 0 {
		return ""
	}
	return valoper[:idx]
}
