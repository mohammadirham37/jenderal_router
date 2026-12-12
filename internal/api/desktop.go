package api

// JenderalCode Desktop ↔ JenderalRouter (JenderalCode Cloud, spesifikasi
// docs/CLOUD_API.md di repo desktop):
//
//   GET  /desktop/login          → simpan parameter loopback+PKCE di cookie
//                                  terikat state OAuth, lalu ke Google.
//   GET  /google/callback        → (oauth.go) mengenali alur desktop dari
//                                  cookie, membuat kode otorisasi sekali pakai
//                                  dan redirect ke http://127.0.0.1:<port>/callback.
//   POST /api/desktop/token      → tukar kode + code_verifier (S256) jadi token
//                                  perangkat (API key kind=desktop).
//   GET  /api/desktop/account | plans | orders | orders/{id}
//   POST /api/desktop/orders | logout
//
// Semua /api/desktop/* (kecuali token) memakai Authorization: Bearer <token
// perangkat>; key non-desktop ditolak 401. Batas biaya pass tidak pernah
// dikirim ke klien.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jenderal/jenderalrouter/internal/apigate"
	"github.com/jenderal/jenderalrouter/internal/crypto"
	"github.com/jenderal/jenderalrouter/internal/store"
	"github.com/jenderal/jenderalrouter/internal/usage"
)

const (
	desktopLoginCookie = "jr_desktop_login"
	desktopLoginTTL    = 10 * time.Minute
	desktopCodeTTL     = 5 * time.Minute
	desktopKeyPrefix   = "JenderalCode Desktop · "
	maxPendingOrders   = 1 // order baru menggantikan order pending lama
	desktopOrderList   = 20
)

var (
	desktopLoginRate = newFailLimiter(30, time.Minute) // /desktop/login per IP
	desktopTokenRate = newFailLimiter(20, time.Minute) // /api/desktop/token per IP
	desktopOrderRate = newFailLimiter(10, time.Minute) // pembuatan order per user
)

// googleProfileFetcher dapat diganti di pengujian (tanpa jaringan ke Google).
var googleProfileFetcher = (*App).fetchGoogleProfile

// desktopLogin parameter alur desktop yang disimpan di cookie.
type desktopLogin struct {
	OAuthState string `json:"o"`
	Port       int    `json:"p"`
	State      string `json:"s"`
	Challenge  string `json:"c"`
	Device     string `json:"d"`
	Exp        int64  `json:"e"`
}

func validLoopbackPort(p int) bool { return p >= 1024 && p <= 65535 }

// validURLSafe huruf/angka dan - . _ ~ saja, panjang [min,max].
func validURLSafe(s string, min, max int) bool {
	if len(s) < min || len(s) > max {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

// validChallenge BASE64URL(SHA256(...)) tanpa padding = 43 karakter.
func validChallenge(s string) bool {
	if len(s) != 43 || strings.ContainsAny(s, ".~") {
		return false
	}
	return validURLSafe(s, 43, 43)
}

// cleanDeviceName membuang karakter kontrol dan memotong ke 64 rune.
func cleanDeviceName(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsControl(r) {
			continue
		}
		if n >= 64 {
			break
		}
		b.WriteRune(r)
		n++
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "Perangkat"
	}
	return out
}

// handleDesktopLogin GET /desktop/login — mulai login Google untuk desktop.
func (a *App) handleDesktopLogin(w http.ResponseWriter, r *http.Request) {
	ip := apigateClientIP(r)
	if ok, retry := desktopLoginRate.blocked(ip); ok {
		tooMany(w, retry, "terlalu sering mencoba masuk; coba lagi sebentar")
		return
	}
	desktopLoginRate.hit(ip)

	q := r.URL.Query()
	port, err := strconv.Atoi(q.Get("port"))
	switch {
	case err != nil || !validLoopbackPort(port):
		renderOAuthError(w, "Parameter port tidak sah — mulai ulang dari aplikasi JenderalCode.")
		return
	case !validURLSafe(q.Get("state"), 16, 128):
		renderOAuthError(w, "Parameter state tidak sah — mulai ulang dari aplikasi JenderalCode.")
		return
	case q.Get("code_challenge_method") != "S256" || !validChallenge(q.Get("code_challenge")):
		renderOAuthError(w, "Parameter PKCE tidak sah (hanya S256) — mulai ulang dari aplikasi JenderalCode.")
		return
	}
	clientID, clientSecret := a.googleCreds()
	if clientID == "" || clientSecret == "" {
		renderOAuthError(w, "Login Google belum dikonfigurasi oleh admin.")
		return
	}

	oauthState := randHex(16)
	dl := desktopLogin{
		OAuthState: oauthState, Port: port, State: q.Get("state"),
		Challenge: q.Get("code_challenge"), Device: cleanDeviceName(q.Get("device")),
		Exp: time.Now().Add(desktopLoginTTL).Unix(),
	}
	raw, _ := json.Marshal(dl)
	secure := isSecureRequest(r)
	http.SetCookie(w, &http.Cookie{
		Name: oauthStateCookie, Value: oauthState, Path: "/",
		HttpOnly: true, Secure: secure, MaxAge: int(desktopLoginTTL.Seconds()), SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name: desktopLoginCookie, Value: base64.RawURLEncoding.EncodeToString(raw), Path: "/",
		HttpOnly: true, Secure: secure, MaxAge: int(desktopLoginTTL.Seconds()), SameSite: http.SameSiteLaxMode,
	})
	gq := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {oauthRedirectURI(r)},
		"response_type": {"code"},
		"scope":         {"openid email profile"},
		"state":         {oauthState},
		"prompt":        {"select_account"},
	}
	http.Redirect(w, r, googleAuthURL+"?"+gq.Encode(), http.StatusFound)
}

// desktopLoginFromCookie mengembalikan parameter alur desktop bila cookie
// ada, sah, belum kedaluwarsa, dan terikat ke state OAuth ini; selain itu nil
// (alur web biasa).
func desktopLoginFromCookie(r *http.Request, oauthState string, now time.Time) *desktopLogin {
	ck, err := r.Cookie(desktopLoginCookie)
	if err != nil || ck.Value == "" {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(ck.Value)
	if err != nil {
		return nil
	}
	var dl desktopLogin
	if json.Unmarshal(raw, &dl) != nil {
		return nil
	}
	if dl.OAuthState == "" || subtle.ConstantTimeCompare([]byte(dl.OAuthState), []byte(oauthState)) != 1 {
		return nil
	}
	if now.Unix() > dl.Exp || !validLoopbackPort(dl.Port) || !validURLSafe(dl.State, 16, 128) || !validChallenge(dl.Challenge) {
		return nil
	}
	dl.Device = cleanDeviceName(dl.Device)
	return &dl
}

func clearDesktopLoginCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: desktopLoginCookie, Value: "", Path: "/", MaxAge: -1})
}

func loopbackRedirect(w http.ResponseWriter, r *http.Request, dl *desktopLogin, params url.Values) {
	params.Set("state", dl.State)
	http.Redirect(w, r, fmt.Sprintf("http://127.0.0.1:%d/callback?%s", dl.Port, params.Encode()), http.StatusFound)
}

func loopbackError(w http.ResponseWriter, r *http.Request, dl *desktopLogin, code, desc string) {
	loopbackRedirect(w, r, dl, url.Values{"error": {code}, "error_description": {desc}})
}

// finishDesktopLogin bagian callback Google untuk alur desktop: semua email
// Google terverifikasi diterima; email baru → member prabayar.
func (a *App) finishDesktopLogin(w http.ResponseWriter, r *http.Request, dl *desktopLogin) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		if e != "access_denied" {
			e = "server_error"
		}
		loopbackError(w, r, dl, e, "Login Google dibatalkan atau gagal.")
		return
	}
	code := q.Get("code")
	if code == "" {
		loopbackError(w, r, dl, "server_error", "Google tidak mengirimkan kode otorisasi.")
		return
	}
	prof, msg := googleProfileFetcher(a, r, code)
	if prof == nil {
		loopbackError(w, r, dl, "server_error", msg)
		return
	}
	if !prof.EmailVerified {
		loopbackError(w, r, dl, "email_not_verified", "Email Google Anda belum terverifikasi.")
		return
	}
	u, err := a.st.GetUserByEmail(prof.Email)
	if err != nil {
		u, err = a.st.CreatePrepaidUser(prof.Email, prof.Name)
		if err != nil {
			// mungkin dibuat bersamaan oleh request lain
			if u2, err2 := a.st.GetUserByEmail(prof.Email); err2 == nil {
				u, err = u2, nil
			}
		}
		if err != nil {
			slog.Error("membuat akun cloud gagal", "err", err)
			loopbackError(w, r, dl, "server_error", "Gagal menyiapkan akun.")
			return
		}
		_ = a.st.Audit(u.ID, "auth.desktop.create", "users/"+fmtInt(u.ID), nil, map[string]string{"email": prof.Email, "billing": u.Billing})
	} else if u.Name == "" && prof.Name != "" {
		_ = a.st.SetUserName(u.ID, prof.Name)
	}
	if u.Status != "active" {
		loopbackError(w, r, dl, "account_disabled", "Akun Anda dinonaktifkan — hubungi admin.")
		return
	}
	authCode, err := crypto.NewToken()
	if err != nil {
		loopbackError(w, r, dl, "server_error", "Gagal membuat kode otorisasi.")
		return
	}
	if err := a.st.CreateDesktopAuthCode(crypto.HashToken(authCode), u.ID, dl.Challenge, dl.Device, time.Now().Add(desktopCodeTTL)); err != nil {
		loopbackError(w, r, dl, "server_error", "Gagal menyimpan kode otorisasi.")
		return
	}
	_ = a.st.Audit(u.ID, "auth.login.desktop", "users/"+fmtInt(u.ID), nil, map[string]string{"email": prof.Email, "device": dl.Device})
	loopbackRedirect(w, r, dl, url.Values{"code": {authCode}})
}

// ---- API desktop ----

func desktopError(w http.ResponseWriter, status int, code, msg string) {
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "60")
	}
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

// pkceS256 BASE64URL(SHA256(verifier)) tanpa padding.
func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// handleDesktopToken POST /api/desktop/token — tukar kode + verifier.
func (a *App) handleDesktopToken(w http.ResponseWriter, r *http.Request) {
	ip := apigateClientIP(r)
	if ok, _ := desktopTokenRate.blocked(ip); ok {
		desktopError(w, http.StatusTooManyRequests, "rate_limited", "terlalu banyak percobaan; coba lagi sebentar")
		return
	}
	desktopTokenRate.hit(ip)
	var req struct {
		Code         string `json:"code"`
		CodeVerifier string `json:"code_verifier"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		desktopError(w, http.StatusBadRequest, "invalid_request", "body JSON tidak sah")
		return
	}
	if req.Code == "" || req.CodeVerifier == "" {
		desktopError(w, http.StatusBadRequest, "invalid_request", "code dan code_verifier wajib")
		return
	}
	invalid := func() {
		desktopError(w, http.StatusBadRequest, "invalid_grant", "kode tidak dikenal, sudah dipakai, kedaluwarsa, atau verifier tidak cocok")
	}
	// kode dihanguskan dulu (sekali pakai) — verifier salah tetap membakar kode
	c, err := a.st.ConsumeDesktopAuthCode(crypto.HashToken(req.Code), time.Now())
	if err != nil {
		invalid()
		return
	}
	if !validURLSafe(req.CodeVerifier, 43, 128) ||
		subtle.ConstantTimeCompare([]byte(pkceS256(req.CodeVerifier)), []byte(c.CodeChallenge)) != 1 {
		invalid()
		return
	}
	u, err := a.st.GetUser(c.UserID)
	if err != nil || u.Status != "active" {
		invalid()
		return
	}
	plain, hash, err := crypto.NewAPIKey()
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal membuat token")
		return
	}
	// User standard (akun dashboard) hanya mendapat model Cloud lewat token
	// desktop: kuncinya di dashboard bisa dibatasi/dicabut admin, dan login
	// desktop tidak boleh menjadi jalan pintas ke semua model.
	var models []string
	if u.Billing != store.BillingPrepaid {
		models = cloudFreeModels
	}
	a.pruneDeviceKeys(u.ID)
	k, err := a.st.CreateDeviceKey(u.ID, desktopKeyPrefix+c.DeviceName, plain, hash, models...)
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal membuat token")
		return
	}
	_ = a.st.Audit(u.ID, "key.desktop.create", "keys/"+fmtInt(k.ID), nil, map[string]string{"name": k.Name})
	acct, err := a.desktopAccount(u, time.Now())
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal memuat akun")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"token": plain, "account": acct})
}

// desktopAuth membungkus handler /api/desktop/*: wajib token perangkat
// (API key kind=desktop, belum dicabut, pemilik aktif).
func (a *App) desktopAuth(next func(http.ResponseWriter, *http.Request, *apigate.AuthContext)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ac, apiErr := a.gate.Authenticate(r)
		if apiErr != nil || ac.Key.Kind != store.KeyKindDesktop {
			desktopError(w, http.StatusUnauthorized, "unauthorized", "token perangkat tidak sah atau sudah dicabut")
			return
		}
		// data user terbaru (cache gate bisa tertinggal ≤30 dtk)
		if u, err := a.st.GetUser(ac.User.ID); err == nil {
			ac = &apigate.AuthContext{User: u, Key: ac.Key}
		}
		next(w, r, ac)
	}
}

type passView struct {
	ID            int64    `json:"id"`
	PlanCode      string   `json:"plan_code"`
	PlanName      string   `json:"plan_name"`
	RequestsTotal int      `json:"requests_total"`
	RequestsUsed  int      `json:"requests_used"`
	Models        []string `json:"models"`
	StartsAt      string   `json:"starts_at"`
	ExpiresAt     string   `json:"expires_at"`
	Exhausted     bool     `json:"exhausted"`
	// WindowHours > 0: requests_total/requests_used berlaku per jendela
	// sekian jam; WindowResetsAt = kapan jatah penuh lagi (null bila
	// jendela belum berjalan).
	WindowHours    int     `json:"window_hours"`
	WindowResetsAt *string `json:"window_resets_at"`
	Free           bool    `json:"free"`
}

// desktopAccount objek Account (spesifikasi §3) — tanpa batas biaya.
func (a *App) desktopAccount(u *store.User, now time.Time) (map[string]any, error) {
	a.ensureFreePass(u, now)
	passes, err := a.st.ActivePasses(u.ID, now)
	if err != nil {
		return nil, err
	}
	views := make([]passView, 0, len(passes))
	left := 0
	var latest string
	for _, p := range passes {
		v := passView{
			ID: p.ID, PlanCode: p.PlanCode, PlanName: p.PlanName,
			RequestsTotal: p.RequestsTotal, RequestsUsed: p.RequestsUsed, Models: p.Models,
			StartsAt: p.StartsAt, ExpiresAt: p.ExpiresAt, Exhausted: p.CostExhausted(),
			WindowHours: p.WindowHours, Free: p.IsFreePass(),
		}
		if end := p.WindowEndsAt(); !end.IsZero() {
			t := store.BillingTime(end)
			v.WindowResetsAt = &t
		}
		if v.Free && p.WindowHours > 0 {
			// Pass free tidak kedaluwarsa; klien lama menampilkan
			// expires_at sebagai "berlaku sampai", jadi isi dengan akhir
			// jendela (atau jendela yang akan dimulai sekarang).
			if v.WindowResetsAt != nil {
				v.ExpiresAt = *v.WindowResetsAt
			} else {
				v.ExpiresAt = store.BillingTime(now.Add(time.Duration(p.WindowHours) * time.Hour))
			}
		}
		views = append(views, v)
		left += p.RequestsLeft()
		if !v.Free && p.ExpiresAt > latest {
			latest = p.ExpiresAt
		}
	}
	var expires any
	if latest != "" {
		expires = latest
	}
	billing := u.Billing
	if billing == "" {
		billing = store.BillingStandard
	}
	return map[string]any{
		"user":          map[string]any{"id": u.ID, "email": u.Email, "name": u.Name, "billing": billing},
		"passes":        views,
		"requests_left": left,
		"expires_at":    expires,
	}, nil
}

func (a *App) handleDesktopAccount(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	acct, err := a.desktopAccount(ac.User, time.Now())
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal memuat akun")
		return
	}
	writeJSON(w, http.StatusOK, acct)
}

// handleDesktopUsage GET /api/desktop/usage — riwayat pemakaian bulan ini
// (per hari dan per model, tanpa biaya).
func (a *App) handleDesktopUsage(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	m, err := usage.UserMonth(a.st, ac.User.ID, time.Now())
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal memuat pemakaian")
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (a *App) handleDesktopPlans(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	plans, err := a.st.ListActivePlans()
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal memuat paket")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plans": plans})
}

// orderView bentuk Order untuk klien; qris hanya untuk detail satu order.
func orderView(o *store.Order, withQRIS bool) map[string]any {
	v := map[string]any{
		"id":          o.ID,
		"plan_code":   o.PlanCode,
		"amount_idr":  o.AmountIDR,
		"status":      o.Status,
		"payment_url": o.PaymentURL,
		"expires_at":  o.ExpiresAt,
		"created_at":  o.CreatedAt,
		"paid_at":     nil,
	}
	if o.PaidAt != "" {
		v["paid_at"] = o.PaidAt
	}
	if withQRIS {
		v["qris"] = o.QRIS
	}
	return v
}

// handleDesktopCreateOrder POST /api/desktop/orders.
func (a *App) handleDesktopCreateOrder(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	rlKey := "u" + fmtInt(ac.User.ID)
	if ok, _ := desktopOrderRate.blocked(rlKey); ok {
		desktopError(w, http.StatusTooManyRequests, "rate_limited", "terlalu sering membuat order; coba lagi sebentar")
		return
	}
	desktopOrderRate.hit(rlKey)
	var req struct {
		PlanCode string `json:"plan_code"`
	}
	if err := decodeBody(w, r, &req); err != nil || strings.TrimSpace(req.PlanCode) == "" {
		desktopError(w, http.StatusBadRequest, "invalid_request", "plan_code wajib")
		return
	}
	if ac.User.Billing != store.BillingPrepaid && !isUnsoedUser(ac.User) {
		// pass hanya dipakai akun prabayar dan (untuk model Cloud) akun
		// Unsoed — jangan menerima uang sia-sia
		desktopError(w, http.StatusConflict, "plan_unavailable", "paket hanya tersedia untuk akun JenderalCode Cloud (prabayar)")
		return
	}
	plan, err := a.st.GetPlanByCode(strings.TrimSpace(req.PlanCode))
	if err != nil || !plan.Active {
		desktopError(w, http.StatusConflict, "plan_unavailable", "paket tidak tersedia")
		return
	}
	cfg := a.sumopodConfig()
	// Tanpa webhook secret pembayaran tidak akan pernah terverifikasi: user
	// sudah membayar tapi paketnya tidak aktif. Jangan terima order dulu.
	if cfg.APIKey == "" || cfg.WebhookSecret == "" {
		desktopError(w, http.StatusServiceUnavailable, "payment_unavailable", "pembayaran belum dikonfigurasi")
		return
	}
	now := time.Now()
	// Satu paket berbayar sekaligus: selama pass berbayar masih berlaku (pass
	// berjendela selalu terisi lagi; pass tanpa jendela sampai jatahnya habis)
	// order baru ditolak.
	if passes, err := a.st.ActivePasses(ac.User.ID, now); err == nil {
		if p := activePaidPass(passes); p != nil {
			desktopError(w, http.StatusConflict, "plan_active",
				"paket "+p.PlanName+" masih aktif sampai "+
					store.ParseBillingTime(p.ExpiresAt).In(time.FixedZone("WIB", 7*3600)).Format("2 Jan 2006 15:04")+
					" WIB; paket baru bisa dibeli setelah berakhir")
			return
		}
	}
	// Order yang belum dibayar untuk paket yang sama dipakai lagi, supaya
	// user tidak membayar dua QR berbeda.
	if pending := a.reusablePendingOrder(ac.User.ID, plan.Code, now); pending != nil {
		writeJSON(w, http.StatusOK, map[string]any{"order": orderView(pending, true)})
		return
	}
	o, err := a.st.CreatePendingOrder(ac.User.ID, plan, now, defaultPaymentTTL, maxPendingOrders)
	if err != nil {
		slog.Error("membuat order gagal", "err", err)
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal membuat order")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	pay, err := newSumopodClient(cfg).CreatePayment(ctx, o.ID, o.AmountIDR)
	if err != nil {
		slog.Error("SumoPod: membuat pembayaran gagal", "order", o.ID, "err", err)
		_, _ = a.st.SetOrderStatusFromPending(o.ID, store.OrderFailed)
		desktopError(w, http.StatusServiceUnavailable, "payment_unavailable", "gateway pembayaran sedang bermasalah; coba lagi nanti")
		return
	}
	if pay.PaymentCode == "" && pay.PaymentURL != "" {
		checkoutAttemptAllowed(o.ID, now)
		if code, err := checkoutQRIS(ctx, pay.PaymentURL); err == nil {
			pay.PaymentCode = code
		} else {
			slog.Warn("SumoPod: QRIS dari halaman checkout gagal dibaca", "order", o.ID, "err", err)
		}
	}
	exp := pay.ExpiresAt
	if exp.IsZero() || exp.Before(now) {
		exp = now.Add(defaultPaymentTTL)
	}
	// QR SumoPod berlaku 24 jam; order di sini cukup sampai PendingOrderMaxAge
	if limit := now.Add(store.PendingOrderMaxAge); exp.After(limit) {
		exp = limit
	}
	if err := a.st.SetOrderPayment(o.ID, pay.ID, pay.PaymentCode, pay.PaymentURL, exp); err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal menyimpan order")
		return
	}
	o, _ = a.st.GetOrder(o.ID)
	_ = a.st.Audit(ac.User.ID, "billing.order.create", "orders/"+o.ID, nil, map[string]any{"plan": plan.Code, "amount": o.AmountIDR})
	writeJSON(w, http.StatusCreated, map[string]any{"order": orderView(o, true)})
}

// activePaidPass pass berbayar yang masih berlaku dan masih bisa dipakai.
func activePaidPass(passes []*store.Pass) *store.Pass {
	for _, p := range passes {
		if p.IsFreePass() {
			continue
		}
		if p.WindowHours > 0 || p.RequestsLeft() > 0 {
			return p
		}
	}
	return nil
}

// reusablePendingOrder order pending user untuk paket yang sama yang masih
// berlaku cukup lama (≥ 10 menit) dan sudah punya pembayaran.
func (a *App) reusablePendingOrder(userID int64, planCode string, now time.Time) *store.Order {
	orders, err := a.st.ListOrdersByUser(userID, desktopOrderList)
	if err != nil {
		return nil
	}
	for _, o := range orders {
		if o.Status != store.OrderPending || o.PlanCode != planCode || o.PaymentURL == "" && o.QRIS == "" {
			continue
		}
		if store.ParseBillingTime(o.ExpiresAt).After(now.Add(10 * time.Minute)) {
			return o
		}
	}
	return nil
}

func (a *App) handleDesktopListOrders(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	_, _ = a.st.ExpirePendingOrders(time.Now())
	orders, err := a.st.ListOrdersByUser(ac.User.ID, desktopOrderList)
	if err != nil {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal memuat order")
		return
	}
	out := make([]map[string]any, 0, len(orders))
	for _, o := range orders {
		out = append(out, orderView(o, false))
	}
	writeJSON(w, http.StatusOK, map[string]any{"orders": out})
}

func (a *App) handleDesktopGetOrder(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	o, err := a.st.GetOrder(r.PathValue("id"))
	if err != nil || o.UserID != ac.User.ID {
		desktopError(w, http.StatusNotFound, "not_found", "order tidak ditemukan")
		return
	}
	if o.Status == store.OrderPending {
		now := time.Now()
		if !store.ParseBillingTime(o.ExpiresAt).After(now) {
			if _, err := a.st.SetOrderStatusFromPending(o.ID, store.OrderExpired); err == nil {
				o, _ = a.st.GetOrder(o.ID)
			}
		}
		if o.Status == store.OrderPending && o.QRIS == "" && o.PaymentURL != "" && checkoutAttemptAllowed(o.ID, now) {
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			code, err := checkoutQRIS(ctx, o.PaymentURL)
			cancel()
			if err == nil && a.st.SetOrderQRIS(o.ID, code) == nil {
				o, _ = a.st.GetOrder(o.ID)
			} else if err != nil {
				slog.Warn("SumoPod: QRIS dari halaman checkout gagal dibaca", "order", o.ID, "err", err)
			}
		}
		// TODO(sumopod-status): spesifikasi mengizinkan router menanyakan
		// status ke SumoPod bila belum ada webhook untuk order pending yang
		// berumur > 30 dtk. Endpoint status SumoPod belum terdokumentasi
		// (docs.sumopod.com hanya menyebut create + webhook), jadi sengaja
		// belum diimplementasikan — status hanya berubah lewat webhook.
	}
	writeJSON(w, http.StatusOK, map[string]any{"order": orderView(o, true)})
}

// handleDesktopLogout POST /api/desktop/logout — cabut token pemanggil.
func (a *App) handleDesktopLogout(w http.ResponseWriter, r *http.Request, ac *apigate.AuthContext) {
	if err := a.st.RevokeAPIKey(ac.Key.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		desktopError(w, http.StatusInternalServerError, "server_error", "gagal mencabut token")
		return
	}
	a.gate.InvalidateKey(ac.Key.KeyHash)
	_ = a.st.Audit(ac.User.ID, "key.desktop.revoke", "keys/"+fmtInt(ac.Key.ID), nil, nil)
	w.WriteHeader(http.StatusNoContent)
}

// pruneDeviceKeys mencabut token desktop aktif tertua sehingga setelah login
// ini user punya paling banyak store.MaxDeviceKeys.
func (a *App) pruneDeviceKeys(userID int64) {
	keys, err := a.st.ListKeysByUser(userID)
	if err != nil {
		return
	}
	var active []*store.APIKey
	for _, k := range keys {
		if k.Kind == store.KeyKindDesktop && k.RevokedAt == "" {
			active = append(active, k)
		}
	}
	sort.Slice(active, func(i, j int) bool { return active[i].ID > active[j].ID })
	for i, k := range active {
		if i < store.MaxDeviceKeys-1 {
			continue
		}
		if err := a.st.RevokeAPIKey(k.ID); err == nil {
			a.gate.InvalidateKey(k.KeyHash)
			_ = a.st.Audit(userID, "key.desktop.revoke", "keys/"+fmtInt(k.ID), nil, map[string]string{"reason": "too many devices"})
		}
	}
}
