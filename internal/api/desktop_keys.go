package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jenderal/jenderalrouter/internal/apigate"
	"github.com/jenderal/jenderalrouter/internal/store"
)

// API key untuk agen AI lain (OpenCode, Claude Code, Kilo Code, …) dikelola
// dari aplikasi JenderalCode Desktop (spesifikasi docs/JENDERALCODE_CLOUD.md).
// Hanya key kind=standard milik user token; token perangkat desktop tidak
// pernah tampil atau bisa dicabut di sini. Semua key memakai jatah pass yang
// sama dengan aplikasi (metering per user).

// maxUserAPIKeys key standard aktif per user.
const maxUserAPIKeys = 5

type desktopKeyView struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Prefix      string  `json:"prefix"`
	CreatedAt   string  `json:"created_at"`
	HasSecret   bool    `json:"has_secret"`
	LastUsedAt  *string `json:"last_used_at"`
	Requests30d int     `json:"requests_30d"`
}

// cleanKeyName nama key: spasi dirapikan, tanpa karakter kontrol, ≤40 huruf.
func cleanKeyName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if rs := []rune(s); len(rs) > 40 {
		s = strings.TrimSpace(string(rs[:40]))
	}
	return s
}

// activeStandardKeys key standard aktif milik user, urut id.
func (a *App) activeStandardKeys(userID int64) ([]*store.APIKey, error) {
	keys, err := a.st.ListKeysByUser(userID)
	if err != nil {
		return nil, err
	}
	var out []*store.APIKey
	for _, k := range keys {
		if k.Kind != store.KeyKindDesktop && k.RevokedAt == "" {
			out = append(out, k)
		}
	}
	return out, nil
}

// ownStandardKey key standard aktif milik user dari path {id}; nil bila tidak ada.
func (a *App) ownStandardKey(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) *store.APIKey {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		desktopError(w, http.StatusNotFound, "not_found", "API key tidak ditemukan")
		return nil
	}
	k, err := a.st.GetAPIKey(id)
	if err != nil || k.UserID != ac.User.ID || k.Kind == store.KeyKindDesktop || k.RevokedAt != "" {
		desktopError(w, http.StatusNotFound, "not_found", "API key tidak ditemukan")
		return nil
	}
	return k
}

// handleDesktopListKeys GET /api/desktop/keys.
func (a *App) handleDesktopListKeys(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	keys, err := a.activeStandardKeys(ac.User.ID)
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal membaca API key")
		return
	}
	// pemakaian 30 hari terakhir per key (indeks user_id, ts)
	type stat struct {
		last string
		n    int
	}
	stats := map[int64]stat{}
	since := time.Now().UTC().AddDate(0, 0, -30).Format(time.RFC3339Nano)
	if rows, err := a.st.DB.Query(`SELECT key_id, MAX(ts), COUNT(*) FROM request_logs
		WHERE user_id = ? AND ts >= ? AND key_id IS NOT NULL GROUP BY key_id`, ac.User.ID, since); err == nil {
		for rows.Next() {
			var id int64
			var s stat
			if rows.Scan(&id, &s.last, &s.n) == nil {
				stats[id] = s
			}
		}
		rows.Close()
	}
	out := make([]desktopKeyView, 0, len(keys))
	for _, k := range keys {
		v := desktopKeyView{ID: k.ID, Name: k.Name, Prefix: k.Prefix, CreatedAt: k.CreatedAt, HasSecret: k.HasSecret}
		if s, ok := stats[k.ID]; ok {
			last := s.last
			v.LastUsedAt = &last
			v.Requests30d = s.n
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": out, "max_keys": maxUserAPIKeys})
}

// handleDesktopCreateKey POST /api/desktop/keys — {name}; plaintext sekali.
func (a *App) handleDesktopCreateKey(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		desktopError(w, http.StatusBadRequest, "bad_request", "body tidak sah")
		return
	}
	name := cleanKeyName(req.Name)
	if name == "" {
		desktopError(w, http.StatusBadRequest, "bad_request", "nama API key wajib diisi")
		return
	}
	keys, err := a.activeStandardKeys(ac.User.ID)
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal membaca API key")
		return
	}
	if len(keys) >= maxUserAPIKeys {
		desktopError(w, http.StatusConflict, "key_limit", "batas API key aktif tercapai; hapus key yang tidak dipakai dulu")
		return
	}
	plain, hash, err := newAPIKey()
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal membuat API key")
		return
	}
	enc, encErr := a.st.EncryptSecret(plain)
	if encErr != nil {
		enc = ""
	}
	k, err := a.st.CreateAPIKey(ac.User.ID, name, plain, hash, enc, "*", "", 0, 0, "")
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal membuat API key")
		return
	}
	a.gate.InvalidateKey(hash)
	_ = a.st.Audit(ac.User.ID, "key.create.desktop", "keys/"+fmtInt(k.ID), nil, map[string]string{"prefix": k.Prefix})
	writeJSON(w, http.StatusCreated, map[string]any{
		"key":       desktopKeyView{ID: k.ID, Name: k.Name, Prefix: k.Prefix, CreatedAt: k.CreatedAt, HasSecret: enc != ""},
		"plaintext": plain,
	})
}

// handleDesktopRevealKey GET /api/desktop/keys/{id}/reveal — salin ulang.
func (a *App) handleDesktopRevealKey(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	k := a.ownStandardKey(w, r, ac)
	if k == nil {
		return
	}
	if k.SecretEnc == "" {
		desktopError(w, http.StatusConflict, "no_copy", "salinan key ini tidak tersedia; buat key baru")
		return
	}
	plain, err := a.st.DecryptSecret(k.SecretEnc)
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal membuka API key")
		return
	}
	_ = a.st.Audit(ac.User.ID, "key.reveal.desktop", "keys/"+fmtInt(k.ID), nil, nil)
	writeJSON(w, http.StatusOK, map[string]string{"plaintext": plain})
}

// handleDesktopRevokeKey DELETE /api/desktop/keys/{id} — cabut (langsung tidak berlaku).
func (a *App) handleDesktopRevokeKey(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	k := a.ownStandardKey(w, r, ac)
	if k == nil {
		return
	}
	if err := a.st.RevokeAPIKey(k.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal mencabut API key")
		return
	}
	a.gate.InvalidateKey(k.KeyHash)
	_ = a.st.Audit(ac.User.ID, "key.revoke.desktop", "keys/"+fmtInt(k.ID), nil, nil)
	w.WriteHeader(http.StatusNoContent)
}
