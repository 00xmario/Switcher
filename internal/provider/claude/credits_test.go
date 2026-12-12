package claude

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"switcher/internal/store"
)

// A Pro or Max account's usage credits come from the organization's prepaid
// balance, with this month's extra usage from the usage response; the
// balance is asked once per creditsTTL.
func TestUsageReadsUsageCredits(t *testing.T) {
	prepaid := 0
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		body := ""
		switch req.URL.Path {
		case "/api/oauth/usage":
			body = `{"five_hour":{"utilization":20,"resets_at":"2030-01-01T00:00:00Z"},"seven_day":{"utilization":40,"resets_at":"2030-01-05T00:00:00Z"},
				"extra_usage":{"is_enabled":true,"monthly_limit":5000,"used_credits":1240,"utilization":24.8,"currency":"usd"}}`
		case "/api/oauth/organizations/0b6c1f2e-3a4d-4e5f-8a9b-0c1d2e3f4a5b/prepaid/credits":
			prepaid++
			if req.Header.Get("Authorization") != "Bearer fixture-access" {
				t.Fatalf("prepaid credits asked without the account's token")
			}
			body = `{"amount":19786,"currency":"USD","balance":{"money":null,"credits":{"amount_minor":19786,"exponent":2}},
				"auto_reload_settings":{"enabled":true,"threshold_in_minor_units":500,"reload_to_in_minor_units":1500},
				"tranches":[{"remaining_amount_minor_units":412,"expires_at":null}],
				"promo_tranches":[{"remaining_amount_minor_units":5596,"expires_at":"2030-09-19T00:00:00Z"},{"remaining_amount_minor_units":100,"expires_at":"2030-09-19T00:00:00Z"}]}`
		default:
			t.Fatalf("unexpected request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	identity, _ := json.Marshal(map[string]string{"organizationUuid": "0b6c1f2e-3a4d-4e5f-8a9b-0c1d2e3f4a5b"})
	acc := store.Account{ID: "c", Provider: "claude", Plan: "max", Token: store.Token{AccessToken: "fixture-access"}, ClaudeCode: &store.ClaudeCodeLogin{OAuthAccount: identity}}
	p := New()
	u, err := p.Usage(context.Background(), acc)
	if err != nil {
		t.Fatal(err)
	}
	c := u.Credits
	if c == nil {
		t.Fatal("no usage credits")
	}
	if c.Balance != 197.86 || c.Currency != "USD" || c.AutoReload == nil || !*c.AutoReload || c.ReloadBelow != 5 || c.ReloadTo != 15 {
		t.Fatalf("balance = %+v", c)
	}
	if c.MonthSpent == nil || *c.MonthSpent != 12.4 || c.MonthLimit != 50 {
		t.Fatalf("this month = %+v", c)
	}
	if want := time.Date(2030, 9, 19, 0, 0, 0, 0, time.UTC).Unix(); c.ExpiresAt != want || c.Expiring != 56.96 {
		t.Fatalf("expiring = %v %v", c.ExpiresAt, c.Expiring)
	}
	if len(u.Windows) != 2 {
		t.Fatalf("windows = %+v", u.Windows)
	}
	if _, err := p.Usage(context.Background(), acc); err != nil || prepaid != 1 {
		t.Fatalf("prepaid asked %d times, want once (err %v)", prepaid, err)
	}
}

// An organization without a prepaid balance (403) and extra usage off has
// no credits, and is not asked again for hours.
func TestUsageWithoutUsageCredits(t *testing.T) {
	prepaid := 0
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/prepaid/credits") {
			prepaid++
			return &http.Response{StatusCode: 403, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
			`{"five_hour":{"utilization":20},"extra_usage":{"is_enabled":false}}`))}, nil
	})}
	identity, _ := json.Marshal(map[string]string{"organizationUuid": "0b6c1f2e-3a4d-4e5f-8a9b-0c1d2e3f4a5b"})
	acc := store.Account{ID: "c", Provider: "claude", Plan: "pro", Token: store.Token{AccessToken: "fixture-access"}, ClaudeCode: &store.ClaudeCodeLogin{OAuthAccount: identity}}
	p := New()
	for range 2 {
		u, err := p.Usage(context.Background(), acc)
		if err != nil || u.Credits != nil {
			t.Fatalf("credits = %+v, err %v", u.Credits, err)
		}
	}
	if prepaid != 1 {
		t.Fatalf("prepaid asked %d times", prepaid)
	}
}

// A balance of money with no auto-reload and a zero amount reads as zero;
// a balance in the money object takes its own exponent.
func TestParsePrepaid(t *testing.T) {
	c, err := parsePrepaid([]byte(`{"amount":null,"currency":"","balance":{"money":{"amount_minor":5597,"currency":"eur","exponent":2}},"auto_reload_settings":null}`), time.Now())
	if err != nil || c.Balance != 55.97 || c.Currency != "EUR" || c.AutoReload != nil {
		t.Fatalf("parsed %+v, %v", c, err)
	}
	if _, err := parsePrepaid([]byte(`[1,2]`), time.Now()); err == nil {
		t.Fatal("a list read as a balance")
	}
}

// Only a UUID is put in the request path, and only an ISO currency code is
// passed on.
func TestCreditsInputsAreChecked(t *testing.T) {
	for org, want := range map[string]bool{
		"0b6c1f2e-3a4d-4e5f-8a9b-0c1d2e3f4a5b":  true,
		"..":                                    false,
		"../../v1/x-3a4d-4e5f-8a9b-0c1d2e3f4a5": false,
		"0b6c1f2e/3a4d-4e5f-8a9b-0c1d2e3f4a5b":  false,
		"":                                      false,
	} {
		if validOrganization(org) != want {
			t.Errorf("validOrganization(%q) = %v", org, !want)
		}
	}
	for in, want := range map[string]string{"usd": "USD", " EUR ": "EUR", "US$": "", "\x1b[31": "", "DOLLARS": ""} {
		if got := currencyCode(in); got != want {
			t.Errorf("currencyCode(%q) = %q, want %q", in, got, want)
		}
	}
}

// A failed check keeps the last balance for a while, then drops it rather
// than showing an old balance as current.
func TestPrepaidFailureKeepsThenDropsTheBalance(t *testing.T) {
	failing := false
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		if failing {
			return &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"amount":1000,"currency":"USD"}`))}, nil
	})}
	identity, _ := json.Marshal(map[string]string{"organizationUuid": "0b6c1f2e-3a4d-4e5f-8a9b-0c1d2e3f4a5b"})
	acc := store.Account{ID: "c", Provider: "claude", Token: store.Token{AccessToken: "fixture-access"}, ClaudeCode: &store.ClaudeCodeLogin{OAuthAccount: identity}}
	p := New()
	if c := p.prepaid(context.Background(), acc); c == nil || c.Balance != 10 {
		t.Fatalf("first read = %+v", c)
	}
	failing = true
	age := func(d time.Duration) {
		e := p.prepaidCache["c"]
		e.at, e.fetched = e.at.Add(-d), e.fetched.Add(-d)
		p.prepaidCache["c"] = e
	}
	age(creditsTTL)
	if c := p.prepaid(context.Background(), acc); c == nil || c.Balance != 10 {
		t.Fatalf("a failed check lost the balance: %+v", c)
	}
	age(creditsStaleAfter)
	if c := p.prepaid(context.Background(), acc); c != nil {
		t.Fatalf("a stale balance stayed: %+v", c)
	}
}
