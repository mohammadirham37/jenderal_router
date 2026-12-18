package api

import (
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/jenderal/jenderalrouter/internal/provider"
	"github.com/jenderal/jenderalrouter/internal/store"
	"github.com/jenderal/jenderalrouter/internal/translate"
	"github.com/jenderal/jenderalrouter/internal/usage"
)

// ---- Template provider (FR-1.1) ----

func (a *App) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"templates": store.ProviderTemplates})
}

// ---- Provider ----

func (a *App) handleListProviders(w http.ResponseWriter, r *http.Request) {
	providers, err := a.st.ListProviders()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	type pv struct {
		*store.Provider
		Credentials []store.PublicCredential `json:"credentials"`
		ModelCount  int                      `json:"model_count"`
	}
	out := []pv{}
	for _, p := range providers {
		creds, _ := a.st.ListCredentials(p.ID)
		pub := []store.PublicCredential{}
		for _, c := range creds {
			pub = append(pub, *c.Public())
		}
		models, _ := a.st.ListModels()
		count := 0
		for _, m := range models {
			if m.ProviderID == p.ID {
				count++
			}
		}
		out = append(out, pv{Provider: p, Credentials: pub, ModelCount: count})
	}
	writeJSON(w, 200, map[string]any{"providers": out})
}

func (a *App) handleCreateProvider(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Type     string                   `json:"type"`
		Name     string                   `json:"name"`
		Prefix   string                   `json:"prefix"`
		BaseURL  string                   `json:"base_url"`
		Settings store.CredentialSettings `json:"settings"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah: " + err.Error()})
		return
	}
	switch req.Type {
	case store.ProviderOpenAI, store.ProviderAnthropic, store.ProviderGemini,
		store.ProviderOpenAICompat, store.ProviderLlamaStash:
	default:
		writeJSON(w, 400, map[string]string{"error": "tipe provider tidak dikenal"})
		return
	}
	// SSRF guard untuk provider kustom (NFR-07)
	isLocal := req.Type == store.ProviderLlamaStash
	if err := provider.CheckBaseURL(req.BaseURL, isLocal, req.Settings.SSRFAllowPrivate); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	p, err := a.st.CreateProvider(req.Type, req.Name, req.Prefix, req.BaseURL, req.Settings, true)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "provider.create", "providers/"+fmtInt(p.ID), nil, p)
	writeJSON(w, 201, map[string]any{"provider": p})
}

func (a *App) handleSeedProvider(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Prefix   string `json:"prefix"`
		APIKey   string `json:"api_key"`
		Strategy string `json:"strategy"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	tpl := store.FindTemplate(req.Prefix)
	if tpl == nil {
		writeJSON(w, 404, map[string]string{"error": "template tidak ditemukan"})
		return
	}
	// idempoten: bila provider dengan prefix sudah ada, hanya tambah credential
	if existing, err := a.st.GetProviderByPrefix(req.Prefix); err == nil {
		if req.APIKey != "" {
			if _, err := a.st.AddCredential(existing.ID, "kunci", req.APIKey, 1); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
		}
		writeJSON(w, 200, map[string]any{"provider": existing, "seeded": false})
		return
	}
	p, err := a.st.SeedProvidersFromTemplate(tpl)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if req.APIKey != "" {
		if _, err := a.st.AddCredential(p.ID, "kunci", req.APIKey, 1); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	a.audit(r, "provider.seed", "providers/"+fmtInt(p.ID), nil, map[string]string{"template": req.Prefix})
	writeJSON(w, 201, map[string]any{"provider": p, "seeded": true})
}

func (a *App) handleUpdateProvider(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name     *string                   `json:"name"`
		BaseURL  *string                   `json:"base_url"`
		Settings *store.CredentialSettings `json:"settings"`
		Enabled  *bool                     `json:"enabled"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	if req.BaseURL != nil {
		p, err := a.st.GetProvider(id)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "provider tidak ada"})
			return
		}
		allow := false
		if req.Settings != nil {
			allow = req.Settings.SSRFAllowPrivate
		}
		if err := provider.CheckBaseURL(*req.BaseURL, p.Type == store.ProviderLlamaStash, allow); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := a.st.UpdateProviderFields(id, req.Name, req.BaseURL, req.Settings, req.Enabled); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	p, _ := a.st.GetProvider(id)
	a.audit(r, "provider.update", "providers/"+fmtInt(id), nil, p)
	writeJSON(w, 200, map[string]any{"provider": p})
}

func (a *App) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.st.DeleteProvider(id); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "provider.delete", "providers/"+fmtInt(id), nil, nil)
	writeJSON(w, 200, map[string]string{"ok": "true"})
}

// handleTestProvider mengirim request kecil dan melaporkan latensi (FR-1.5).
func (a *App) handleTestProvider(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := a.st.GetProvider(id)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "provider tidak ada"})
		return
	}
	creds, err := a.st.ListCredentials(id)
	if err != nil || len(creds) == 0 {
		writeJSON(w, 400, map[string]string{"error": "provider belum punya credential"})
		return
	}
	secret, err := a.st.DecryptSecret(creds[0].SecretEnc)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "dekripsi secret gagal"})
		return
	}
	temp := 0.0
	mt := 8
	req := &translate.ChatRequest{
		Model:       a.pickTestModel(p, creds),
		Messages:    []translate.Message{{Role: translate.RoleUser, Content: []translate.Part{{Type: translate.PartText, Text: "ping"}}}},
		MaxTokens:   &mt,
		Temperature: &temp,
	}
	format := formatForProviderType(p.Type)
	if format == translate.FormatAnthropic && req.MaxTokens == nil {
		m := 8
		req.MaxTokens = &m
	}
	client := provider.NewClient()
	start := time.Now()
	ctx, cancel := contextWithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	resp, err := client.Complete(ctx, provider.UpstreamReq{
		Format: format, BaseURL: p.BaseURL, APIKey: secret, Internal: req,
		Timeout: 30 * time.Second,
	})
	latency := time.Since(start).Milliseconds()
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "latency_ms": latency, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "latency_ms": latency, "model": resp.Model,
		"sample": truncate(resp.Content, 80)})
}

// providerModelNames daftar nama upstream milik provider.
func (a *App) providerModelNames(providerID int64) []string {
	models, err := a.st.ListModels()
	if err != nil {
		return nil
	}
	var names []string
	for _, m := range models {
		if m.ProviderID == providerID {
			names = append(names, m.UpstreamName)
		}
	}
	return names
}

// pickTestModel memilih nama upstream pertama milik provider.
func (a *App) pickTestModel(p *store.Provider, creds []*store.Credential) string {
	models := a.providerModelNames(p.ID)
	if len(models) > 0 {
		return models[0]
	}
	// fallback generik per tipe
	switch p.Type {
	case store.ProviderAnthropic:
		return "claude-haiku-4-5"
	case store.ProviderGemini:
		return "gemini-2.5-flash-lite"
	default:
		return "gpt-4.1-mini"
	}
}

// handleSyncModels menyinkronkan daftar model dari provider (FR-1.6).
// syncProviderModels tarik daftar model upstream ke sink DB gateway;
// dipakai handler sinkron dan job unduhan model LlamaStash (otomatis).
func (a *App) syncProviderModels(p *store.Provider) ([]string, error) {
	creds, _ := a.st.ListCredentials(p.ID)
	var key string
	if len(creds) > 0 {
		key, _ = a.st.DecryptSecret(creds[0].SecretEnc)
	}
	names, _, err := a.fetchUpstreamModels(p, key)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		_ = a.st.UpsertModelSinkron(p.ID, n, 0)
	}
	return names, nil
}

func (a *App) handleSyncModels(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := a.st.GetProvider(id)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "provider tidak ada"})
		return
	}
	names, err := a.syncProviderModels(p)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	a.audit(r, "provider.sync_models", "providers/"+fmtInt(p.ID), nil, map[string]int{"found": len(names)})
	writeJSON(w, 200, map[string]any{"ok": true, "models": names, "count": len(names)})
}

// fetchUpstreamModels mengambil daftar model upstream per format; LlamaStash
// juga mencoba CLI `llamastash list --json` (FR-6.2).
func (a *App) fetchUpstreamModels(p *store.Provider, key string) ([]string, string, error) {
	client := provider.NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	base := strings.TrimRight(p.BaseURL, "/")
	var url string
	switch p.Type {
	case store.ProviderAnthropic:
		url = base + "/v1/models"
	case store.ProviderGemini:
		url = base + "/models" // key lewat header, bukan query (tak bocor di pesan error)
	default:
		url = base + "/models"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "http", err
	}
	switch p.Type {
	case store.ProviderAnthropic:
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	case store.ProviderGemini:
		if key != "" {
			req.Header.Set("x-goog-api-key", key)
		}
	default:
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	resp, err := client.HTTP.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			names := parseModelList(p.Type, data)
			if len(names) > 0 {
				return names, "http", nil
			}
		}
	}
	// fallback CLI untuk LlamaStash
	if p.Type == store.ProviderLlamaStash {
		if names, err := llamastashCLIModels(); err == nil && len(names) > 0 {
			return names, "cli", nil
		}
	}
	if err != nil {
		return nil, "http", err
	}
	return nil, "http", fmt.Errorf("provider tidak mengembalikan daftar model")
}

// parseModelList menormalkan berbagai bentuk respons GET /models.
func parseModelList(ptype string, data []byte) []string {
	var openaiShape struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := jsonUnmarshalBytes(data, &openaiShape); err == nil && len(openaiShape.Data) > 0 {
		var out []string
		for _, m := range openaiShape.Data {
			if m.ID != "" {
				out = append(out, m.ID)
			}
		}
		return out
	}
	var idsShape struct {
		Data []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := jsonUnmarshalBytes(data, &idsShape); err == nil && len(idsShape.Data) > 0 {
		var out []string
		for _, m := range idsShape.Data {
			n := strings.TrimPrefix(m.Name, "models/")
			if n != "" {
				out = append(out, n)
			}
		}
		return out
	}
	return nil
}

// llamastashCLIModels memanggil `llamastash list --json` bila binary ada.
func llamastashCLIModels() ([]string, error) {
	rows, err := llamastashCLIModelRows()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Name != "" {
			names = append(names, row.Name)
		}
	}
	return names, nil
}

// ---- Credential ----

// handleCredentialSuggest GET /api/admin/providers/{id}/credentials/suggest —
// usul nilai API key untuk modal "Tambah API key": LlamaStash → bearer key
// daemon via CLI `llamastash api-key`; daemon keyless (loopback) → nilai
// acak yang diabaikan proxy. Provider vendor lain menolak — key-nya harus
// diterbitkan vendor.
func (a *App) handleCredentialSuggest(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := a.st.GetProvider(id)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "provider tidak ditemukan"})
		return
	}
	if p.Type != store.ProviderLlamaStash {
		writeJSON(w, 400, map[string]string{"error": "key provider ini diterbitkan vendor-nya — tempel manual dari dashboard vendor"})
		return
	}
	bin := findLlamastashBin()
	if bin == "" {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "binary llamastash tidak ditemukan — isi key secara manual"})
		return
	}
	if key := llamastashAPIKey(bin); key != "" {
		writeJSON(w, 200, map[string]string{"api_key": key, "source": "cli"})
		return
	}
	writeJSON(w, 200, map[string]string{"api_key": generateLocalKey(), "source": "generated"})
}

// generateLocalKey nilai acak untuk daemon LlamaStash keyless — proxy lokal
// tidak memvalidasinya (stub keyless "llamastash" diabaikan).
func generateLocalKey() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("llama-%d", time.Now().UnixNano())
	}
	return "llama-" + hex.EncodeToString(b)
}

func (a *App) handleAddCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Label  string `json:"label"`
		APIKey string `json:"api_key"`
		Weight int    `json:"weight"`
	}
	if err := decodeBody(w, r, &req); err != nil || req.APIKey == "" {
		writeJSON(w, 400, map[string]string{"error": "api_key wajib"})
		return
	}
	c, err := a.st.AddCredential(id, req.Label, req.APIKey, req.Weight)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "credential.create", "credentials/"+fmtInt(c.ID), nil, c.Public())
	writeJSON(w, 201, map[string]any{"credential": c.Public()})
}

func (a *App) handleDeleteCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.st.DeleteCredential(id); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "credential.delete", "credentials/"+fmtInt(id), nil, nil)
	writeJSON(w, 200, map[string]string{"ok": "true"})
}

// ---- Model ----

func (a *App) handleListModels(w http.ResponseWriter, r *http.Request) {
	models, err := a.st.ListModels()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if models == nil {
		models = []*store.Model{}
	}
	writeJSON(w, 200, map[string]any{"models": models})
}

func (a *App) handleUpdateModel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Alias         *string         `json:"alias"`
		DisplayName   *string         `json:"display_name"`
		PriceInPer1M  *float64        `json:"price_in_per_1m"`
		PriceOutPer1M *float64        `json:"price_out_per_1m"`
		ContextWindow *int            `json:"context_window"`
		Capabilities  *store.ModelCap `json:"capabilities"`
		Enabled       *bool           `json:"enabled"`
		ChatEnabled   *bool           `json:"chat_enabled"`
		APIEnabled    *bool           `json:"api_enabled"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	if err := a.st.UpdateModelFields(id, req.Alias, req.DisplayName, req.PriceInPer1M, req.PriceOutPer1M,
		req.ContextWindow, req.Capabilities, req.Enabled, req.ChatEnabled, req.APIEnabled); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	m, _ := a.st.GetModel(id)
	a.audit(r, "model.update", "models/"+fmtInt(id), nil, m)
	writeJSON(w, 200, map[string]any{"model": m})
}

// ---- Combo ----

// handleBulkModelChannels PATCH /api/admin/models/bulk — centang/kosongkan
// kanal chat/api untuk banyak model sekaligus.
func (a *App) handleBulkModelChannels(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs         []int64 `json:"ids"`
		ChatEnabled *bool   `json:"chat_enabled"`
		APIEnabled  *bool   `json:"api_enabled"`
	}
	if err := decodeBody(w, r, &req); err != nil || len(req.IDs) == 0 || len(req.IDs) > 5000 ||
		(req.ChatEnabled == nil && req.APIEnabled == nil) {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah: perlu ids dan chat_enabled/api_enabled"})
		return
	}
	if err := a.st.SetModelChannels(req.IDs, req.ChatEnabled, req.APIEnabled); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "model.channels.bulk", "models", nil, req)
	writeJSON(w, 200, map[string]any{"ok": true, "count": len(req.IDs)})
}

func (a *App) handleListCombos(w http.ResponseWriter, r *http.Request) {
	combos, err := a.st.ListCombos()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if combos == nil {
		combos = []*store.Combo{}
	}
	writeJSON(w, 200, map[string]any{"combos": combos})
}

func (a *App) handleCreateCombo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string  `json:"name"`
		Description string  `json:"description"`
		ModelIDs    []int64 `json:"model_ids"`
	}
	if err := decodeBody(w, r, &req); err != nil || req.Name == "" || len(req.ModelIDs) == 0 {
		writeJSON(w, 400, map[string]string{"error": "name dan model_ids wajib"})
		return
	}
	c, err := a.st.CreateCombo(req.Name, req.Description, req.ModelIDs)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "combo.create", "combos/"+fmtInt(c.ID), nil, c)
	writeJSON(w, 201, map[string]any{"combo": c})
}

func (a *App) handleUpdateCombo(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		ModelIDs    []int64 `json:"model_ids"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	if err := a.st.UpdateCombo(id, req.Name, req.Description, req.ModelIDs); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c, _ := a.st.GetCombo(id)
	a.audit(r, "combo.update", "combos/"+fmtInt(id), nil, c)
	writeJSON(w, 200, map[string]any{"combo": c})
}

func (a *App) handleDeleteCombo(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.st.DeleteCombo(id); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "combo.delete", "combos/"+fmtInt(id), nil, nil)
	writeJSON(w, 200, map[string]string{"ok": "true"})
}

// ---- User & API key ----

func (a *App) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := a.st.ListUsers()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	sum := a.userSummaries()
	actor := authFrom(r).user
	out := []map[string]any{}
	for _, u := range users {
		row := map[string]any{"user": u.Public(), "can_manage": canManageUser(actor, u)}
		if us := sum[u.ID]; us != nil {
			row["summary"] = us
		} else {
			row["summary"] = &userSummary{}
		}
		out = append(out, row)
	}
	writeJSON(w, 200, map[string]any{"users": out})
}

// userSummary ringkasan per user untuk daftar User (tanpa N+1 request).
type userSummary struct {
	KeysActive  int     `json:"keys_active"`
	KeysTotal   int     `json:"keys_total"`
	LastActive  string  `json:"last_active,omitempty"`
	QuotaPct    float64 `json:"quota_pct"`              // pemakaian kuota tersempit (0 bila tanpa kuota)
	QuotaLabel  string  `json:"quota_label,omitempty"`  // mis. "token harian"
	QuotaSource string  `json:"quota_source,omitempty"` // default|custom|""
	LogContent  bool    `json:"log_content"`
	// Langganan berbayar JenderalCode Cloud: pass aktif selain free
	// (dibeli atau diberi admin) dan riwayat order yang lunas.
	PaidPlan   string `json:"paid_plan,omitempty"`
	PaidUntil  string `json:"paid_until,omitempty"`
	PaidOrders int    `json:"paid_orders"`
	PaidIDR    int64  `json:"paid_idr"`
	LastPaidAt string `json:"last_paid_at,omitempty"`
}

// userSummaries menghitung ringkasan semua user dalam beberapa query agregat.
func (a *App) userSummaries() map[int64]*userSummary {
	out := map[int64]*userSummary{}
	get := func(id int64) *userSummary {
		if out[id] == nil {
			out[id] = &userSummary{}
		}
		return out[id]
	}
	if rows, err := a.st.DB.Query(`SELECT user_id, COUNT(*), SUM(CASE WHEN revoked_at = '' THEN 1 ELSE 0 END) FROM api_keys GROUP BY user_id`); err == nil {
		for rows.Next() {
			var id int64
			var total, active int
			if rows.Scan(&id, &total, &active) == nil {
				s := get(id)
				s.KeysTotal, s.KeysActive = total, active
			}
		}
		rows.Close()
	}
	if rows, err := a.st.DB.Query(`SELECT user_id, MAX(ts) FROM request_logs WHERE user_id IS NOT NULL GROUP BY user_id`); err == nil {
		for rows.Next() {
			var id int64
			var ts string
			if rows.Scan(&id, &ts) == nil {
				get(id).LastActive = ts
			}
		}
		rows.Close()
	}
	if rows, err := a.st.DB.Query(`SELECT scope_id, period, source, token_limit, used_tokens, request_limit, used_requests,
		cost_limit_usd, used_cost FROM quotas WHERE scope = 'user'`); err == nil {
		for rows.Next() {
			var id int64
			var period, source string
			var tl, tu, rl, ru int64
			var cl, cu float64
			if rows.Scan(&id, &period, &source, &tl, &tu, &rl, &ru, &cl, &cu) != nil {
				continue
			}
			s := get(id)
			per := usage.PeriodLabel(period)
			if s.QuotaSource == "" || source == "custom" {
				s.QuotaSource = source
			}
			for _, m := range []struct {
				name      string
				used, lim float64
			}{{"token", float64(tu), float64(tl)}, {"request", float64(ru), float64(rl)}, {"biaya", cu, cl}} {
				if m.lim > 0 {
					if pct := min(100, m.used/m.lim*100); pct >= s.QuotaPct {
						s.QuotaPct, s.QuotaLabel = pct, m.name+" "+per
					}
				}
			}
		}
		rows.Close()
	}
	now := store.BillingTime(time.Now())
	if rows, err := a.st.DB.Query(`SELECT user_id, plan_name, plan_code, expires_at FROM passes
		WHERE plan_code NOT IN (?, ?) AND starts_at <= ? AND expires_at > ? ORDER BY expires_at`,
		store.FreePlanCode, store.FreeDailyPlanCode, now, now); err == nil {
		for rows.Next() {
			var id int64
			var name, code, exp string
			if rows.Scan(&id, &name, &code, &exp) == nil {
				s := get(id)
				if name == "" {
					name = code
				}
				// urut kedaluwarsa: yang terakhir berakhir paling lama
				s.PaidPlan, s.PaidUntil = name, exp
			}
		}
		rows.Close()
	}
	if rows, err := a.st.DB.Query(`SELECT user_id, COUNT(*), COALESCE(SUM(amount_idr), 0), MAX(paid_at) FROM orders
		WHERE status = 'paid' GROUP BY user_id`); err == nil {
		for rows.Next() {
			var id int64
			var n int
			var idr int64
			var last string
			if rows.Scan(&id, &n, &idr, &last) == nil {
				s := get(id)
				s.PaidOrders, s.PaidIDR, s.LastPaidAt = n, idr, last
			}
		}
		rows.Close()
	}
	if rows, err := a.st.DB.Query(`SELECT id FROM users WHERE log_content = 1`); err == nil {
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				get(id).LogContent = true
			}
		}
		rows.Close()
	}
	return out
}

// canManageUser RBAC: admin hanya boleh kelola non-admin (FR-4.1).
func canManageUser(actor *store.User, target *store.User) bool {
	if actor.Role == store.RoleSuperAdmin {
		return true
	}
	return target.Role == store.RoleMember || target.Role == store.RoleViewer
}

// manageable memuat user target dan memastikan aktor boleh mengelolanya
// (canManageUser). Menulis 404/403 dan mengembalikan false bila tidak.
func (a *App) manageable(w http.ResponseWriter, r *http.Request, userID int64) (*store.User, bool) {
	target, err := a.st.GetUser(userID)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "user tidak ada"})
		return nil, false
	}
	if !canManageUser(authFrom(r).user, target) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tidak boleh mengelola user ini"})
		return nil, false
	}
	return target, true
}

// manageableKey memuat API key dan memastikan aktor boleh mengelola pemiliknya.
func (a *App) manageableKey(w http.ResponseWriter, r *http.Request, keyID int64) (*store.APIKey, bool) {
	k, err := a.st.GetAPIKey(keyID)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "key tidak ada"})
		return nil, false
	}
	if _, ok := a.manageable(w, r, k.UserID); !ok {
		return nil, false
	}
	return k, true
}

// invalidateUserKeys membuang cache gate untuk semua key user agar
// penonaktifan/penghapusan user berlaku seketika (bukan setelah TTL cache).
func (a *App) invalidateUserKeys(userID int64) {
	keys, err := a.st.ListKeysByUser(userID)
	if err != nil {
		return
	}
	for _, k := range keys {
		a.gate.InvalidateKey(k.KeyHash)
	}
}

// lastSuperAdminGuard menolak perubahan yang menyisakan nol super_admin aktif.
func (a *App) lastSuperAdminGuard(w http.ResponseWriter, target *store.User) bool {
	if target.Role != store.RoleSuperAdmin || target.Status != "active" {
		return true
	}
	n, err := a.st.CountActiveSuperAdmins()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return false
	}
	if n <= 1 {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "tidak bisa menurunkan, menonaktifkan, atau menghapus super_admin aktif terakhir"})
		return false
	}
	return true
}

func (a *App) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	ai := authFrom(r)
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	if req.Role == "" {
		req.Role = store.RoleMember
	}
	// hanya super_admin boleh membuat admin
	if req.Role == store.RoleAdmin || req.Role == store.RoleSuperAdmin {
		if ai.user.Role != store.RoleSuperAdmin {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "hanya super_admin boleh membuat admin"})
			return
		}
	}
	if err := cryptoStrength(req.Password); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	u, err := a.st.CreateUser(strings.TrimSpace(strings.ToLower(req.Email)), req.Password, req.Role)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "user.create", "users/"+fmtInt(u.ID), nil, u.Public())
	writeJSON(w, 201, map[string]any{"user": u.Public()})
}

func (a *App) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	ai := authFrom(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	target, err := a.st.GetUser(id)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "user tidak ada"})
		return
	}
	if !canManageUser(ai.user, target) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tidak boleh mengelola user ini"})
		return
	}
	var req struct {
		Email          *string `json:"email"`
		Role           *string `json:"role"`
		Status         *string `json:"status"`
		Password       *string `json:"password"`
		DefaultComboID *int64  `json:"default_combo_id"`
		Billing        *string `json:"billing"` // "standard" | "prepaid" (JenderalCode Cloud)
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	if req.Billing != nil && !store.ValidBilling(*req.Billing) {
		writeJSON(w, 400, map[string]string{"error": "billing harus standard atau prepaid"})
		return
	}
	if req.Role != nil && (*req.Role == store.RoleAdmin || *req.Role == store.RoleSuperAdmin) {
		if ai.user.Role != store.RoleSuperAdmin {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "hanya super_admin boleh mengangkat admin"})
			return
		}
	}
	if req.Password != nil {
		if err := cryptoStrength(*req.Password); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	demote := req.Role != nil && *req.Role != target.Role
	disable := req.Status != nil && *req.Status != "active"
	if (demote || disable) && !a.lastSuperAdminGuard(w, target) {
		return
	}
	if err := a.st.UpdateUserFields(id, req.Email, req.Role, req.Status, req.Password, req.DefaultComboID); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if req.Billing != nil {
		if err := a.st.SetUserBilling(id, *req.Billing); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.Password != nil {
		// cabut sesi lain user ini; sesi aktor sendiri dipertahankan
		except := ""
		if id == ai.user.ID {
			if c, err := r.Cookie(sessionCookie); err == nil {
				except = c.Value
			}
		}
		_ = a.st.DeleteUserSessions(id, except)
	}
	if req.Status != nil || req.Role != nil || req.Billing != nil {
		a.invalidateUserKeys(id)
	}
	u, _ := a.st.GetUser(id)
	a.audit(r, "user.update", "users/"+fmtInt(id), nil, u.Public())
	writeJSON(w, 200, map[string]any{"user": u.Public()})
}

func (a *App) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	ai := authFrom(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if id == ai.user.ID {
		writeJSON(w, 400, map[string]string{"error": "tidak bisa menghapus diri sendiri"})
		return
	}
	target, err := a.st.GetUser(id)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "user tidak ada"})
		return
	}
	if !a.lastSuperAdminGuard(w, target) {
		return
	}
	a.invalidateUserKeys(id)
	if err := a.st.DeleteUser(id); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "user.delete", "users/"+fmtInt(id), nil, nil)
	writeJSON(w, 200, map[string]string{"ok": "true"})
}

// handleUsersUsage agregat pemakaian AI per user untuk halaman User & Peran.
func (a *App) handleUsersUsage(w http.ResponseWriter, r *http.Request) {
	days := 7
	if d, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && d > 0 && d <= 90 {
		days = d
	}
	now := time.Now()
	res, err := usage.GetAnalytics(a.st, now.AddDate(0, 0, -days), now)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if res.PerUser == nil {
		res.PerUser = []usage.UserUsage{}
	}
	writeJSON(w, 200, map[string]any{"days": days, "per_user": res.PerUser})
}

// handleUserUsageDetail rincian pemakaian satu user (halaman detail user):
// agregat per hari/model/key, kuota, daftar key, dan log terbaru.
func (a *App) handleUserUsageDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	u, ok := a.manageable(w, r, id)
	if !ok {
		return
	}
	days := 30
	if d, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && d > 0 && d <= 365 {
		days = d
	}
	now := time.Now()
	from := now.AddDate(0, 0, -days)
	detail, err := usage.GetUserDetail(a.st, id, from, now.Add(time.Minute))
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	quotas, err := a.st.ListQuotasByScope("user", id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if quotas == nil {
		quotas = []*store.Quota{}
	}
	keys, err := a.st.ListKeysByUser(id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if keys == nil {
		keys = []*store.APIKey{}
	}
	logs, err := a.queryLogs(from.UTC().Format(time.RFC3339), now.Add(time.Minute).UTC().Format(time.RFC3339),
		fmtInt(id), "", "", 50)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	logContent, _ := a.st.UserLogContent(id)
	writeJSON(w, 200, map[string]any{
		"user": u.Public(), "days": days, "usage": detail,
		"quotas": quotas, "keys": keys, "recent_logs": logs,
		// jatah per 5 jam (akun prabayar / Unsoed), null untuk akun lain
		"cloud": a.meCloudView(u, time.Now()),
		"log_content": logContent, "log_content_global": a.contentLogGlobal(),
	})
}

func (a *App) handleListKeys(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, ok := a.manageable(w, r, id); !ok {
		return
	}
	keys, err := a.st.ListKeysByUser(id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if keys == nil {
		keys = []*store.APIKey{}
	}
	writeJSON(w, 200, map[string]any{"keys": keys})
}

// handleCreateKey membuat API key; plaintext hanya dikali ini (FR-4.2).
func (a *App) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, ok := a.manageable(w, r, id); !ok {
		return
	}
	var req struct {
		Name          string `json:"name"`
		AllowedModels string `json:"allowed_models"` // '*' atau daftar dipisah koma
		IPAllowlist   string `json:"ip_allowlist"`
		RPM           int    `json:"rpm"`
		TPM           int    `json:"tpm"`
		ExpiresAt     string `json:"expires_at"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	if req.AllowedModels == "" {
		req.AllowedModels = "*"
	}
	plain, hash, err := newAPIKey()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	// salinan terenkripsi — agar admin bisa menyalin ulang dari dashboard
	enc, encErr := a.st.EncryptSecret(plain)
	if encErr != nil {
		enc = "" // key tetap dibuat, hanya tidak bisa disalin ulang
	}
	k, err := a.st.CreateAPIKey(id, req.Name, plain, hash, enc, req.AllowedModels, req.IPAllowlist, req.RPM, req.TPM, req.ExpiresAt)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.gate.InvalidateKey(hash)
	a.audit(r, "key.create", "keys/"+fmtInt(k.ID), nil, map[string]string{"prefix": k.Prefix})
	writeJSON(w, 201, map[string]any{"key": k, "plaintext": plain})
}

// handleRevealKey membuka salinan terenkripsi key (tombol Salin di dashboard).
// Key lama tanpa salinan → 409 (buat ulang key).
func (a *App) handleRevealKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, ok := a.manageableKey(w, r, id); !ok {
		return
	}
	plain, err := a.st.GetKeySecret(id)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "salinan key tidak tersedia — buat ulang API key untuk bisa disalin"})
		return
	}
	a.audit(r, "key.reveal", "keys/"+fmtInt(id), nil, nil)
	writeJSON(w, 200, map[string]string{"plaintext": plain})
}

func (a *App) handleDeleteKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	k, ok := a.manageableKey(w, r, id)
	if !ok {
		return
	}
	if err := a.st.DeleteAPIKey(id); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.gate.InvalidateKey(k.KeyHash)
	a.audit(r, "key.delete", "keys/"+fmtInt(id), nil, nil)
	writeJSON(w, 200, map[string]string{"ok": "true"})
}

// ---- Kuota ----

func (a *App) handlePutUserQuota(w http.ResponseWriter, r *http.Request) {
	a.putQuota(w, r, "user")
}

func (a *App) handlePutKeyQuota(w http.ResponseWriter, r *http.Request) {
	a.putQuota(w, r, "key")
}

func (a *App) putQuota(w http.ResponseWriter, r *http.Request, scope string) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	// RBAC: admin tidak boleh mengubah kuota dirinya sendiri / admin lain
	if scope == "key" {
		if _, ok := a.manageableKey(w, r, id); !ok {
			return
		}
	} else if _, ok := a.manageable(w, r, id); !ok {
		return
	}
	var req struct {
		Period       string  `json:"period"` // day|month
		TokenLimit   int64   `json:"token_limit"`
		RequestLimit int64   `json:"request_limit"`
		CostLimitUSD float64 `json:"cost_limit_usd"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	if req.Period != store.Period5h && req.Period != "month" {
		writeJSON(w, 400, map[string]string{"error": "period harus 5h atau month"})
		return
	}
	q, err := a.st.PutQuota(scope, id, req.Period, req.TokenLimit, req.RequestLimit, req.CostLimitUSD)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if q.ResetAt == "" { // kuota baru: jadwalkan reset periode berjalan
		q.ResetAt = usage.NextResetAt(q.Period, a.cfg.TZ, time.Now())
		_ = a.st.SetQuotaResetAt(q.ID, q.ResetAt)
	}
	a.audit(r, "quota.put", scope+"s/"+fmtInt(id), nil, q)
	writeJSON(w, 200, map[string]any{"quota": q})
}

// ---- Log & analitik ----

func (a *App) handleListLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from := q.Get("from")
	to := q.Get("to")
	if from == "" {
		from = time.Now().AddDate(0, 0, -7).UTC().Format(time.RFC3339)
	}
	if to == "" {
		to = time.Now().UTC().Format(time.RFC3339)
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	logs, err := a.queryLogs(from, to, q.Get("user"), q.Get("provider"), q.Get("status"), limit)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"logs": logs})
}

// handleExportLogs mengekspor log ke CSV (FR-5.4).
func (a *App) handleExportLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from := q.Get("from")
	to := q.Get("to")
	if from == "" {
		from = time.Now().AddDate(0, 0, -30).UTC().Format(time.RFC3339)
	}
	if to == "" {
		to = time.Now().UTC().Format(time.RFC3339)
	}
	logs, err := a.queryLogs(from, to, q.Get("user"), q.Get("provider"), q.Get("status"), 100000)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=jenderalrouter-logs.csv")
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"ts", "user_id", "user_email", "key_id", "key_name", "requested_model", "provider", "model",
		"status", "error_code", "latency_ms", "ttft_ms", "tokens_in", "tokens_out", "cost_usd", "attempts"})
	for _, l := range logs {
		_ = cw.Write(csvSafeRow([]string{
			l["ts"], l["user_id"], l["user_email"], l["key_id"], l["key_name"], l["requested_model"], l["provider_name"], l["model_name"],
			l["status"], l["error_code"], l["latency_ms"], l["ttft_ms"], l["tokens_in"], l["tokens_out"],
			l["cost_usd"], l["attempts"],
		}))
	}
	cw.Flush()
}

// csvSafeRow menetralkan sel yang akan dibaca spreadsheet sebagai rumus
// (diawali = + - @ tab CR) dengan awalan ' — cegah CSV formula injection.
func csvSafeRow(row []string) []string {
	for i, v := range row {
		if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
			if _, err := strconv.ParseFloat(v, 64); err == nil {
				continue // angka negatif biasa tetap angka
			}
			row[i] = "'" + v
		}
	}
	return row
}

func (a *App) handleAnalyticsSummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days, _ := strconv.Atoi(q.Get("days"))
	if days <= 0 || days > 365 {
		days = 7
	}
	now := time.Now()
	from := now.AddDate(0, 0, -days)
	res, err := usage.GetAnalytics(a.st, from, now.Add(time.Minute))
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, res)
}

// handleTopUsers user paling sering memakai AI (chat dashboard + API) untuk
// halaman Ringkasan; ?model= menyaring ke satu model.
func (a *App) handleTopUsers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days, _ := strconv.Atoi(q.Get("days"))
	if days <= 0 || days > 365 {
		days = 7
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	now := time.Now()
	res, err := usage.GetTopUsers(a.st, now.AddDate(0, 0, -days), now.Add(time.Minute), q.Get("model"), limit)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"days": days, "model": q.Get("model"), "models": res.Models, "users": res.Users})
}

func (a *App) handleListAudit(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := a.st.ListAudit(limit)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"audit": entries})
}

// ---- Settings ----

// settingKeys pengaturan yang boleh diubah lewat API; nilai rahasia tidak
// pernah dikembalikan GET maupun dicatat ke audit log.
var settingKeys = map[string]bool{
	"notification_telegram_token": true, "notification_chat_id": true, "public_url": true,
	"google_oauth_client_id": true, "google_oauth_client_secret": true,
	settingLogContent: true, // "true" = catat isi semua request API (7 hari)
	// pembayaran JenderalCode Cloud; api_key & webhook_secret terenkripsi
	settingSumopodBaseURL: true, settingSumopodAPIKey: true, settingSumopodWebhookSecret: true,
	settingCloudFreeDaily: true, settingCloudFreeDailyUnsoed: true, // free tier harian (request/hari, "0" = mati)
	settingCloudSingleDevice: true, // "1" = free tier hanya satu perangkat pada satu waktu
}

// settingCloudSingleDevice sama dengan kunci di store.CloudSingleDevice.
const settingCloudSingleDevice = "cloud_single_device"

func isSecretSetting(k string) bool {
	return strings.Contains(k, "secret") || strings.Contains(k, "token") || encryptedSettings[k]
}

func (a *App) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	out := map[string]string{}
	for key := range settingKeys {
		v, _ := a.st.GetSetting(key)
		if isSecretSetting(key) {
			out[key+"_set"] = boolStr(v != "")
			continue
		}
		out[key] = v
	}
	out["log_prompts"] = boolStr(a.cfg.LogPrompts)
	out["tz"] = a.cfg.TZ
	writeJSON(w, 200, map[string]any{"settings": out})
}

func (a *App) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	if err := decodeBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "body tidak sah"})
		return
	}
	for k := range req {
		if !settingKeys[k] {
			writeJSON(w, 400, map[string]string{"error": "pengaturan tidak dikenal: " + k})
			return
		}
	}
	logged := map[string]string{}
	for k, v := range req {
		if isSecretSetting(k) {
			if v == "" {
				continue // kosong = pertahankan nilai lama (GET tidak mengembalikannya)
			}
			logged[k] = "[diubah]"
		} else {
			logged[k] = v
		}
		if (k == settingCloudFreeDaily || k == settingCloudFreeDailyUnsoed) && v != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || n < 0 || n > 100000 {
				writeJSON(w, 400, map[string]string{"error": k + " harus angka 0–100000"})
				return
			}
		}
		if k == settingCloudSingleDevice && v != "" && v != "0" && v != "1" {
			writeJSON(w, 400, map[string]string{"error": "cloud_single_device harus 0 atau 1"})
			return
		}
		if k == settingSumopodBaseURL && v != "" {
			if u, err := url.Parse(v); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				writeJSON(w, 400, map[string]string{"error": "sumopod_base_url harus URL http(s)"})
				return
			}
		}
		if encryptedSettings[k] {
			enc, err := a.st.EncryptSecret(strings.TrimSpace(v))
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": "enkripsi gagal"})
				return
			}
			v = enc
		}
		if err := a.st.SetSetting(k, v); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	a.audit(r, "settings.update", "settings", nil, logged)
	writeJSON(w, 200, map[string]string{"ok": "true"})
}

// ---- Sistem ----

func (a *App) handleSystemBackup(w http.ResponseWriter, r *http.Request) {
	if err := a.backupDatabase(); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.audit(r, "system.backup", "system", nil, nil)
	writeJSON(w, 200, map[string]string{"ok": "true"})
}

// ---- LlamaStash (FR-6.3) ----

// normModelName bentuk baku nama model untuk pencocokan: lowercase + tanpa
// sufiks .gguf (nama dari proxy: "X-Q6_K", dari CLI: "X-Q6_K.gguf").
func normModelName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.TrimSuffix(s, ".gguf")
}

// namesMatch pencocokan longgar dua arah — nama proxy sering memuat
// kualifikasi repo, nama CLI sering memuat sufiks file.
func namesMatch(a, b string) bool {
	a, b = normModelName(a), normModelName(b)
	if a == "" || b == "" {
		return false
	}
	return strings.Contains(a, b) || strings.Contains(b, a)
}

// localModelStateFromRows status satu model dari baris `list --json`:
// objek `status` hanya ada pada launch yang hidup.
func localModelStateFromRows(name string, cliRows []llamastashModelRow) map[string]any {
	loaded, state := false, ""
	for _, row := range cliRows {
		if !namesMatch(name, row.displayName()) {
			continue
		}
		if l, s := row.running(); l {
			loaded, state = true, s
			break
		}
	}
	return map[string]any{"name": name, "loaded": loaded, "state": state}
}

func (a *App) handleLocalStatus(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"daemon_alive": false, "models": []any{}, "url": a.cfg.LLamastashURL}
	base := strings.TrimRight(a.cfg.LLamastashURL, "/")
	origin := strings.TrimSuffix(base, "/v1") // endpoint /health & /v1/* hidup di origin
	client := provider.NewClient()
	var bearer string
	if p, err := a.st.GetProviderByPrefix("local"); err == nil {
		if creds, _ := a.st.ListCredentials(p.ID); len(creds) > 0 {
			bearer, _ = a.st.DecryptSecret(creds[0].SecretEnc)
		}
	}
	doGet := func(path string) (int, []byte) {
		req, _ := http.NewRequest(http.MethodGet, origin+path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		start := time.Now()
		resp, err := client.HTTP.Do(req)
		if err != nil {
			return 0, nil
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if path == "/health" {
			out["latency_ms"] = time.Since(start).Milliseconds()
		}
		return resp.StatusCode, data
	}

	// /health — probe resmi yang selalu terbuka: {"status","models_loaded","models_discovered"}
	if code, data := doGet("/health"); code > 0 && code < 500 {
		out["daemon_alive"] = true
		var h struct {
			Status           string `json:"status"`
			ModelsLoaded     int    `json:"models_loaded"`
			ModelsDiscovered int    `json:"models_discovered"`
		}
		if json.Unmarshal(data, &h) == nil {
			out["models_loaded"] = h.ModelsLoaded
			out["models_discovered"] = h.ModelsDiscovered
		}
	}

	// baris `list --json` — objek `status` hanya ada pada model yang
	// launch-nya hidup; inilah sumber kebenaran badge loaded/idle
	var cliRows []llamastashModelRow
	cliOK := false
	if rows, err := llamastashCLIModelRows(); err == nil {
		cliRows, cliOK = rows, true
		if len(rows) == 0 {
			out["cli_note"] = "list --json kosong — bila model seharusnya terlihat, cek `llamastash list` di host"
		}
	} else if err != nil {
		out["cli_note"] = "list --json gagal dibaca: " + err.Error()
	}
	out["cli_available"] = cliOK

	if code, data := doGet("/v1/models"); code == 200 {
		names := parseModelList("openai", data)
		models := []map[string]any{}
		for _, n := range names {
			models = append(models, localModelStateFromRows(n, cliRows))
		}
		out["models"] = models
	}
	// tambah model yang hanya terlihat lewat CLI (belum terdaftar di proxy);
	// cocokkan longgar agar nama proxy "X" dan nama CLI "X.gguf" tidak dobel
	if cliOK {
		existing, _ := out["models"].([]map[string]any)
		for _, row := range cliRows {
			n := row.displayName()
			if n == "" {
				continue
			}
			dup := false
			for _, m := range existing {
				if s, ok := m["name"].(string); ok && namesMatch(n, s) {
					dup = true
					break
				}
			}
			if !dup {
				existing = append(existing, localModelStateFromRows(n, cliRows))
			}
		}
		out["models"] = existing
	}
	// metadata instalasi untuk tombol Install di dashboard (FR-6.8)
	for k, v := range localStatusExtra(a.cfg.LLamastashURL) {
		out[k] = v
	}
	writeJSON(w, 200, out)
}

func (a *App) handleLocalModelStart(w http.ResponseWriter, r *http.Request) {
	a.localModelToggle(w, r, "start")
}

func (a *App) handleLocalModelStop(w http.ResponseWriter, r *http.Request) {
	a.localModelToggle(w, r, "stop")
}

// localModelToggle menjalankan perintah CLI llamastash start/stop (FR-6.3).
func (a *App) localModelToggle(w http.ResponseWriter, r *http.Request, action string) {
	name := r.PathValue("name")
	if !validLocalModelName(name) {
		writeJSON(w, 400, map[string]string{"error": "nama model tidak sah"})
		return
	}
	path := findLlamastashBin()
	if path == "" {
		writeJSON(w, http.StatusNotImplemented, map[string]string{
			"error": "CLI llamastash tidak tersedia di dalam proses ini; jalankan '" + action + " " + name +
				"' di host, atau pasang binary llamastash agar tombol ini aktif"})
		return
	}
	var out []byte
	var err error
	if action == "start" {
		// start --json → {name, launch_id, port, pid, preset, path} (v0.6.1);
		// load model bisa lama (probe timeout daemon 120 dtk)
		c2 := contextWithTimeoutCLI(240 * time.Second)
		out, err = exec.CommandContext(c2, path, "start", name, "--json").Output()
	} else {
		c2 := contextWithTimeoutCLI(60 * time.Second)
		out, err = exec.CommandContext(c2, path, "stop", name).Output()
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error(), "output": string(out)})
		return
	}
	a.audit(r, "local.model."+action, "local/models/"+name, nil, nil)
	writeJSON(w, 200, map[string]string{"ok": "true", "output": string(out)})
}

// ---- util ----

func (a *App) audit(r *http.Request, action, target string, before, after any) {
	if ai := authFrom(r); ai != nil {
		_ = a.st.Audit(ai.user.ID, action, target, before, after)
	}
}

// pathID mengambil {id} dari path.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, 400, map[string]string{"error": "id tidak sah"})
		return 0, false
	}
	return id, true
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func formatForProviderType(ptype string) translate.Format {
	switch ptype {
	case store.ProviderAnthropic:
		return translate.FormatAnthropic
	case store.ProviderGemini:
		return translate.FormatGemini
	default:
		return translate.FormatOpenAI
	}
}
