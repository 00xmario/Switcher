package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"switcher/internal/provider"
	"switcher/internal/provider/antigravity"
	"switcher/internal/proxy"
	"switcher/internal/remote"
	"switcher/internal/settings"
)

func (a *API) registerAntigravityLocalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/antigravity/local", a.handleAntigravityLocalStatus)
	mux.HandleFunc("POST /api/antigravity/local/enable", a.changing(a.handleAntigravityLocalEnable))
	mux.HandleFunc("POST /api/antigravity/local/disable", a.changing(a.handleAntigravityLocalDisable))
	mux.HandleFunc("POST /api/antigravity/local/dismiss", a.changing(a.handleAntigravityLocalDismiss))
	mux.HandleFunc("POST /api/antigravity/local/mode", a.changing(a.handleAntigravityMode))
	mux.HandleFunc("POST /api/antigravity/local/sync", a.changing(a.handleAntigravityLocalSync))
}

func allowAntigravityLocal(w http.ResponseWriter, r *http.Request) bool {
	if _, paired := remote.PairedDevice(r); paired {
		return true
	}
	return loopbackOnly(w, r)
}

func allowAntigravityLocalQuiet(r *http.Request) bool {
	if _, paired := remote.PairedDevice(r); paired {
		return true
	}
	return isLoopbackRequest(r)
}

func (a *API) antigravityMode(preferences settings.Settings) string {
	return antigravity.NormalizeMode(preferences.AntigravityMode)
}

func (a *API) antigravityLocalStatus(ctx context.Context, preferences settings.Settings) antigravity.LocalStatus {
	mode := a.antigravityMode(preferences)
	if a.AntigravityLocal == nil {
		return antigravity.LocalStatus{
			Mode:           mode,
			Enabled:        preferences.AntigravityLocalEnabled,
			DismissedEmail: preferences.AntigravityLocalDismissed,
		}
	}
	return a.AntigravityLocal.Status(ctx, mode, preferences.AntigravityLocalEnabled, preferences.AntigravityLocalDismissed)
}

// localAntigravityAccountView synthesizes the read-only local Antigravity card
// when Safe local mode is active and enabled. Switcher never touches Google
// OAuth or calls Google's servers for this account.
func (a *API) localAntigravityAccountView(ctx context.Context, preferences settings.Settings) (accountView, bool) {
	if a.AntigravityLocal == nil || a.antigravityMode(preferences) != antigravity.ModeLocal || !preferences.AntigravityLocalEnabled {
		return accountView{}, false
	}
	snap, hasSnap := a.AntigravityLocal.ReadSnapshot()
	email := snap.Email
	if email == "" {
		email = a.AntigravityLocal.DetectEmail(ctx)
	}
	if email == "" {
		email = "Antigravity CLI (agy)"
	}
	v := accountView{
		ID:          antigravity.LocalAccountID,
		Provider:    "antigravity",
		Source:      "local_agy",
		Email:       email,
		Plan:        snap.Plan,
		Active:      true,
		LastRefresh: snap.UpdatedAt,
	}
	if hasSnap && len(snap.Windows) > 0 {
		v.Usage = &provider.Usage{
			Available: true,
			Windows:   antigravityWindows(snap.Windows),
			Plan:      snap.Plan,
		}
		cond := "usage_current"
		if snap.UpdatedAt > 0 && time.Since(time.Unix(snap.UpdatedAt, 0)) > 30*time.Minute {
			cond = "usage_stale"
		}
		v.Health = proxy.Health{
			Condition:        cond,
			LastChecked:      snap.UpdatedAt,
			LastUsageSuccess: snap.UpdatedAt,
		}
	} else {
		cond := "usage_unavailable"
		if a.AntigravityLocal.Syncing() {
			cond = "checking"
		}
		v.Health = proxy.Health{
			Condition: cond,
		}
	}
	return v, true
}

func (a *API) handleAntigravityLocalStatus(w http.ResponseWriter, r *http.Request) {
	if !allowAntigravityLocal(w, r) {
		return
	}
	prefs := a.preferenceSnapshot()
	status := a.antigravityLocalStatus(r.Context(), prefs)
	var oauthCount int
	if a.Store != nil {
		if list, err := a.Store.List(); err == nil {
			for _, acc := range list {
				if acc.Provider == "antigravity" {
					oauthCount++
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         status,
		"oauth_accounts": oauthCount,
	})
}

func (a *API) handleAntigravityLocalEnable(w http.ResponseWriter, r *http.Request) {
	if !allowAntigravityLocal(w, r) {
		return
	}
	if a.Settings == nil || a.AntigravityLocal == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "local Antigravity monitoring is unavailable"})
		return
	}
	existingCustom := false
	if err := a.AntigravityLocal.InstallHook(); err != nil {
		if errors.Is(err, antigravity.ErrExistingStatusLine) {
			existingCustom = true
		} else {
			log.Printf("antigravity local: install hook failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not configure agy statusLine settings"})
			return
		}
	}
	err := a.Settings.Update(func(st *settings.Settings) error {
		st.AntigravityMode = antigravity.ModeLocal
		st.AntigravityLocalEnabled = true
		st.AntigravityLocalDismissed = ""
		return nil
	})
	if err != nil {
		log.Printf("antigravity local: save settings failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save Antigravity settings"})
		return
	}
	a.AntigravityLocal.InvalidateDetection()
	a.AntigravityLocal.StartSyncAsync(func() {
		a.StateChanged()
	})
	status := a.antigravityLocalStatus(r.Context(), a.preferenceSnapshot())
	resp := map[string]any{"status": "ok", "antigravity_local": status}
	if existingCustom {
		resp["existing_statusline"] = true
		resp["message"] = "Local quota mode enabled — syncing now via agy. Your existing agy statusLine script was kept intact."
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *API) handleAntigravityLocalSync(w http.ResponseWriter, r *http.Request) {
	if !allowAntigravityLocal(w, r) {
		return
	}
	if a.Settings == nil || a.AntigravityLocal == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "local Antigravity monitoring is unavailable"})
		return
	}
	prefs := a.preferenceSnapshot()
	if a.antigravityMode(prefs) != antigravity.ModeLocal || !prefs.AntigravityLocalEnabled {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "enable Safe local Antigravity mode first"})
		return
	}
	updated, err := a.AntigravityLocal.SyncNow(r.Context())
	if err != nil {
		log.Printf("antigravity local: sync failed: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not sync quota from agy; check that agy is installed and signed in"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "ok",
		"updated":           updated,
		"antigravity_local": a.antigravityLocalStatus(r.Context(), a.preferenceSnapshot()),
	})
}

func (a *API) handleAntigravityLocalDisable(w http.ResponseWriter, r *http.Request) {
	if !allowAntigravityLocal(w, r) {
		return
	}
	if a.Settings == nil || a.AntigravityLocal == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "local Antigravity monitoring is unavailable"})
		return
	}
	a.AntigravityLocal.CancelSync()
	if err := a.AntigravityLocal.UninstallHook(); err != nil {
		log.Printf("antigravity local: uninstall hook failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not update agy statusLine settings"})
		return
	}
	err := a.Settings.Update(func(st *settings.Settings) error {
		st.AntigravityLocalEnabled = false
		return nil
	})
	if err != nil {
		log.Printf("antigravity local: save settings failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save Antigravity settings"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "ok",
		"antigravity_local": a.antigravityLocalStatus(r.Context(), a.preferenceSnapshot()),
	})
}

func (a *API) handleAntigravityLocalDismiss(w http.ResponseWriter, r *http.Request) {
	if !allowAntigravityLocal(w, r) {
		return
	}
	if a.Settings == nil || a.AntigravityLocal == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "local Antigravity monitoring is unavailable"})
		return
	}
	email := a.AntigravityLocal.DetectEmail(r.Context())
	if email == "" {
		email = "dismissed"
	}
	err := a.Settings.Update(func(st *settings.Settings) error {
		st.AntigravityLocalDismissed = email
		return nil
	})
	if err != nil {
		log.Printf("antigravity local: save dismiss failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save Antigravity settings"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "ok",
		"antigravity_local": a.antigravityLocalStatus(r.Context(), a.preferenceSnapshot()),
	})
}

func (a *API) handleAntigravityMode(w http.ResponseWriter, r *http.Request) {
	if !allowAntigravityLocal(w, r) {
		return
	}
	if a.Settings == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "settings unavailable"})
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, "expected application/json body", http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(body.Mode))
	if mode != antigravity.ModeLocal && mode != antigravity.ModeOAuth {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be 'local' or 'oauth'"})
		return
	}
	if err := a.Settings.Update(func(st *settings.Settings) error {
		st.AntigravityMode = mode
		return nil
	}); err != nil {
		log.Printf("antigravity local: save mode failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save Antigravity mode"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "ok",
		"antigravity_local": a.antigravityLocalStatus(r.Context(), a.preferenceSnapshot()),
	})
}

// antigravityWindows names Antigravity's windows as the cards show them,
// also those of a reading taken before the short names (antigravity.ShortLabel).
func antigravityWindows(windows []provider.UsageWindow) []provider.UsageWindow {
	out := make([]provider.UsageWindow, len(windows))
	for i, w := range windows {
		w.Label = antigravity.ShortLabel(w.Label)
		out[i] = w
	}
	return out
}
