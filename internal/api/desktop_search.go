package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jenderal/jenderalrouter/internal/apigate"
	"github.com/jenderal/jenderalrouter/internal/websearch"
)

// Pencarian web untuk tool web_search aplikasi JenderalCode Desktop
// (spesifikasi docs/CLOUD_API.md). Aplikasi memakai backend pencarian
// router (SearXNG/Brave/Tavily/halaman Brave) agar tetap jalan di jaringan
// yang memblokir mesin pencari tertentu. Tidak memotong jatah request;
// dibatasi per user agar tidak disalahgunakan.

const (
	desktopSearchLimit  = 120
	desktopSearchWindow = time.Hour
)

var desktopSearchLimiter = newFailLimiter(desktopSearchLimit, desktopSearchWindow)

// handleDesktopSearch POST /api/desktop/search — {query, count}.
func (a *App) handleDesktopSearch(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	var req struct {
		Query string `json:"query"`
		Count int    `json:"count"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		desktopError(w, http.StatusBadRequest, "bad_request", "body tidak sah")
		return
	}
	q := strings.Join(strings.Fields(req.Query), " ")
	if q == "" {
		desktopError(w, http.StatusBadRequest, "bad_request", "query wajib")
		return
	}
	if rs := []rune(q); len(rs) > 400 {
		q = string(rs[:400])
	}
	if req.Count <= 0 || req.Count > 10 {
		req.Count = 8
	}
	key := "u" + fmtInt(ac.User.ID)
	if blocked, _ := desktopSearchLimiter.blocked(key); blocked {
		desktopError(w, http.StatusTooManyRequests, "rate_limited", "batas pencarian web tercapai, coba lagi nanti")
		return
	}
	desktopSearchLimiter.hit(key)
	results, err := a.search.Search(r.Context(), q, req.Count)
	if err != nil {
		if errors.Is(err, websearch.ErrRateLimited) {
			desktopError(w, http.StatusServiceUnavailable, "search_busy", "layanan pencarian sedang sibuk, coba lagi sebentar lagi")
			return
		}
		desktopError(w, http.StatusBadGateway, "search_failed", a.searchError(err))
		return
	}
	if results == nil {
		results = []websearch.Result{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": q, "backend": a.search.Name(), "results": results})
}
