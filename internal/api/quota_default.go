package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/jenderal/jenderalrouter/internal/store"
	"github.com/jenderal/jenderalrouter/internal/usage"
)

// Kuota default: satu pengaturan yang langsung berlaku untuk semua member &
// viewer (lama maupun baru). Kuota khusus per user tetap diutamakan.

// handleGetDefaultQuota GET /api/admin/quota-default.
func (a *App) handleGetDefaultQuota(w http.ResponseWriter, r *http.Request) {
	var users int64
	_ = a.st.DB.QueryRow(`SELECT COUNT(DISTINCT scope_id) FROM quotas WHERE scope = 'user' AND source = 'default'`).Scan(&users)
	var custom int64
	_ = a.st.DB.QueryRow(`SELECT COUNT(DISTINCT q.scope_id) FROM quotas q JOIN users u ON u.id = q.scope_id
		WHERE q.scope = 'user' AND q.source = 'custom' AND u.role IN ('member','viewer')`).Scan(&custom)
	writeJSON(w, 200, map[string]any{"default": a.st.GetDefaultQuota(), "users_default": users, "users_custom": custom,
		"unsoed_5h_requests": a.st.Unsoed5hRequests(), "cloud_rules_all_users": a.st.CloudRulesAllUsers()})
}

// handlePutDefaultQuota PUT /api/admin/quota-default — {"5h":{...},
// month:{...}, unsoed_5h_requests?: n} (batas request 5 jam akun Unsoed).
func (a *App) handlePutDefaultQuota(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodeBody(w, r, &raw); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	unsoed := int64(-1)
	if v, ok := raw["unsoed_5h_requests"]; ok {
		if json.Unmarshal(v, &unsoed) != nil || unsoed < 0 {
			writeJSON(w, 400, map[string]string{"error": "unsoed_5h_requests tidak sah"})
			return
		}
		delete(raw, "unsoed_5h_requests")
	}
	// cloud_rules_all_users: semua akun non-admin hanya memakai model Cloud
	// lewat pass (seperti JenderalCode Cloud AI)
	var cloudRules *bool
	if v, ok := raw["cloud_rules_all_users"]; ok {
		var b bool
		if json.Unmarshal(v, &b) != nil {
			writeJSON(w, 400, map[string]string{"error": "cloud_rules_all_users tidak sah"})
			return
		}
		cloudRules = &b
		delete(raw, "cloud_rules_all_users")
	}
	req := store.DefaultQuota{}
	for p, v := range raw {
		var l store.QuotaLimits
		if json.Unmarshal(v, &l) != nil {
			writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
			return
		}
		req[p] = l
	}
	for p, l := range req {
		if p != store.Period5h && p != "month" {
			writeJSON(w, 400, map[string]string{"error": "periode harus 5h atau month"})
			return
		}
		if l.TokenLimit < 0 || l.RequestLimit < 0 || l.CostLimitUSD < 0 {
			writeJSON(w, 400, map[string]string{"error": "batas tidak boleh negatif"})
			return
		}
	}
	before := a.st.GetDefaultQuota()
	if unsoed >= 0 {
		if err := a.st.SetUnsoed5hRequests(unsoed); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	if cloudRules != nil {
		if err := a.st.SetCloudRulesAllUsers(*cloudRules); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	n, err := a.st.SetDefaultQuota(req)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	usage.ScheduleMissingResets(a.st, a.cfg.TZ, time.Now()) // baris baru langsung terjadwal
	a.audit(r, "quota.default", "quota-default", before, a.st.GetDefaultQuota())
	writeJSON(w, 200, map[string]any{"default": a.st.GetDefaultQuota(), "users_default": n,
		"unsoed_5h_requests": a.st.Unsoed5hRequests(), "cloud_rules_all_users": a.st.CloudRulesAllUsers()})
}

// handleGetUserQuota GET /api/admin/users/{id}/quota — kuota user (dengan sumber).
func (a *App) handleGetUserQuota(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, ok := a.manageable(w, r, id); !ok {
		return
	}
	qs, err := a.st.ListQuotasByScope("user", id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if qs == nil {
		qs = []*store.Quota{}
	}
	writeJSON(w, 200, map[string]any{"quotas": qs, "default": a.st.GetDefaultQuota()})
}

// handleUseDefaultQuota DELETE /api/admin/users/{id}/quota?period=5h|month —
// hapus kuota khusus periode itu; user kembali memakai kuota default.
func (a *App) handleUseDefaultQuota(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	u, ok := a.manageable(w, r, id)
	if !ok {
		return
	}
	period := r.URL.Query().Get("period")
	if period != store.Period5h && period != "month" {
		writeJSON(w, 400, map[string]string{"error": "period harus 5h atau month"})
		return
	}
	if err := a.st.UseDefaultQuota(id, u.Role, period); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	usage.ScheduleMissingResets(a.st, a.cfg.TZ, time.Now())
	a.audit(r, "quota.use_default", "users/"+fmtInt(id), nil, map[string]string{"period": period})
	writeJSON(w, 200, map[string]string{"ok": "true"})
}
