package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jenderal/jenderalrouter/internal/router"
	"github.com/jenderal/jenderalrouter/internal/apigate"
	"github.com/jenderal/jenderalrouter/internal/store"
	"github.com/jenderal/jenderalrouter/internal/translate"
	"github.com/jenderal/jenderalrouter/internal/usage"
)

// Endpoint /api/me/* — khusus pengguna login dashboard (playground, F-12).
// Inferensi lewat sesi, tanpa API key; kuota dihitung pada scope user.

// handleMeModels daftar model+combo aktif untuk dropdown playground.
func (a *App) handleMeModels(w http.ResponseWriter, r *http.Request) {
	models, err := a.st.ListEnabledModels()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	type entry struct {
		ID    string `json:"id"`
		Kind  string `json:"kind"` // model|combo
		Owner string `json:"owner"`
		Local bool   `json:"local"`
		// Vision kapabilitas gambar model; nil untuk combo (tergantung langkah)
		Vision *bool `json:"vision,omitempty"`
	}
	cloudOnly := a.cloudOnly(authFrom(r).user)
	entries := []entry{}
	for _, m := range models {
		if !m.ChatEnabled || (cloudOnly && !a.cloudModelVisible(m.PublicID, m.Alias)) {
			continue
		}
		vision := m.Capabilities.Vision
		entries = append(entries, entry{ID: modelDisplayID(m), Kind: "model", Owner: m.ProviderName, Local: m.ProviderType == "llamastash", Vision: &vision})
	}
	if combos, err := a.st.ListCombos(); err == nil {
		for _, c := range combos {
			if _, err := a.chatRes.Resolve(c.Name); err != nil {
				continue // tidak punya langkah yang tersedia di chat
			}
			if cloudOnly && !a.cloudModelVisible(c.Name) {
				continue
			}
			entries = append(entries, entry{ID: c.Name, Kind: "combo", Owner: "combo"})
		}
	}
	writeJSON(w, 200, map[string]any{"models": entries})
}

// handleMeUsage sisa kuota user yang sedang login (FR-7.5).
func (a *App) handleMeUsage(w http.ResponseWriter, r *http.Request) {
	ai := authFrom(r)
	type quotaView struct {
		Scope        string  `json:"scope"` // user|key
		KeyName      string  `json:"key_name,omitempty"`
		Source       string  `json:"source"` // default|custom
		Period       string  `json:"period"`
		TokenLimit   int64   `json:"token_limit"`
		UsedTokens   int64   `json:"used_tokens"`
		RequestLimit int64   `json:"request_limit"`
		UsedRequests int64   `json:"used_requests"`
		CostLimit    float64 `json:"cost_limit_usd"`
		UsedCost     float64 `json:"used_cost_usd"`
		ResetAt      string  `json:"reset_at"`
	}
	quotas := []quotaView{}
	add := func(q *store.Quota, keyName string) {
		quotas = append(quotas, quotaView{Scope: q.Scope, KeyName: keyName, Source: q.Source, Period: q.Period,
			TokenLimit: q.TokenLimit, UsedTokens: q.UsedTokens, RequestLimit: q.RequestLimit, UsedRequests: q.UsedRequests,
			CostLimit: q.CostLimitUSD, UsedCost: q.UsedCost, ResetAt: q.ResetAt})
	}
	if qs, err := a.st.ListQuotasByScope("user", ai.user.ID); err == nil {
		for _, q := range qs {
			add(q, "")
		}
	}
	// kuota per API key aktif (berlaku bersamaan dengan kuota akun)
	if keys, err := a.st.ListKeysByUser(ai.user.ID); err == nil {
		for _, k := range keys {
			if k.RevokedAt != "" {
				continue
			}
			if qs, err := a.st.ListQuotasByScope("key", k.ID); err == nil {
				for _, q := range qs {
					add(q, k.Name)
				}
			}
		}
	}
	now := time.Now()
	mine, err := usage.UserTotals(a.st, ai.user.ID, usage.StartOfToday(now), now.Add(time.Minute))
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	out := map[string]any{
		"quotas": quotas,
		"today":  map[string]any{"requests": mine.Requests, "tokens_in": mine.TokensIn, "tokens_out": mine.TokensOut},
	}
	if c := a.meCloudView(ai.user, now); c != nil {
		out["cloud"] = c
	}
	writeJSON(w, 200, out)
}

// meCloudView jatah model Cloud (pass) untuk akun Unsoed/prabayar: dipakai
// dashboard, chat dan halaman API untuk menjelaskan kuota dan cara membeli
// paket di aplikasi JenderalCode. nil untuk akun lain.
func (a *App) meCloudView(u *store.User, now time.Time) map[string]any {
	if !a.cloudAccount(u) {
		return nil
	}
	a.ensureFreePass(u, now)
	passes, err := a.st.ActivePasses(u.ID, now)
	if err != nil {
		return nil
	}
	type passOut struct {
		Name           string  `json:"name"`
		Free           bool    `json:"free"`
		RequestsTotal  int     `json:"requests_total"`
		RequestsUsed   int     `json:"requests_used"`
		RequestsLeft   int     `json:"requests_left"`
		WindowHours    int     `json:"window_hours"`
		WindowResetsAt *string `json:"window_resets_at"`
		// detail untuk halaman admin (users/[id])
		WindowStartedAt *string  `json:"window_started_at"`
		StartsAt        string   `json:"starts_at"`
		ExpiresAt       *string  `json:"expires_at"`
		PlanCode        string   `json:"plan_code"`
		Models          []string `json:"models"`
	}
	list := []passOut{}
	left := 0
	var paid any // nil → JSON null
	for _, p := range passes {
		po := passOut{Name: p.PlanName, Free: p.IsFreePass(), RequestsTotal: p.RequestsTotal, RequestsUsed: p.RequestsUsed,
			RequestsLeft: p.RequestsLeft(), WindowHours: p.WindowHours,
			StartsAt: p.StartsAt, PlanCode: p.PlanCode, Models: p.Models}
		if t := p.WindowEndsAt(); !t.IsZero() {
			s := store.BillingTime(t)
			po.WindowResetsAt = &s
			ws := p.WindowStart
			po.WindowStartedAt = &ws
		}
		if !po.Free {
			e := p.ExpiresAt
			po.ExpiresAt = &e
			if paid == nil {
				paid = map[string]any{"name": p.PlanName, "expires_at": p.ExpiresAt}
			}
		}
		left += po.RequestsLeft
		list = append(list, po)
	}
	var plan any
	if plans, err := a.st.ListActivePlans(); err == nil {
		for _, p := range plans {
			if p.WindowHours > 0 {
				plan = map[string]any{"name": p.Name, "price_idr": p.PriceIDR, "requests": p.Requests,
					"window_hours": p.WindowHours, "duration_days": p.DurationHours / 24, "models": p.Models}
				break
			}
		}
	}
	return map[string]any{
		"models":        cloudFreeModels,
		"free_requests": a.cloudFreeDailyRequests(u.Email),
		"window_hours":  cloudWindowHours,
		"requests_left": left,
		"passes":        list,
		"paid":          paid,
		"plan":          plan,
		// akun Unsoed tanpa aturan Cloud penuh: model lain memakai kuota 5 jam
		"other_models_use_quota": !a.cloudOnly(u),
		"prepaid":                u.Billing == store.BillingPrepaid,
	}
}

// handleMeAPIModels daftar model + combo yang bisa dipanggil lewat API /v1
// (kanal API aktif) — untuk panduan koneksi, agar contoh konfigurasi selalu
// memakai model yang benar-benar ada.
func (a *App) handleMeAPIModels(w http.ResponseWriter, r *http.Request) {
	models, err := a.st.ListEnabledModels()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	type entry struct {
		ID    string `json:"id"`
		Kind  string `json:"kind"` // model|combo
		Owner string `json:"owner"`
		Local bool   `json:"local"`
	}
	cloudOnly := a.cloudOnly(authFrom(r).user)
	out := []entry{}
	for _, m := range models {
		if cloudOnly && !a.cloudModelVisible(m.PublicID, m.Alias) {
			continue
		}
		if m.APIEnabled {
			out = append(out, entry{ID: modelDisplayID(m), Kind: "model", Owner: m.ProviderName, Local: m.ProviderType == "llamastash"})
		}
	}
	if combos, err := a.st.ListCombos(); err == nil {
		for _, c := range combos {
			if _, err := a.resolver.Resolve(c.Name); err == nil && (!cloudOnly || a.cloudModelVisible(c.Name)) {
				out = append(out, entry{ID: c.Name, Kind: "combo", Owner: "combo"})
			}
		}
	}
	writeJSON(w, 200, map[string]any{"models": out})
}

// maxMessageMeta batas metadata per pesan (penalaran, hasil tool, lampiran:
// teks dokumen hasil ekstraksi + gambar yang sudah dikecilkan).
const maxMessageMeta = 6 << 20

// handleSaveMessage menyimpan pesan riwayat percakapan (FR-7.2).
func (a *App) handleSaveMessage(w http.ResponseWriter, r *http.Request) {
	ai := authFrom(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := a.st.GetConversation(id)
	if err != nil || c.UserID != ai.user.ID {
		writeJSON(w, 404, map[string]string{"error": "percakapan tidak ditemukan"})
		return
	}
	var req struct {
		Role    string          `json:"role"`
		Content string          `json:"content"`
		Model   string          `json:"model"`
		Meta    json.RawMessage `json:"meta"`
	}
	if err := decodeBody(w, r, &req); err != nil || (req.Content == "" && len(req.Meta) == 0) {
		writeJSON(w, 400, map[string]string{"error": "content wajib"})
		return
	}
	meta := ""
	if len(req.Meta) > 0 && string(req.Meta) != "null" {
		if !json.Valid(req.Meta) || len(req.Meta) > maxMessageMeta {
			writeJSON(w, 400, map[string]string{"error": "meta tidak sah atau terlalu besar"})
			return
		}
		meta = string(req.Meta)
	}
	if req.Role != "user" && req.Role != "assistant" && req.Role != "system" {
		req.Role = "user"
	}
	msg, err := a.st.AddMessageWithMeta(id, req.Role, req.Content, req.Model, "", meta)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.st.TouchConversation(id)
	writeJSON(w, 200, map[string]any{"ok": "true", "id": msg.ID})
}

// handleTruncateMessages DELETE /api/me/conversations/{id}/messages?from=<id>
// — hapus pesan mulai id tersebut (untuk edit pesan & regenerate jawaban).
func (a *App) handleTruncateMessages(w http.ResponseWriter, r *http.Request) {
	ai := authFrom(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := a.st.GetConversation(id)
	if err != nil || c.UserID != ai.user.ID {
		writeJSON(w, 404, map[string]string{"error": "percakapan tidak ditemukan"})
		return
	}
	if a.runs.active(id) != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "jawaban masih diproses; hentikan dulu"})
		return
	}
	from, err := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	if err != nil || from <= 0 {
		writeJSON(w, 400, map[string]string{"error": "parameter from wajib"})
		return
	}
	n, err := a.st.DeleteMessagesFrom(id, from)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.st.TouchConversation(id)
	writeJSON(w, 200, map[string]any{"deleted": n})
}

// maxChatBody batas body request chat dashboard.
const maxChatBody = 32 << 20

// handleMeChat proxy chat playground: auth sesi → pipeline inferensi yang
// sama dengan /v1, stream SSE format OpenAI (dikonsumsi api.js).
func (a *App) handleMeChat(w http.ResponseWriter, r *http.Request) {
	ai := authFrom(r)
	// riwayat chat bisa membawa lampiran (teks dokumen + gambar) → batas lebih longgar
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxChatBody+1))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "baca body gagal"})
		return
	}
	if len(raw) > maxChatBody {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "percakapan terlalu besar (lampiran terlalu banyak); mulai chat baru"})
		return
	}
	// body berformat OpenAI chat (content string/array) → parser toleran
	internal, err := translate.ParseOpenAIRequest(raw)
	if err != nil || internal.Model == "" || len(internal.Messages) == 0 {
		writeJSON(w, 400, map[string]string{"error": "model dan messages wajib"})
		return
	}
	internal.Model = canonicalModel(internal.Model)
	var opt struct {
		Stream         *bool `json:"stream"`
		ConversationID int64 `json:"conversation_id"`
	}
	_ = json.Unmarshal(raw, &opt)
	internal.Stream = opt.Stream == nil || *opt.Stream
	// instruksi dasar asisten (+ instruksi khusus percakapan bila ada)
	custom := ""
	if opt.ConversationID > 0 {
		if c, err := a.st.GetConversation(opt.ConversationID); err == nil && c.UserID == ai.user.ID {
			custom = c.SystemPrompt
		}
	}
	internal.Messages = withChatSystemPrompt(internal.Messages, a.chatSystemPrompt(ai.user, internal.Tools, custom))
	// kuota user (FR-4.4); model Cloud akun Unsoed/prabayar memakai pass
	metered := a.passMetered(ai.user, internal.Model)
	if !metered {
		if qs := usage.QuotaCheck(a.st, ai.user.ID, 0); !qs.OK {
			writeJSON(w, 429, map[string]string{"error": qs.Reason})
			return
		}
	}
	steps, err := a.chatRes.Resolve(internal.Model)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	var meter *passMeter
	if metered {
		var apiErr *apigate.APIError
		if meter, apiErr = a.reserveUserPass(ai.user, internal.Model, time.Now()); apiErr != nil {
			writeJSON(w, apiErr.Status, map[string]string{"error": apiErr.Message, "code": apiErr.Code})
			return
		}
	}
	// pesanan pass dikembalikan kecuali jawaban selesai (served = true)
	served := false
	var settleCost float64
	defer func() { meter.settle(served, settleCost) }()

	// pangkas riwayat agar muat di context window model tujuan
	budget, window := a.chatContextBudget(steps)
	var trimmed int
	internal.Messages, trimmed = trimForContext(internal.Messages, budget)

	start := time.Now()
	reqTokens := translate.EstimateMessages(internal.Messages)
	rec := usage.Entry{
		TS: start, UserID: ai.user.ID, RequestedModel: internal.Model,
		Status: http.StatusOK, Stream: internal.Stream, TokensIn: reqTokens,
		QuotaTargets: []usage.QuotaTarget{{Scope: "user", ScopeID: ai.user.ID}},
	}
	if metered {
		rec.QuotaTargets = nil // dihitung di pass
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	// keep-alive untuk proksi berbatas idle (Cloudflare Tunnel/nginx):
	// komentar SSE berkala + tulisan instan agar byte pertama < 100 dtk.
	var wmu sync.Mutex
	fmt.Fprint(w, ": ok\n\n")
	if flusher != nil {
		flusher.Flush()
	}
	ka := startSSEKeepAlive(w, &wmu, 15*time.Second)
	defer ka.Stop()

	exec := newStepExecutor(a, internal, internal.Stream)
	runner := &router.Runner{Breakers: a.breakers, Sender: exec.send, MaxRetrySameProvider: 1}
	res, attempts, runErr := runner.Run(r.Context(), steps)
	rec.Attempts = len(attempts) + 1

	fail := func(status int, msg string) {
		rec.Status = status
		rec.LatencyMs = time.Since(start).Milliseconds()
		a.rec.Record(rec)
		wmu.Lock()
		fmt.Fprintf(w, "data: %s\n\n", jsonCompact(map[string]any{
			"error": map[string]any{"message": msg, "attempts": len(attempts)},
		}))
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		wmu.Unlock()
	}
	if runErr != nil {
		fail(statusForError(runErr), runErr.Error())
		return
	}

	display := res.ModelDisplay
	if display == "" {
		display = res.ModelPublic
	}
	rec.ProviderID = res.ProviderID
	rec.ProviderName = res.ProviderName
	rec.ModelID = steps[res.StepIndex].ModelID
	rec.ModelName = display
	w.Header().Set("X-Route-Provider", res.ProviderName)
	w.Header().Set("X-Route-Model", display)

	id := genChunkID()
	var content strings.Builder
	var reasoning strings.Builder
	servedModel := display // nama tampilan (alias) untuk metadata UI chat
	tokensIn, tokensOut := 0, 0
	if internal.Stream {
		first := true
		for {
			e, ok := res.Stream.Next()
			if !ok {
				break
			}
			switch e.Type {
			case translate.EventDelta:
				wmu.Lock()
				if first {
					fmt.Fprintf(w, "data: %s\n\n", renderMeChunk(id, display, map[string]any{"role": "assistant", "content": ""}))
					first = false
				}
				if e.Delta.Reasoning != "" {
					reasoning.WriteString(e.Delta.Reasoning)
					fmt.Fprintf(w, "data: %s\n\n", renderMeChunk(id, display, map[string]any{"reasoning_content": e.Delta.Reasoning}))
				}
				if len(e.Delta.ToolCalls) > 0 {
					tcs := make([]map[string]any, 0, len(e.Delta.ToolCalls))
					for _, tc := range e.Delta.ToolCalls {
						tcj := map[string]any{
							"index":    tc.Index,
							"function": map[string]any{"name": tc.Name, "arguments": tc.Arguments},
						}
						if tc.ID != "" {
							tcj["id"] = tc.ID
						}
						tcs = append(tcs, tcj)
					}
					fmt.Fprintf(w, "data: %s\n\n", renderMeChunk(id, display, map[string]any{"tool_calls": tcs}))
				}
				if e.Delta.Text != "" {
					content.WriteString(e.Delta.Text)
					fmt.Fprintf(w, "data: %s\n\n", renderMeChunk(id, display, map[string]any{"content": e.Delta.Text}))
				}
				wmu.Unlock()
			case translate.EventMessageEnd:
				if e.Delta != nil && e.Delta.FinishReason != "" {
					wmu.Lock()
					fmt.Fprintf(w, "data: %s\n\n", renderMeChunk(id, display, map[string]any{"finish_reason": e.Delta.FinishReason}))
					wmu.Unlock()
				}
			case translate.EventUsage:
				if e.Usage != nil {
					tokensIn, tokensOut = e.Usage.PromptTokens, e.Usage.CompletionTokens
				}
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if tokensIn == 0 && tokensOut == 0 {
			tokensIn = reqTokens
			tokensOut = translate.EstimateTokens(content.String())
			rec.TokensEstimated = true
		}
		rec.TokensIn, rec.TokensOut = tokensIn, tokensOut
		meta := map[string]any{
			"id": id, "choices": []any{}, "usage": map[string]any{
				"prompt_tokens": tokensIn, "completion_tokens": tokensOut, "total_tokens": tokensIn + tokensOut,
			},
		}
		if servedModel != "" {
			meta["served_model"] = servedModel
		}
		if reasoning.Len() > 0 {
			meta["reasoning_content"] = reasoning.String()
		}
		if trimmed > 0 {
			meta["context_trimmed"] = trimmed
			meta["context_window"] = window
		}
		wmu.Lock()
		fmt.Fprintf(w, "data: %s\n\n", jsonCompact(meta))
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		wmu.Unlock()
	} else {
		resp := res.Response
		content.WriteString(resp.Content)
		tokensIn, tokensOut = resp.Usage.PromptTokens, resp.Usage.CompletionTokens
		if tokensIn == 0 && tokensOut == 0 {
			tokensIn = reqTokens
			tokensOut = translate.EstimateTokens(resp.Content)
			rec.TokensEstimated = true
		}
		rec.TokensIn, rec.TokensOut = tokensIn, tokensOut
		chunk := map[string]any{"content": resp.Content}
		if resp.Reasoning != "" {
			chunk["reasoning_content"] = resp.Reasoning
		}
		if servedModel != "" {
			chunk["served_model"] = servedModel
		}
		if trimmed > 0 {
			chunk["context_trimmed"] = trimmed
			chunk["context_window"] = window
		}
		wmu.Lock()
		fmt.Fprintf(w, "data: %s\n\n", renderMeChunk(id, display, chunk))
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		wmu.Unlock()
	}
	if res.Stream != nil {
		res.Stream.Close()
	}
	rec.Status = http.StatusOK
	rec.LatencyMs = time.Since(start).Milliseconds()
	a.applyCost(&rec, res.ModelPublic)
	a.rec.Record(rec)
	served, settleCost = true, rec.CostUSD
}

// renderMeChunk chunk SSE gaya OpenAI untuk playground.
func renderMeChunk(id, model string, delta map[string]any) string {
	b, _ := json.Marshal(map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": model,
		"choices": []map[string]any{{"index": 0, "delta": delta}},
	})
	return string(b)
}

var _ = io.EOF
