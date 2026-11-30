package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"switcher/internal/config"
)

const (
	remoteLoginTimeout = 30 * time.Second
	remotePollTimeout  = 10 * time.Second
)

type browserLoginSpec struct {
	host         string
	path         string
	callbackPort int
	callbackPath string
}

// browserLoginSpecs binds each browser-OAuth provider to its exact authorize
// endpoint and registered loopback redirect URI, so a compromised host cannot
// open an arbitrary site, a non-OAuth page (such as /logout), or redirect the
// client's browser to another local program.
var browserLoginSpecs = map[string]browserLoginSpec{
	"claude":      {host: "claude.ai", path: "/oauth/authorize", callbackPort: config.ClaudeCallbackPort, callbackPath: "/callback"},
	"codex":       {host: "auth.openai.com", path: "/oauth/authorize", callbackPort: config.CallbackPort, callbackPath: "/auth/callback"},
	"antigravity": {host: "accounts.google.com", path: "/o/oauth2/v2/auth", callbackPort: config.AntigravityCallbackPort, callbackPath: "/oauth-callback"},
	"gemini":      {host: "accounts.google.com", path: "/o/oauth2/v2/auth", callbackPort: config.GeminiCallbackPort, callbackPath: "/oauth2callback"},
}

type remoteLoginHandle struct {
	State           string `json:"state"`
	URL             string `json:"url,omitempty"`
	Kind            string `json:"kind"`
	VerificationURL string `json:"verification_url,omitempty"`
	UserCode        string `json:"user_code,omitempty"`
}

func validRemoteLoginURL(provider, raw string) bool {
	spec, ok := browserLoginSpecs[provider]
	if !ok || raw == "" || len(raw) > 4096 || plainLong(raw) != raw {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Port() != "" || u.Fragment != "" || u.RawPath != "" {
		return false
	}
	if strings.ToLower(u.Hostname()) != spec.host || u.Path != spec.path {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["redirect_uri"]) != 1 {
		return false
	}
	ru, err := url.Parse(q["redirect_uri"][0])
	if err != nil || ru.Scheme != "http" || ru.User != nil || ru.Opaque != "" || ru.RawPath != "" || ru.RawQuery != "" || ru.Fragment != "" {
		return false
	}
	rh := strings.ToLower(ru.Hostname())
	if rh != "localhost" && rh != "127.0.0.1" && rh != "::1" {
		return false
	}
	port, err := strconv.Atoi(ru.Port())
	if err != nil || port != spec.callbackPort || ru.Path != spec.callbackPath {
		return false
	}
	return true
}

func validRemoteVerificationURL(provider, raw string) bool {
	if raw == "" || len(raw) > 2048 || plainLong(raw) != raw {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Port() != "" || u.Fragment != "" || u.RawPath != "" || strings.Contains(u.Path, "..") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch provider {
	case "copilot":
		clean := path.Clean(u.Path)
		return host == "github.com" && (clean == "/login/device" || strings.HasPrefix(clean, "/login/device/"))
	case "grok":
		if host == "x.ai" {
			return true
		}
		if !strings.HasSuffix(host, ".x.ai") || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
			return false
		}
		for _, r := range host {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// sanitizeHostAccount keeps only valid host account fields and strips
// host-local flags that do not apply on a client.
func sanitizeHostAccount(account map[string]any) bool {
	if !validID(account["id"]) || !validID(account["provider"]) {
		return false
	}
	delete(account, "native_switch_available")
	delete(account, "native_active")
	delete(account, "app_login_available")
	delete(account, "app_login_active")
	sanitizeLimit(account)
	sanitizeEnding(account)
	return true
}

func readRemoteError(r io.Reader) string {
	var body struct {
		Error string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(r, 8<<10)).Decode(&body) == nil {
		return plainLong(strings.TrimSpace(body.Error))
	}
	return ""
}

func (c *Client) writeRemoteError(w http.ResponseWriter, resp *http.Response, fallback string) {
	msg := readRemoteError(resp.Body)
	if resp.StatusCode == http.StatusNotFound && msg == "not available to paired devices" {
		writeError(w, http.StatusConflict, "update "+c.Status().HostName+" first to add accounts from this computer")
		return
	}
	if msg == "" {
		msg = fallback
	}
	status := resp.StatusCode
	if status < 400 || status >= 600 {
		status = http.StatusBadGateway
	}
	writeError(w, status, msg)
}

func (c *Client) serveLoginStart(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "expected application/json body")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(raw) > 64<<10 {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	var startReq struct {
		Provider  string `json:"provider"`
		ReloginOf string `json:"relogin_of,omitempty"`
	}
	if err := json.Unmarshal(raw, &startReq); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	encoded, err := json.Marshal(startReq)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), remoteLoginTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://switcher-host/api/login", bytes.NewReader(encoded))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.send(req, true)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the Switcher host "+c.Status().HostName+" is unreachable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.writeRemoteError(w, resp, "could not start login on "+c.Status().HostName)
		return
	}
	var h remoteLoginHandle
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<10)).Decode(&h); err != nil || !validLoginState(h.State) {
		writeError(w, http.StatusBadGateway, "the Switcher host sent an invalid sign-in response")
		return
	}
	out := remoteLoginHandle{State: h.State, Kind: h.Kind}
	switch h.Kind {
	case "browser":
		if !validRemoteLoginURL(startReq.Provider, h.URL) {
			c.discardLogin(r.Context(), h.State)
			writeError(w, http.StatusBadGateway, "the Switcher host sent an unexpected sign-in address")
			return
		}
		if c.CallbackReady != nil {
			if err := c.CallbackReady(h.URL); err != nil {
				c.discardLogin(r.Context(), h.State)
				writeError(w, http.StatusConflict, err.Error())
				return
			}
		}
		out.URL = h.URL
	case "device":
		code := plainText(h.UserCode)
		if !validRemoteVerificationURL(startReq.Provider, h.VerificationURL) || code == "" {
			c.discardLogin(r.Context(), h.State)
			writeError(w, http.StatusBadGateway, "the Switcher host sent an unexpected verification address")
			return
		}
		out.VerificationURL = h.VerificationURL
		out.UserCode = code
	default:
		c.discardLogin(r.Context(), h.State)
		writeError(w, http.StatusBadGateway, "the Switcher host sent an unknown sign-in type")
		return
	}
	writeJSONResponse(w, http.StatusOK, out)
}

func (c *Client) serveLoginPoll(w http.ResponseWriter, r *http.Request, state string) {
	if !validLoginState(state) {
		writeError(w, http.StatusBadRequest, "invalid login state")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), remotePollTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/api/login/"+url.PathEscape(state), nil)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	resp, err := c.send(req, true)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the Switcher host "+c.Status().HostName+" is unreachable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.writeRemoteError(w, resp, "could not check login status on "+c.Status().HostName)
		return
	}
	var payload map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); err != nil {
		writeError(w, http.StatusBadGateway, "the Switcher host sent an invalid login status")
		return
	}
	plainStrings(payload, 0)
	status, _ := payload["status"].(string)
	switch status {
	case "pending", "finished":
		writeJSONResponse(w, http.StatusOK, map[string]any{"status": status})
	case "failed":
		msg, _ := payload["error"].(string)
		if msg == "" {
			msg = "login did not complete"
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"status": "failed", "error": msg})
	case "done":
		account, ok := payload["account"].(map[string]any)
		if !ok || !sanitizeHostAccount(account) {
			writeError(w, http.StatusBadGateway, "the Switcher host sent an invalid account")
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"status": "done", "account": account})
	default:
		writeError(w, http.StatusBadGateway, "the Switcher host sent an invalid login status")
	}
}

func (c *Client) serveAddKey(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "expected application/json body")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(raw) > 64<<10 {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), remoteLoginTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://switcher-host/api/accounts", bytes.NewReader(raw))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.send(req, true)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the Switcher host "+c.Status().HostName+" is unreachable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.writeRemoteError(w, resp, "could not add account on "+c.Status().HostName)
		return
	}
	var payload map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); err != nil {
		writeError(w, http.StatusBadGateway, "the Switcher host sent an invalid answer")
		return
	}
	plainStrings(payload, 0)
	account, ok := payload["account"].(map[string]any)
	if !ok || !sanitizeHostAccount(account) {
		writeError(w, http.StatusBadGateway, "the Switcher host sent an invalid account")
		return
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{"status": "ok", "account": account})
}

// CompleteLogin forwards a browser OAuth callback received on this computer
// to the paired host that started the sign-in.
func (c *Client) CompleteLogin(ctx context.Context, provider, state, code string) (string, error) {
	if !c.Connected() {
		return "", errors.New("this Switcher is not using a host")
	}
	if len(state) > 512 || len(code) > 4096 {
		return "", errors.New("sign-in callback was too large")
	}
	body, err := json.Marshal(map[string]string{
		"provider": provider,
		"state":    state,
		"code":     code,
	})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, remoteLoginTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://switcher-host/remote/login/callback", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.send(req, true)
	if err != nil {
		return "", fmt.Errorf("the Switcher host %s is unreachable", c.Status().HostName)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("update %s first to sign in from this computer", c.Status().HostName)
	}
	var answer struct {
		OK    bool   `json:"ok"`
		State string `json:"state"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&answer); err != nil {
		return "", errors.New("the Switcher host sent an invalid sign-in answer")
	}
	answer.State = plainLong(answer.State)
	answer.Error = plainLong(strings.TrimSpace(answer.Error))
	if resp.StatusCode != http.StatusOK || !answer.OK {
		if answer.Error == "" {
			answer.Error = "login did not complete"
		}
		return answer.State, errors.New(answer.Error)
	}
	return answer.State, nil
}

// discardLogin tells the host to drop a login whose local callback port was
// unavailable on this computer, best-effort.
func (c *Client) discardLogin(ctx context.Context, state string) {
	if !validLoginState(state) {
		return
	}
	body, err := json.Marshal(map[string]string{"state": state})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://switcher-host/remote/login/discard", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := c.send(req, true); err == nil {
		resp.Body.Close()
	}
}
