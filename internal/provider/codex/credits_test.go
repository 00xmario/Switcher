package codex

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"switcher/internal/store"
)

// Codex reports its credit balance in the usage response; auto-reload comes
// from ChatGPT's settings, asked once per topUpTTL.
func TestUsageReadsCredits(t *testing.T) {
	old := oauthHTTPClient
	t.Cleanup(func() { oauthHTTPClient = old })
	topUps := 0
	oauthHTTPClient = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		body := ""
		switch r.URL.Path {
		case "/backend-api/codex/usage":
			body = `{"plan_type":"pro","rate_limit":{"primary_window":{"limit_window_seconds":18000,"used_percent":100,"reset_at":2000000000}},
				"credits":{"has_credits":true,"unlimited":false,"balance":"58672.4"}}`
		case "/backend-api/subscriptions/auto_top_up/settings":
			topUps++
			if r.Header.Get("ChatGPT-Account-Id") != "acct" {
				t.Fatal("auto-reload asked without the account")
			}
			body = `{"is_enabled":true,"recharge_threshold":"125","recharge_target":"250","recharge_monthly_limit":null}`
		default:
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	p := New()
	acc := store.Account{ID: "x", Token: store.Token{AccessToken: "fixture-access", AccountID: "acct"}}
	for range 2 {
		u, err := p.Usage(context.Background(), acc)
		if err != nil {
			t.Fatal(err)
		}
		c := u.Credits
		if c == nil || c.Balance != 58672.4 || c.Currency != "" || c.AutoReload == nil || !*c.AutoReload || c.ReloadBelow != 125 || c.ReloadTo != 250 {
			t.Fatalf("credits = %+v", c)
		}
	}
	if topUps != 1 {
		t.Fatalf("auto-reload asked %d times", topUps)
	}
}

// No credits and none on the way: nothing to show. Unlimited credits are
// shown without asking about auto-reload.
func TestCreditsShownOnlyWhenThere(t *testing.T) {
	old := oauthHTTPClient
	t.Cleanup(func() { oauthHTTPClient = old })
	oauthHTTPClient = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/backend-api/subscriptions/auto_top_up/settings" {
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 404, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	zero := "0"
	if c := New().credits(context.Background(), store.Account{ID: "a"}, &codexCredits{Balance: &zero}); c != nil {
		t.Fatalf("empty credits shown: %+v", c)
	}
	if c := New().credits(context.Background(), store.Account{ID: "b"}, nil); c != nil {
		t.Fatal("absent credits shown")
	}
	oauthHTTPClient = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("asked %s for unlimited credits", r.URL.Path)
		return nil, nil
	})}
	if c := New().credits(context.Background(), store.Account{ID: "c"}, &codexCredits{Unlimited: true}); c == nil || !c.Unlimited {
		t.Fatalf("unlimited credits = %+v", c)
	}
}

// A failed check keeps the last auto-reload setting for a while, then
// drops it rather than showing an old setting as current.
func TestTopUpFailureKeepsThenDropsTheSetting(t *testing.T) {
	old := oauthHTTPClient
	t.Cleanup(func() { oauthHTTPClient = old })
	failing := false
	oauthHTTPClient = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if failing {
			return &http.Response{StatusCode: 500, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"is_enabled":true}`))}, nil
	})}
	p := New()
	acc := store.Account{ID: "x", Token: store.Token{AccessToken: "fixture-access", AccountID: "acct"}}
	if s := p.topUp(context.Background(), acc); s == nil || !s.enabled {
		t.Fatalf("first read = %+v", s)
	}
	failing = true
	age := func(d time.Duration) {
		e := p.topUps["x"]
		e.at, e.fetched = e.at.Add(-d), e.fetched.Add(-d)
		p.topUps["x"] = e
	}
	age(topUpTTL)
	if s := p.topUp(context.Background(), acc); s == nil {
		t.Fatal("a failed check lost the setting")
	}
	age(topUpStaleAfter)
	if s := p.topUp(context.Background(), acc); s != nil {
		t.Fatalf("a stale setting stayed: %+v", s)
	}
}
