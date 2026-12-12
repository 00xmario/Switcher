package phone

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

const (
	key    = "add-on-secret"
	origin = "https://switcher-mac.tail1.ts.net"
)

var myPhone = Identity{Node: "nPhone", Device: "marios-iphone", OS: "iOS", User: "me@example.com"}

type call struct{ method, path, remote, body string }

type harness struct {
	t      *testing.T
	access *Access
	h      *Handler
	mu     sync.Mutex
	calls  []call
	clock  time.Time
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	x := &harness{t: t, clock: time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)}
	x.access = New(filepath.Join(t.TempDir(), "phone.json"))
	x.access.now = func() time.Time { return x.clock }
	if err := x.access.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		x.mu.Lock()
		x.calls = append(x.calls, call{r.Method, r.URL.Path, r.RemoteAddr, string(body)})
		x.mu.Unlock()
		switch r.URL.Path {
		case "/api/tokens":
			if r.URL.Query().Get("days") == "7" {
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"scanning":true,"days":7}`))
				return
			}
			_, _ = w.Write([]byte(`{"scanning":false,"stale":false,"days":30,"summary":{"total_cost_usd":12.5,"total_tokens":1000,
				"time_zone":"Europe/Amsterdam","scan_ms":12,"devices":[{"name":"k12","host":true,"tokens":5,"updated_ms":99}],
				"providers":[{"provider":"claude","cost_usd":12.5,"secret":"x"}]},
				"sharing":{"host":"k12","error":"dial tcp 100.64.0.1:8788"},"debug_paths":["/Users/me/.claude"]}`))
			return
		case "/api/system/fleet":
			_, _ = w.Write([]byte(`{"layout":"rows","auto":false,"machines":[{"id":"self","machine":"k12","role":"host","this":true,"available":true,"cpu":23,"memory":61,"menu":true,"addr":"100.64.0.9"},
				{"id":"a1b2c3d4e5f6","machine":"MacBook Air","available":false,"reason":"offline","seen_at":1700000000,"token":"SECRET"}]}`))
			return
		case "/api/system/fleet/apps":
			_, _ = w.Write([]byte(`{"machine":"MacBook Air","available":true,"cpu":40,"memory":82,"apps":[{"name":"Chrome","cpu":30,"memory":2048,"pids":[9]}],"asked":"` + r.URL.Query().Get("id") + `"}`))
			return
		case "/api/insights/limits":
			_, _ = w.Write([]byte(`{"now":1700000000,"since":1699395200,"days":7,"burn_hours":3,"q":"` + r.URL.RawQuery + `",
				"pools":[{"provider":"codex","window":"Weekly","accounts":2,"capacity":200,"remaining":120,"empty_now":0,"burn":{"3h":2.5},
				"recorded":[{"t":1,"remaining":2,"capacity":3}],"projected":[],"resets":[],"next_reset":{"t":1700100000,"name":"a@example.com","gain":40},"limit_hits":1}],
				"accounts":[{"id":"codex-a","provider":"codex","name":"a@example.com","active":true,"limit_hits":1,
				"windows":[{"label":"Weekly","used":40,"known":true,"burn":1.5,"series":[[1,2]],"empty_in":7200}]}],
				"events":[{"t":1699999000,"kind":"switch","provider":"codex","account":"codex-a","to":"codex-b","name":"a@example.com","to_name":"b@example.com"}]}`))
			return
		case "/api/system/apps":
			_, _ = w.Write([]byte(`{"machine":"k12","available":true,"cpu":23,"memory":61,"apps":[{"name":"node","processes":3,"cpu":12.5,"memory":1024,"gpu_memory":5}],
				"processes":200,"gpu_apps":false,"pids":[1,2,3]}`))
			return
		}
		if r.URL.Path == "/api/state" {
			_, _ = w.Write([]byte(`{"active":{"codex":"codex-a"},"version":"1.0.1","hub_management_key":"SECRET-KEY",
				"desktop_relay":{"on":true},"claude_code":{"x":1},"update":{},
				"accounts":[{"id":"codex-a","provider":"codex","email":"a@example.com","plan":"prolite","active":true,
				"usage":{"windows":[{"label":"Weekly","used_percent":100}]},"reset_credits":{"count":1,"next_id":"credit_1"},
				"auto_use_reset":"global","health":{"condition":"usage_current","last_usage_success":1700000000,"error":"SECRET-HEALTH"},"quota_epoch":"e",
				"inactive":true,"usage_limit":10,"at_limit":true,"native_active":true,"end_date":"2026-11-29","ending":true}],
				"antigravity_other_models":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","outcome":"reset","account":{"email":"a@example.com"}}`))
	})
	x.h = &Handler{Access: x.access, Key: func() string { return key }, Inner: inner,
		Static: fstest.MapFS{"phone.html": {Data: []byte("<html>phone</html>")}, "phone.js": {Data: []byte("js")}},
		Mac:    func() string { return "Mac" }, Version: func() string { return "1.33.0" }}
	return x
}

// do sends a request the way the add-on passes it on.
func (x *harness) do(method, path string, id Identity, cookies []*http.Cookie, header http.Header, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set(keyHeader, key)
	r.Header.Set(nodeHeader, id.Node)
	r.Header.Set(deviceHeader, id.Device)
	r.Header.Set(originHeader, origin)
	if method != http.MethodGet {
		r.Header.Set("Origin", origin)
	}
	for k, v := range header {
		r.Header.Set(k, v[0])
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	return w
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name && c.MaxAge >= 0 {
			return c
		}
	}
	return nil
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return out
}

// pair walks a phone through approval and returns its session cookie and
// CSRF token.
func (x *harness) pair(id Identity) (*http.Cookie, string) {
	x.t.Helper()
	w := x.do(http.MethodPost, "/api/pair", id, nil, nil, "")
	if w.Code != http.StatusOK {
		x.t.Fatalf("pair: %d %s", w.Code, w.Body.String())
	}
	code := decode(x.t, w)["code"].(string)
	poll := cookie(w, pairCookie)
	if poll == nil || !poll.Secure || !poll.HttpOnly || poll.SameSite != http.SameSiteStrictMode {
		x.t.Fatalf("pairing cookie %+v", poll)
	}
	if got := decode(x.t, x.do(http.MethodGet, "/api/pair", id, []*http.Cookie{poll}, nil, ""))["status"]; got != "waiting" {
		x.t.Fatalf("before approval: %v", got)
	}
	if _, err := x.access.Approve(code[:3] + " " + code[3:]); err != nil {
		x.t.Fatal(err)
	}
	w = x.do(http.MethodGet, "/api/pair", id, []*http.Cookie{poll}, nil, "")
	answer := decode(x.t, w)
	session := cookie(w, sessionCookie)
	if answer["status"] != "approved" || session == nil || !session.Secure || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode {
		x.t.Fatalf("approval: %v cookie %+v", answer, session)
	}
	return session, answer["csrf"].(string)
}

func TestOnlyTheAddOnReachesThePhoneListener(t *testing.T) {
	x := newHarness(t)
	for _, tc := range []struct {
		name string
		edit func(r *http.Request)
	}{
		{"no key", func(r *http.Request) { r.Header.Del(keyHeader) }},
		{"wrong key", func(r *http.Request) { r.Header.Set(keyHeader, "add-on-secreT") }},
		{"no device", func(r *http.Request) { r.Header.Del(nodeHeader) }},
		{"no origin", func(r *http.Request) { r.Header.Del(originHeader) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set(keyHeader, key)
			r.Header.Set(nodeHeader, myPhone.Node)
			r.Header.Set(originHeader, origin)
			tc.edit(r)
			w := httptest.NewRecorder()
			x.h.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("status %d, want 403", w.Code)
			}
		})
	}
	// Without a running add-on nothing gets in, not even with an empty key.
	x.h.Key = func() string { return "" }
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set(nodeHeader, myPhone.Node)
	r.Header.Set(originHeader, origin)
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d with the add-on stopped", w.Code)
	}
}

func TestApprovedPhoneSeesAccountsWithoutSecrets(t *testing.T) {
	x := newHarness(t)
	session, _ := x.pair(myPhone)
	w := x.do(http.MethodGet, "/api/state", myPhone, []*http.Cookie{session}, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("state: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, secret := range []string{"SECRET-KEY", "hub_management_key", "desktop_relay", "claude_code", "auto_use_reset", "quota_epoch"} {
		if strings.Contains(body, secret) {
			t.Fatalf("state leaks %q: %s", secret, body)
		}
	}
	if !strings.Contains(body, `"next_id":"credit_1"`) || !strings.Contains(body, `"used_percent":100`) {
		t.Fatalf("state lacks usage or resets: %s", body)
	}
	if strings.Contains(body, "SECRET-HEALTH") {
		t.Fatalf("state passes more of health than how current usage is: %s", body)
	}
	for _, want := range []string{`"inactive":true`, `"usage_limit":10`, `"at_limit":true`, `"native_active":true`, `"end_date":"2026-11-29"`,
		`"ending":true`, `"antigravity_other_models":false`, `"condition":"usage_current"`, `"last_usage_success":1700000000`} {
		if !strings.Contains(body, want) {
			t.Fatalf("state lacks %s: %s", want, body)
		}
	}
	if x.calls[0].remote != innerAddr {
		t.Fatalf("inner request from %q; it must never look like this Mac", x.calls[0].remote)
	}
}

func TestSessionWorksOnlyFromThePhoneItWasIssuedTo(t *testing.T) {
	x := newHarness(t)
	session, _ := x.pair(myPhone)
	other := Identity{Node: "nLaptop", Device: "someone-else"}
	if w := x.do(http.MethodGet, "/api/state", other, []*http.Cookie{session}, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("stolen cookie from another device: %d", w.Code)
	}
	if w := x.do(http.MethodGet, "/api/state", myPhone, nil, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie: %d", w.Code)
	}
	forged := &http.Cookie{Name: sessionCookie, Value: strings.Repeat("a", 64)}
	if w := x.do(http.MethodGet, "/api/state", myPhone, []*http.Cookie{forged}, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("forged cookie: %d", w.Code)
	}
}

func TestActionsNeedCSRFAndTheSameOrigin(t *testing.T) {
	x := newHarness(t)
	session, csrf := x.pair(myPhone)
	jar := []*http.Cookie{session}
	reset := `{"credit_id":"credit_1"}`
	if w := x.do(http.MethodPost, "/api/accounts/codex-a/reset", myPhone, jar, nil, reset); w.Code != http.StatusForbidden {
		t.Fatalf("no csrf: %d", w.Code)
	}
	if w := x.do(http.MethodPost, "/api/accounts/codex-a/reset", myPhone, jar, http.Header{csrfHeader: {csrf}, "Origin": {"https://evil.example"}}, reset); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin: %d", w.Code)
	}
	if w := x.do(http.MethodPost, "/api/accounts/codex-a/reset", myPhone, jar, http.Header{csrfHeader: {csrf}, "Sec-Fetch-Site": {"cross-site"}}, reset); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d", w.Code)
	}
	if len(x.calls) != 0 {
		t.Fatalf("refused requests reached Switcher: %v", x.calls)
	}
	w := x.do(http.MethodPost, "/api/accounts/codex-a/reset", myPhone, jar, http.Header{csrfHeader: {csrf}}, reset)
	if w.Code != http.StatusOK || decode(t, w)["outcome"] != "reset" {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "a@example.com") {
		t.Fatalf("action answer carries account details: %s", w.Body.String())
	}
	got := x.calls[0]
	if got.method != http.MethodPost || got.path != "/api/accounts/codex-a/use-reset" || got.body != reset || got.remote != innerAddr {
		t.Fatalf("forwarded %+v", got)
	}
}

func TestOnlyTheFixedActionsAreReachable(t *testing.T) {
	x := newHarness(t)
	session, csrf := x.pair(myPhone)
	jar := []*http.Cookie{session}
	csrfHeaders := http.Header{csrfHeader: {csrf}}
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/auth/password"},
		{http.MethodPatch, "/api/settings"},
		{http.MethodDelete, "/api/accounts/codex-a"},
		{http.MethodPost, "/api/accounts/codex-a/activate"},
		{http.MethodPost, "/api/accounts/codex-a/use-reset"},
		{http.MethodPost, "/api/accounts/../settings/use"},
		{http.MethodPost, "/api/accounts/codex-a/use/x"},
		{http.MethodPost, "/api/login"},
		{http.MethodGet, "/api/remote"},
		// The phone reads the state when its page shows; it holds no
		// connection open waiting for changes.
		{http.MethodGet, "/api/state/changes"},
		{http.MethodGet, "/api/phone"},
		{http.MethodPost, "/api/phone/approve"},
		{http.MethodGet, "/v0/management/auth-files"},
		{http.MethodPost, "/codex/v1/responses"},
		{http.MethodGet, "/api/system"},
		{http.MethodGet, "/api/tokens/ledgers"},
		{http.MethodPost, "/api/tokens"},
		// The phone's Usage tab reads /api/tokens; its Limits tab reads
		// /api/insights/limits, through its own fixed answer.
		{http.MethodGet, "/api/insights"},
		{http.MethodGet, "/api/insights/codex-days"},
		{http.MethodPatch, "/api/accounts/codex-a"},
		{http.MethodPost, "/api/system/fleet"},
		{http.MethodGet, "/app.js"},
		{http.MethodGet, "/index.html"},
	} {
		if w := x.do(tc.method, tc.path, myPhone, jar, csrfHeaders, "{}"); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404: %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	if len(x.calls) != 0 {
		t.Fatalf("unlisted routes reached Switcher: %v", x.calls)
	}
	if w := x.do(http.MethodPost, "/api/accounts/codex-a/reset", myPhone, jar, csrfHeaders, `{"credit_id":"x\"}"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("odd credit id: %d", w.Code)
	}
}

func TestPhoneAccessOffClosesEverythingButThePage(t *testing.T) {
	x := newHarness(t)
	session, _ := x.pair(myPhone)
	if err := x.access.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if w := x.do(http.MethodGet, "/api/state", myPhone, []*http.Cookie{session}, nil, ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("state while off: %d", w.Code)
	}
	if w := x.do(http.MethodPost, "/api/pair", myPhone, nil, nil, ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("pairing while off: %d", w.Code)
	}
	if w := x.do(http.MethodGet, "/", myPhone, nil, nil, ""); w.Code != http.StatusOK || w.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("page while off: %d", w.Code)
	}
}

func TestRevokedOrIdlePhonesMustPairAgain(t *testing.T) {
	x := newHarness(t)
	session, _ := x.pair(myPhone)
	devices := x.access.Devices()
	if len(devices) != 1 || devices[0].Name != "marios-iphone" {
		t.Fatalf("devices %+v", devices)
	}
	if err := x.access.Revoke(devices[0].ID); err != nil {
		t.Fatal(err)
	}
	if w := x.do(http.MethodGet, "/api/state", myPhone, []*http.Cookie{session}, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked: %d", w.Code)
	}

	x.clock = x.clock.Add(requestGap)
	session, _ = x.pair(myPhone)
	x.clock = x.clock.Add(31 * 24 * time.Hour)
	if w := x.do(http.MethodGet, "/api/state", myPhone, []*http.Cookie{session}, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("idle for 31 days: %d", w.Code)
	}
}

func TestApprovalNeedsTheCodeShownOnThePhone(t *testing.T) {
	x := newHarness(t)
	w := x.do(http.MethodPost, "/api/pair", myPhone, nil, nil, "")
	code := decode(t, w)["code"].(string)
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	if _, err := x.access.Approve(wrong); !errors.Is(err, ErrNoCode) {
		t.Fatalf("wrong code: %v", err)
	}
	for i := 0; i < maxFailures; i++ {
		_, _ = x.access.Approve(wrong)
	}
	if _, err := x.access.Approve(code); !errors.Is(err, ErrTooManyMiss) {
		t.Fatalf("after many wrong codes: %v", err)
	}
	x.clock = x.clock.Add(codeTTL + time.Second)
	if _, err := x.access.Approve(code); !errors.Is(err, ErrNoCode) {
		t.Fatalf("expired code: %v", err)
	}
	if got := decode(t, x.do(http.MethodGet, "/api/pair", myPhone, []*http.Cookie{cookie(w, pairCookie)}, nil, ""))["status"]; got != "expired" {
		t.Fatalf("poll after expiry: %v", got)
	}
}

func TestAnotherDeviceCannotCollectAnApproval(t *testing.T) {
	x := newHarness(t)
	w := x.do(http.MethodPost, "/api/pair", myPhone, nil, nil, "")
	code, poll := decode(t, w)["code"].(string), cookie(w, pairCookie)
	if _, err := x.access.Approve(code); err != nil {
		t.Fatal(err)
	}
	thief := Identity{Node: "nThief", Device: "thief"}
	w = x.do(http.MethodGet, "/api/pair", thief, []*http.Cookie{poll}, nil, "")
	if decode(t, w)["status"] == "approved" || cookie(w, sessionCookie) != nil {
		t.Fatalf("another device collected the approval: %s", w.Body.String())
	}
	if len(x.access.Devices()) != 0 {
		t.Fatal("a device was added")
	}
}

func TestWaitingPhonesAreLimited(t *testing.T) {
	x := newHarness(t)
	for i := 0; i < maxPending; i++ {
		if w := x.do(http.MethodPost, "/api/pair", Identity{Node: "n" + string(rune('a'+i))}, nil, nil, ""); w.Code != http.StatusOK {
			t.Fatalf("pair %d: %d", i, w.Code)
		}
	}
	if w := x.do(http.MethodPost, "/api/pair", Identity{Node: "nz"}, nil, nil, ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("one too many: %d", w.Code)
	}
	// Asking again right away is refused; a little later it replaces the
	// phone's request.
	if w := x.do(http.MethodPost, "/api/pair", Identity{Node: "na"}, nil, nil, ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("same phone right away: %d", w.Code)
	}
	x.clock = x.clock.Add(requestGap)
	if w := x.do(http.MethodPost, "/api/pair", Identity{Node: "na"}, nil, nil, ""); w.Code != http.StatusOK {
		t.Fatalf("same phone again: %d", w.Code)
	}
	if got := len(x.access.Waiting()); got != maxPending {
		t.Fatalf("waiting %d", got)
	}
}

func TestSavedStateHoldsNoSessionAndIsPrivate(t *testing.T) {
	x := newHarness(t)
	session, _ := x.pair(myPhone)
	info, err := os.Stat(x.access.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	body, _ := os.ReadFile(x.access.path)
	if strings.Contains(string(body), session.Value) {
		t.Fatal("the session itself is saved")
	}
	reloaded := New(x.access.path)
	reloaded.now = x.access.now // the same day, not whatever day the test runs
	if _, _, ok := reloaded.Session(myPhone, session.Value); !ok {
		t.Fatal("session lost after a restart")
	}
}

func TestPhoneMakesAnAccountInactiveAndActiveAgain(t *testing.T) {
	x := newHarness(t)
	session, csrf := x.pair(myPhone)
	jar := []*http.Cookie{session}
	headers := http.Header{csrfHeader: {csrf}}
	for _, on := range []bool{true, false} {
		x.calls = nil
		body := `{"inactive":false,"usage_limit":50}`
		if on {
			body = `{"inactive":true}`
		}
		w := x.do(http.MethodPost, "/api/accounts/codex-a/inactive", myPhone, jar, headers, body)
		if w.Code != http.StatusOK || len(x.calls) != 1 {
			t.Fatalf("inactive %v: %d %s calls %v", on, w.Code, w.Body.String(), x.calls)
		}
		c := x.calls[0]
		want := `{"inactive":false}`
		if on {
			want = `{"inactive":true}`
		}
		if c.method != http.MethodPost || c.path != "/api/accounts/codex-a/inactive" || c.body != want {
			t.Fatalf("forwarded %+v, want POST inactive %s", c, want)
		}
	}
	x.calls = nil
	for _, body := range []string{``, `{}`, `{"inactive":"yes"}`, `[1]`} {
		if w := x.do(http.MethodPost, "/api/accounts/codex-a/inactive", myPhone, jar, headers, body); w.Code != http.StatusBadRequest {
			t.Errorf("body %q: %d, want 400", body, w.Code)
		}
	}
	if w := x.do(http.MethodPost, "/api/accounts/codex-a/inactive", myPhone, jar, nil, `{"inactive":true}`); w.Code == http.StatusOK {
		t.Fatalf("no csrf: %d", w.Code)
	}
	if len(x.calls) != 0 {
		t.Fatalf("refused requests reached Switcher: %v", x.calls)
	}
}

func TestTheAPIRouterAdmitsOnlyThePhoneRoutes(t *testing.T) {
	x := newHarness(t)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodDelete, "/api/accounts/codex-a"},
		{http.MethodPost, "/api/update"},
		{http.MethodPost, "/api/login"},
		{http.MethodPatch, "/api/settings"},
		{http.MethodPost, "/api/accounts/codex-a/recheck"},
		{http.MethodGet, "/api/remote"},
		{http.MethodGet, "/api/state/changes"},
	} {
		if status, _ := x.h.call(r, tc.method, tc.path, nil); status < 400 {
			t.Errorf("%s %s: %d", tc.method, tc.path, status)
		}
	}
	if len(x.calls) != 0 {
		t.Fatalf("the router let through %v", x.calls)
	}
	if status, _ := x.h.call(r, http.MethodPost, "/api/accounts/codex-a/use-reset", []byte(`{}`)); status != http.StatusOK || len(x.calls) != 1 {
		t.Fatalf("a phone route was refused: %d", status)
	}
}

// The page is set in Inter, which this listener serves as a font the page
// may load.
func TestThePageGetsItsFont(t *testing.T) {
	x := newHarness(t)
	font, err := os.ReadFile(filepath.Join("..", "..", "web", "fonts", "inter-latin-wght-normal.woff2"))
	if err != nil {
		t.Fatal(err)
	}
	x.h.Static = fstest.MapFS{"fonts/inter-latin-wght-normal.woff2": {Data: font}}
	w := x.do(http.MethodGet, "/fonts/inter-latin-wght-normal.woff2", myPhone, nil, nil, "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "font/woff2" || w.Body.Len() < 10_000 {
		t.Fatalf("font: %d %q %d bytes", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "font-src 'self'") {
		t.Fatalf("the page may not load its font: %s", w.Header().Get("Content-Security-Policy"))
	}
	css, err := os.ReadFile(filepath.Join("..", "..", "web", "phone.css"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`url\("(/[^"]+)"\)`).FindAllStringSubmatch(string(css), -1) {
		if _, ok := assets[m[1]]; !ok {
			t.Errorf("phone.css loads %s, which the phone listener does not serve", m[1])
		}
	}
}

// The page's scripts import their modules from this listener, which serves
// only the listed assets; a module missing from the list breaks the page.
func TestThePageGetsEveryModuleItImports(t *testing.T) {
	served := map[string]bool{}
	for _, name := range assets {
		served[name] = true
	}
	imports := regexp.MustCompile(`(?m)^\s*(?:import|export)\b[^'"]*from\s+'\./([^']+)'`)
	for _, script := range []string{"phone.js", "account-cards.js", "phone-views.js", "load-card.js", "load-page.js", "fleet.js", "insights.js", "brand.js"} {
		if !served[script] {
			t.Fatalf("%s is not served", script)
		}
		source, err := os.ReadFile(filepath.Join("..", "..", "web", script))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range imports.FindAllStringSubmatch(string(source), -1) {
			if !served[m[1]] {
				t.Errorf("%s imports %s, which the phone listener does not serve", script, m[1])
			}
		}
	}
}

// An approved phone reads what the coding tools spent and how busy the
// computer is, only the fields its page draws, and only for the periods it
// offers.
func TestApprovedPhoneReadsUsageAndLoad(t *testing.T) {
	x := newHarness(t)
	session, csrf := x.pair(myPhone)
	jar := []*http.Cookie{session}

	w := x.do(http.MethodGet, "/api/tokens?days=30", myPhone, jar, nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total_cost_usd":12.5`) || !strings.Contains(w.Body.String(), `"name":"k12"`) ||
		!strings.Contains(w.Body.String(), `"provider":"claude"`) {
		t.Fatalf("usage: %d %s", w.Code, w.Body.String())
	}
	for _, field := range []string{"debug_paths", "sharing", "100.64", "time_zone", "scan_ms", "updated_ms", "secret"} {
		if strings.Contains(w.Body.String(), field) {
			t.Fatalf("usage passes on %q, which the page does not draw: %s", field, w.Body.String())
		}
	}
	if w := x.do(http.MethodGet, "/api/tokens?days=7", myPhone, jar, nil, ""); w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"scanning":true`) {
		t.Fatalf("a scan still running: %d %s", w.Code, w.Body.String())
	}
	for _, days := range []string{"2", "365", "30x", "-1"} {
		if w := x.do(http.MethodGet, "/api/tokens?days="+days, myPhone, jar, nil, ""); w.Code != http.StatusBadRequest {
			t.Errorf("days=%s: %d", days, w.Code)
		}
	}

	w = x.do(http.MethodGet, "/api/system/apps", myPhone, jar, nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"node"`) || strings.Contains(w.Body.String(), "pids") ||
		strings.Contains(w.Body.String(), "gpu_memory") {
		t.Fatalf("load: %d %s", w.Code, w.Body.String())
	}
	if w := x.do(http.MethodPost, "/api/tokens/refresh", myPhone, jar, http.Header{csrfHeader: {csrf}}, ""); w.Code != http.StatusOK {
		t.Fatalf("usage refresh: %d", w.Code)
	}
	if w := x.do(http.MethodPost, "/api/tokens/refresh", myPhone, jar, nil, ""); w.Code != http.StatusForbidden {
		t.Fatalf("usage refresh without CSRF: %d", w.Code)
	}
	for _, c := range x.calls {
		if c.remote != innerAddr {
			t.Fatalf("inner request from %q", c.remote)
		}
	}

	// Without a session, none of it.
	for _, path := range []string{"/api/tokens", "/api/system/apps"} {
		if w := x.do(http.MethodGet, path, myPhone, nil, nil, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without a session: %d", path, w.Code)
		}
	}
}

// The page carries the version that served it, and the session says the
// version serving now, so the page can offer to update itself.
func TestThePageKnowsItsVersion(t *testing.T) {
	x := newHarness(t)
	x.h.Static = fstest.MapFS{"phone.html": {Data: []byte(`<head><meta name="switcher-version" content=""></head>`)}}
	w := x.do(http.MethodGet, "/", myPhone, nil, nil, "")
	if !strings.Contains(w.Body.String(), `<meta name="switcher-version" content="1.33.0">`) {
		t.Fatalf("page: %s", w.Body.String())
	}
	x.h.Version = func() string { return `1"><script>` }
	w = x.do(http.MethodGet, "/", myPhone, nil, nil, "")
	if strings.Contains(w.Body.String(), "<script>") {
		t.Fatalf("version not escaped: %s", w.Body.String())
	}
	x.h.Version = func() string { return "1.33.0" }
	if got := decode(t, x.do(http.MethodGet, "/api/session", myPhone, nil, nil, ""))["version"]; got != "1.33.0" {
		t.Fatalf("session version %v", got)
	}
}

// The phone shows every computer's load and what is using one of them, and
// the Limits tab's forecast, with only the fields its page draws.
func TestApprovedPhoneReadsEveryComputerAndTheForecast(t *testing.T) {
	x := newHarness(t)
	session, csrf := x.pair(myPhone)
	jar := []*http.Cookie{session}

	w := x.do(http.MethodGet, "/api/system/fleet", myPhone, jar, nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"machine":"MacBook Air"`) || !strings.Contains(w.Body.String(), `"reason":"offline"`) {
		t.Fatalf("fleet: %d %s", w.Code, w.Body.String())
	}
	for _, field := range []string{"addr", "100.64", "SECRET", "layout"} {
		if strings.Contains(w.Body.String(), field) {
			t.Fatalf("fleet passes on %q: %s", field, w.Body.String())
		}
	}
	w = x.do(http.MethodGet, "/api/system/fleet/apps?id=a1b2c3d4e5f6", myPhone, jar, nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"Chrome"`) || strings.Contains(w.Body.String(), "pids") || strings.Contains(w.Body.String(), "asked") {
		t.Fatalf("apps: %d %s", w.Code, w.Body.String())
	}
	for _, id := range []string{"../state", "A1B2", "x y", strings.Repeat("a", 65)} {
		if w := x.do(http.MethodGet, "/api/system/fleet/apps?id="+url.QueryEscape(id), myPhone, jar, nil, ""); w.Code != http.StatusBadRequest {
			t.Errorf("computer %q: %d", id, w.Code)
		}
	}

	w = x.do(http.MethodGet, "/api/insights/limits?days=30", myPhone, jar, nil, "")
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `"remaining":120`) || !strings.Contains(body, `"empty_in":7200`) || !strings.Contains(body, `"to_name":"b@example.com"`) {
		t.Fatalf("limits: %d %s", w.Code, body)
	}
	for _, field := range []string{`"recorded"`, `"series"`, `"q"`, `"to":"codex-b"`} {
		if strings.Contains(body, field) {
			t.Fatalf("limits passes on %s: %s", field, body)
		}
	}
	if last := x.calls[len(x.calls)-1]; last.path != "/api/insights/limits" {
		t.Fatalf("asked %s", last.path)
	}
	for _, q := range []string{"days=2", "days=7&burn=5", "days=365"} {
		if w := x.do(http.MethodGet, "/api/insights/limits?"+q, myPhone, jar, nil, ""); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, w.Code)
		}
	}

	// A usage limit: the share an account keeps, and nothing else.
	before := len(x.calls)
	w = x.do(http.MethodPost, "/api/accounts/codex-a/limit", myPhone, jar, http.Header{csrfHeader: {csrf}}, `{"usage_limit":20,"end_date":"2030-01-01","inactive":true}`)
	if w.Code != http.StatusOK || len(x.calls) != before+1 {
		t.Fatalf("limit: %d %s", w.Code, w.Body.String())
	}
	if c := x.calls[before]; c.method != http.MethodPatch || c.path != "/api/accounts/codex-a" || c.body != `{"usage_limit":20}` {
		t.Fatalf("limit sent %s %s %s", c.method, c.path, c.body)
	}
	for _, bad := range []string{`{"usage_limit":96}`, `{"usage_limit":-1}`, `{}`, `{"usage_limit":"10"}`} {
		if w := x.do(http.MethodPost, "/api/accounts/codex-a/limit", myPhone, jar, http.Header{csrfHeader: {csrf}}, bad); w.Code != http.StatusBadRequest {
			t.Errorf("limit %s: %d", bad, w.Code)
		}
	}
	if w := x.do(http.MethodPost, "/api/accounts/codex-a/limit", myPhone, jar, nil, `{"usage_limit":20}`); w.Code != http.StatusForbidden {
		t.Fatalf("limit without CSRF: %d", w.Code)
	}
	for _, path := range []string{"/api/system/fleet", "/api/insights/limits"} {
		if w := x.do(http.MethodGet, path, myPhone, nil, nil, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without a session: %d", path, w.Code)
		}
	}
}
