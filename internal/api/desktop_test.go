package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jenderal/jenderalrouter/internal/crypto"
	"github.com/jenderal/jenderalrouter/internal/store"
	"github.com/jenderal/jenderalrouter/internal/websearch"
)

// ---- utilitas ----

// fakeGoogle mengganti penukaran code Google selama test.
func fakeGoogle(t *testing.T, prof *googleProfile) {
	t.Helper()
	old := googleProfileFetcher
	googleProfileFetcher = func(*App, *http.Request, string) (*googleProfile, string) {
		if prof == nil {
			return nil, "gagal"
		}
		cp := *prof
		return &cp, ""
	}
	t.Cleanup(func() { googleProfileFetcher = old })
}

func setGoogleCreds(t *testing.T, st *store.Store) {
	t.Helper()
	_ = st.SetSetting("google_oauth_client_id", "client-id-uji")
	_ = st.SetSetting("google_oauth_client_secret", "client-secret-uji")
}

const testVerifier = "verifier-uji-0123456789-abcdefghijklmnopqrstuvwxyz"

func testChallenge(v string) string { return pkceS256(v) }

// desktopSignIn menjalankan /desktop/login → /google/callback dan
// mengembalikan URL redirect loopback.
func desktopSignIn(t *testing.T, h http.Handler, port int, verifier string) *url.URL {
	t.Helper()
	q := url.Values{
		"port": {strconv.Itoa(port)}, "state": {"desktop-state-1234567890"},
		"code_challenge": {testChallenge(verifier)}, "code_challenge_method": {"S256"},
		"device": {"Laptop Uji\x07"},
	}
	r := httptest.NewRequest("GET", "/desktop/login?"+q.Encode(), nil)
	r.RemoteAddr = "203.0.113.5:4444"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), googleAuthURL) {
		t.Fatalf("desktop/login: %d %s %s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	g, _ := url.Parse(w.Header().Get("Location"))
	if g.Query().Get("prompt") != "select_account" || !strings.HasSuffix(g.Query().Get("redirect_uri"), "/google/callback") {
		t.Fatalf("parameter Google = %v", g.Query())
	}
	oauthState := g.Query().Get("state")

	cb := httptest.NewRequest("GET", "/google/callback?state="+oauthState+"&code=kode-google", nil)
	cb.RemoteAddr = "203.0.113.5:4444"
	for _, c := range w.Result().Cookies() {
		cb.AddCookie(c)
	}
	cw := httptest.NewRecorder()
	h.ServeHTTP(cw, cb)
	if cw.Code != http.StatusFound {
		t.Fatalf("callback: %d %s", cw.Code, cw.Body.String())
	}
	loc, err := url.Parse(cw.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Scheme != "http" || loc.Host != "127.0.0.1:"+strconv.Itoa(port) || loc.Path != "/callback" {
		t.Fatalf("redirect loopback = %s", loc)
	}
	if loc.Query().Get("state") != "desktop-state-1234567890" {
		t.Fatalf("state desktop tidak diteruskan: %s", loc)
	}
	return loc
}

func postToken(t *testing.T, h http.Handler, code, verifier string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"code": code, "code_verifier": verifier})
	return doJSON(t, h, "POST", "/api/desktop/token", "", b)
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var e struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return e.Error.Code
}

// prepaidKey membuat user prabayar + token perangkat.
func prepaidKey(t *testing.T, st *store.Store, email string) (*store.User, string) {
	t.Helper()
	u, err := st.CreatePrepaidUser(email, "Uji")
	if err != nil {
		t.Fatal(err)
	}
	plain, hash, _ := crypto.NewAPIKey()
	if _, err := st.CreateDeviceKey(u.ID, desktopKeyPrefix+"Uji", plain, hash); err != nil {
		t.Fatal(err)
	}
	return u, plain
}

// ---- login desktop + PKCE ----

func TestDesktopLoginValidatesParams(t *testing.T) {
	app, st, _ := appTestEnv(t)
	setGoogleCreds(t, st)
	good := url.Values{
		"port": {"53682"}, "state": {"desktop-state-1234567890"},
		"code_challenge": {testChallenge(testVerifier)}, "code_challenge_method": {"S256"},
	}
	cases := map[string]func(url.Values){
		"port rendah":   func(q url.Values) { q.Set("port", "80") },
		"port besar":    func(q url.Values) { q.Set("port", "70000") },
		"state pendek":  func(q url.Values) { q.Set("state", "pendek") },
		"state aneh":    func(q url.Values) { q.Set("state", "state dengan spasi!!") },
		"metode plain":  func(q url.Values) { q.Set("code_challenge_method", "plain") },
		"challenge bad": func(q url.Values) { q.Set("code_challenge", "abc") },
	}
	for name, mut := range cases {
		q := url.Values{}
		for k, v := range good {
			q[k] = append([]string(nil), v...)
		}
		mut(q)
		w := doJSON(t, app.Handler(), "GET", "/desktop/login?"+q.Encode(), "", nil)
		if w.Code == http.StatusFound {
			t.Errorf("%s: parameter tidak sah diterima", name)
		}
	}
}

func TestDesktopPKCEExchange(t *testing.T) {
	app, st, _ := appTestEnv(t)
	noFreeTier(t, st)
	setGoogleCreds(t, st)
	fakeGoogle(t, &googleProfile{Email: "baru@gmail.com", EmailVerified: true, Name: "Pengguna Baru"})
	h := app.Handler()

	// email non-Unsoed diterima di alur desktop → akun prabayar baru
	loc := desktopSignIn(t, h, 53682, testVerifier)
	code := loc.Query().Get("code")
	if code == "" {
		t.Fatalf("kode tidak ada: %s", loc)
	}
	u, err := st.GetUserByEmail("baru@gmail.com")
	if err != nil || u.Billing != store.BillingPrepaid || u.Role != store.RoleMember || u.Name != "Pengguna Baru" {
		t.Fatalf("user baru = %+v err=%v", u, err)
	}

	// verifier salah → invalid_grant, dan kode hangus
	if w := postToken(t, h, code, testVerifier+"x"); w.Code != 400 || errCode(t, w) != "invalid_grant" {
		t.Fatalf("verifier salah: %d %s", w.Code, w.Body.String())
	}
	if w := postToken(t, h, code, testVerifier); w.Code != 400 || errCode(t, w) != "invalid_grant" {
		t.Fatalf("kode yang sudah dipakai harus ditolak: %d %s", w.Code, w.Body.String())
	}

	// alur baru, verifier benar → token + account
	code = desktopSignIn(t, h, 53682, testVerifier).Query().Get("code")
	w := postToken(t, h, code, testVerifier)
	if w.Code != 200 {
		t.Fatalf("token: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Token   string `json:"token"`
		Account struct {
			User struct {
				Email   string `json:"email"`
				Billing string `json:"billing"`
			} `json:"user"`
			Passes       []any `json:"passes"`
			RequestsLeft int   `json:"requests_left"`
			ExpiresAt    any   `json:"expires_at"`
		} `json:"account"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if !strings.HasPrefix(resp.Token, "jr-") || resp.Account.User.Email != "baru@gmail.com" ||
		resp.Account.User.Billing != "prepaid" || resp.Account.ExpiresAt != nil || resp.Account.Passes == nil {
		t.Fatalf("respons token = %s", w.Body.String())
	}
	keys, _ := st.ListKeysByUser(u.ID)
	if len(keys) != 1 || keys[0].Kind != store.KeyKindDesktop || keys[0].Name != "JenderalCode Desktop · Laptop Uji" {
		t.Fatalf("key perangkat = %+v", keys)
	}
	// pemakaian ulang kode sukses pun ditolak
	if w := postToken(t, h, code, testVerifier); w.Code != 400 || errCode(t, w) != "invalid_grant" {
		t.Fatalf("reuse: %d", w.Code)
	}

	// kode kedaluwarsa
	if err := st.CreateDesktopAuthCode(crypto.HashToken("kode-lama"), u.ID, testChallenge(testVerifier), "X", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if w := postToken(t, h, "kode-lama", testVerifier); w.Code != 400 || errCode(t, w) != "invalid_grant" {
		t.Fatalf("kode kedaluwarsa: %d", w.Code)
	}

	// token dipakai untuk /api/desktop/*, lalu logout mencabutnya
	if w := doJSON(t, h, "GET", "/api/desktop/account", resp.Token, nil); w.Code != 200 {
		t.Fatalf("account: %d %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/api/desktop/logout", resp.Token, nil); w.Code != 204 {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := doJSON(t, h, "GET", "/api/desktop/account", resp.Token, nil); w.Code != 401 || errCode(t, w) != "unauthorized" {
		t.Fatalf("token dicabut harus 401: %d", w.Code)
	}
}

func TestDesktopLoginErrorsRedirectToLoopback(t *testing.T) {
	app, st, _ := appTestEnv(t)
	setGoogleCreds(t, st)
	fakeGoogle(t, &googleProfile{Email: "belum@gmail.com", EmailVerified: false})
	loc := desktopSignIn(t, app.Handler(), 40000, testVerifier)
	if loc.Query().Get("error") != "email_not_verified" || loc.Query().Get("code") != "" {
		t.Fatalf("redirect error = %s", loc)
	}
}

func TestWebGoogleLoginStillUnsoedOnly(t *testing.T) {
	app, st, _ := appTestEnv(t)
	setGoogleCreds(t, st)
	fakeGoogle(t, &googleProfile{Email: "luar@gmail.com", EmailVerified: true})
	r := httptest.NewRequest("GET", "/google/callback?state=abc&code=x", nil)
	r.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: "abc"})
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "unsoed.ac.id") {
		t.Fatalf("web login non-Unsoed harus ditolak: %d", w.Code)
	}
	if _, err := st.GetUserByEmail("luar@gmail.com"); err == nil {
		t.Fatal("web login tidak boleh membuat akun non-Unsoed")
	}
}

func TestDesktopAPIRejectsStandardKey(t *testing.T) {
	app, _, key := appTestEnv(t)
	for _, p := range []string{"/api/desktop/account", "/api/desktop/plans", "/api/desktop/orders"} {
		if w := doJSON(t, app.Handler(), "GET", p, key, nil); w.Code != 401 || errCode(t, w) != "unauthorized" {
			t.Errorf("%s dengan key standard: %d", p, w.Code)
		}
		if w := doJSON(t, app.Handler(), "GET", p, "", nil); w.Code != 401 {
			t.Errorf("%s tanpa token: %d", p, w.Code)
		}
	}
}

func TestDesktopPlansHideCostCap(t *testing.T) {
	app, st, _ := appTestEnv(t)
	_, tok := prepaidKey(t, st, "plans@gmail.com")
	w := doJSON(t, app.Handler(), "GET", "/api/desktop/plans", tok, nil)
	if w.Code != 200 {
		t.Fatalf("plans: %d", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "cost") || strings.Contains(body, "0.45") {
		t.Fatalf("batas biaya bocor: %s", body)
	}
	if !strings.Contains(body, `"code":"monthly-400"`) || !strings.Contains(body, `"price_idr":25000`) ||
		!strings.Contains(body, `"window_hours":5`) || strings.Contains(body, "daily-400") {
		t.Fatalf("plans = %s", body)
	}
}

// ---- metering inferensi ----

func meterEnv(t *testing.T, upstreamStatus *atomic.Int32) (*App, *store.Store, *store.User, string) {
	t.Helper()
	app, st, _ := appTestEnv(t)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s := upstreamStatus.Load(); s != 200 {
			w.WriteHeader(int(s))
			fmt.Fprint(w, `{"error":{"message":"rusak"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"c","model":"mock-model","choices":[{"index":0,"message":{"role":"assistant","content":"Halo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":1000}}`)
	}))
	t.Cleanup(mock.Close)
	seedMockProvider(t, st, "Mock", "mk", mock.URL)
	noFreeTier(t, st)
	u, tok := prepaidKey(t, st, "meter@gmail.com")
	return app, st, u, tok
}

func TestPrepaidInferenceMetering(t *testing.T) {
	var status atomic.Int32
	status.Store(200)
	app, st, u, tok := meterEnv(t, &status)
	h := app.Handler()

	// tanpa pass → 402 bentuk OpenAI
	w := doJSON(t, h, "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", false))
	if w.Code != 402 {
		t.Fatalf("tanpa pass: %d %s", w.Code, w.Body.String())
	}
	var oe struct {
		Error struct{ Type, Code, Message string } `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &oe)
	if oe.Error.Type != "insufficient_quota" || oe.Error.Code != "no_active_pass" || oe.Error.Message == "" {
		t.Fatalf("bentuk 402 OpenAI = %s", w.Body.String())
	}
	// /v1/messages → bentuk Anthropic
	ab, _ := json.Marshal(map[string]any{"model": "mk/mock-model", "max_tokens": 10,
		"messages": []map[string]any{{"role": "user", "content": "Halo"}}})
	w = doJSON(t, h, "POST", "/v1/messages", tok, ab)
	if w.Code != 402 || !strings.Contains(w.Body.String(), `"type":"error"`) || !strings.Contains(w.Body.String(), `"billing_error"`) {
		t.Fatalf("bentuk 402 Anthropic: %d %s", w.Code, w.Body.String())
	}

	now := time.Now()
	// pass untuk model lain → 403 model_not_allowed
	if _, err := st.GrantPass(u.ID, "x", "Lain", 5, 0, []string{"jenderal-model-flash"}, now.Add(-time.Minute), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if w := doJSON(t, h, "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", false)); w.Code != 403 || !strings.Contains(w.Body.String(), "model_not_allowed") {
		t.Fatalf("model di luar pass: %d %s", w.Code, w.Body.String())
	}

	// pass yang mencakup model; harga mock 1.5/6 per 1M → biaya 0.0075
	p, _ := st.GrantPass(u.ID, "daily-400", "Harian 400", 3, 1, []string{"mk/mock-model"}, now.Add(-time.Minute), now.Add(2*time.Hour))
	if w := doJSON(t, h, "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", false)); w.Code != 200 {
		t.Fatalf("dengan pass: %d %s", w.Code, w.Body.String())
	}
	got, _ := st.GetPass(p.ID)
	if got.RequestsUsed != 1 || got.CostUsedUSD < 0.0074 || got.CostUsedUSD > 0.0076 {
		t.Fatalf("pass setelah sukses = %+v", got)
	}

	// upstream gagal → pesanan dikembalikan
	status.Store(500)
	if w := doJSON(t, h, "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", false)); w.Code < 500 {
		t.Fatalf("upstream gagal harus 5xx: %d", w.Code)
	}
	if got, _ := st.GetPass(p.ID); got.RequestsUsed != 1 {
		t.Fatalf("request gagal harus dikembalikan, used = %d", got.RequestsUsed)
	}

	// /v1/models hanya menampilkan model dalam pass aktif
	w = doJSON(t, h, "GET", "/v1/models", tok, nil)
	if !strings.Contains(w.Body.String(), `"mk/mock-model"`) {
		t.Fatalf("models prabayar = %s", w.Body.String())
	}
	_, tok2 := prepaidKey(t, st, "kosong@gmail.com")
	if w := doJSON(t, h, "GET", "/v1/models", tok2, nil); strings.Contains(w.Body.String(), "mk/mock-model") {
		t.Fatalf("user tanpa pass tidak boleh melihat model: %s", w.Body.String())
	}

	// account menampilkan sisa request, tanpa batas biaya
	w = doJSON(t, h, "GET", "/api/desktop/account", tok, nil)
	if !strings.Contains(w.Body.String(), `"requests_left":7`) || strings.Contains(w.Body.String(), "cost") {
		t.Fatalf("account = %s", w.Body.String())
	}
}

func TestPrepaidStreamMetering(t *testing.T) {
	app, st, _ := appTestEnv(t)
	var empty atomic.Bool
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		frames := []string{
			`{"id":"c1","model":"mock-model","choices":[{"index":0,"delta":{"content":"Sa"}}]}`,
			`{"id":"c1","model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`[DONE]`,
		}
		if empty.Load() {
			frames = []string{`[DONE]`}
		}
		for _, d := range frames {
			fmt.Fprintf(w, "data: %s\n\n", d)
			f.Flush()
		}
	}))
	defer mock.Close()
	seedMockProvider(t, st, "Mock", "mk", mock.URL)
	u, tok := prepaidKey(t, st, "stream@gmail.com")
	now := time.Now()
	p, _ := st.GrantPass(u.ID, "t", "Uji", 5, 0, []string{"mk/mock-model"}, now.Add(-time.Minute), now.Add(time.Hour))

	if w := doJSON(t, app.Handler(), "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", true)); w.Code != 200 {
		t.Fatalf("stream: %d", w.Code)
	}
	if got, _ := st.GetPass(p.ID); got.RequestsUsed != 1 {
		t.Fatalf("stream sukses: used = %d", got.RequestsUsed)
	}
	// stream tanpa token apa pun → dikembalikan
	empty.Store(true)
	doJSON(t, app.Handler(), "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", true))
	if got, _ := st.GetPass(p.ID); got.RequestsUsed != 1 {
		t.Fatalf("stream kosong harus dikembalikan: used = %d", got.RequestsUsed)
	}
}

// User standard: tanpa pass tetap jalan dan tabel pass tidak disentuh.
func TestStandardUserUnaffectedByPasses(t *testing.T) {
	app, st, key := appTestEnv(t)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"c","model":"mock-model","choices":[{"index":0,"message":{"role":"assistant","content":"Halo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}))
	defer mock.Close()
	seedMockProvider(t, st, "Mock", "mk", mock.URL)
	if w := doJSON(t, app.Handler(), "POST", "/v1/chat/completions", key, inferBody("mk/mock-model", false)); w.Code != 200 {
		t.Fatalf("user standard: %d %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, app.Handler(), "GET", "/v1/models", key, nil); !strings.Contains(w.Body.String(), "mk/mock-model") {
		t.Fatalf("models standard = %s", w.Body.String())
	}
	var n int
	_ = st.DB.QueryRow(`SELECT COUNT(*) FROM passes`).Scan(&n)
	if n != 0 {
		t.Fatalf("pass tersentuh: %d", n)
	}
}

// ---- SumoPod ----

const testWebhookSecretRaw = "kunci-webhook-uji-32-byte-panjang!!"

func testWebhookSecret() string {
	return "whsec_" + base64.StdEncoding.EncodeToString([]byte(testWebhookSecretRaw))
}

func signSvix(id string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(testWebhookSecretRaw))
	fmt.Fprintf(mac, "%s.%d.", id, ts)
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func setEncrypted(t *testing.T, st *store.Store, k, v string) {
	t.Helper()
	enc, err := st.EncryptSecret(v)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetSetting(k, enc)
}

func TestVerifySvix(t *testing.T) {
	body := []byte(`{"order_id":"JC-1"}`)
	now := time.Now()
	h := http.Header{}
	h.Set("svix-id", "msg_1")
	h.Set("svix-timestamp", strconv.FormatInt(now.Unix(), 10))
	h.Set("svix-signature", "v1,AAAA "+signSvix("msg_1", now.Unix(), body))
	if err := verifySvix(testWebhookSecret(), h, body, now); err != nil {
		t.Fatalf("tanda tangan sah ditolak: %v", err)
	}
	if err := verifySvix(testWebhookSecret(), h, []byte(`{"order_id":"JC-2"}`), now); err == nil {
		t.Fatal("body diubah harus ditolak")
	}
	if err := verifySvix(testWebhookSecret(), h, body, now.Add(6*time.Minute)); err == nil {
		t.Fatal("timestamp basi harus ditolak")
	}
	h.Set("svix-signature", "v2,"+strings.TrimPrefix(signSvix("msg_1", now.Unix(), body), "v1,"))
	if err := verifySvix(testWebhookSecret(), h, body, now); err == nil {
		t.Fatal("versi selain v1 harus ditolak")
	}
}

func postWebhook(t *testing.T, h http.Handler, body []byte, ts int64, sig string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/billing/sumopod/webhook", bytes.NewReader(body))
	r.Header.Set("svix-id", "msg_uji")
	r.Header.Set("svix-timestamp", strconv.FormatInt(ts, 10))
	if sig == "" {
		sig = signSvix("msg_uji", ts, body)
	}
	r.Header.Set("svix-signature", sig)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSumopodWebhookPaidIdempotent(t *testing.T) {
	app, st, _ := appTestEnv(t)
	noFreeTier(t, st)
	setEncrypted(t, st, settingSumopodWebhookSecret, testWebhookSecret())
	u, tok := prepaidKey(t, st, "bayar@gmail.com")
	plan, _ := st.GetPlanByCode("daily-400")
	o, _ := st.CreatePendingOrder(u.ID, plan, time.Now(), 30*time.Minute, 3)
	h := app.Handler()
	now := time.Now().Unix()

	payload := func(amount any) []byte {
		b, _ := json.Marshal(map[string]any{"type": "payment.completed", "data": map[string]any{
			"payment_id": "pay_1", "order_id": o.ID, "amount": amount, "fee": 70, "net_amount": 9930,
			"status": "completed", "paid_at": time.Now().UTC().Format(time.RFC3339)}})
		return b
	}

	// tanda tangan salah / basi → ditolak, tidak ada perubahan
	if w := postWebhook(t, h, payload(10000), now, "v1,"+base64.StdEncoding.EncodeToString([]byte("palsu"))); w.Code != 401 {
		t.Fatalf("tanda tangan palsu: %d", w.Code)
	}
	if w := postWebhook(t, h, payload(10000), now-600, ""); w.Code != 401 {
		t.Fatalf("timestamp basi: %d", w.Code)
	}
	// nominal salah → 200 tapi order tetap pending
	if w := postWebhook(t, h, payload(5000), now, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "amount_mismatch") {
		t.Fatalf("nominal salah: %d %s", w.Code, w.Body.String())
	}
	if got, _ := st.GetOrder(o.ID); got.Status != store.OrderPending {
		t.Fatalf("status setelah nominal salah = %s", got.Status)
	}
	// sah → paid + pass
	if w := postWebhook(t, h, payload(10000), now, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"paid"`) {
		t.Fatalf("webhook sah: %d %s", w.Code, w.Body.String())
	}
	// ulangan → 200 tanpa pass baru
	if w := postWebhook(t, h, payload(10000), now, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "duplicate") {
		t.Fatalf("ulangan: %d %s", w.Code, w.Body.String())
	}
	var n int
	_ = st.DB.QueryRow(`SELECT COUNT(*) FROM passes WHERE user_id = ?`, u.ID).Scan(&n)
	if n != 1 {
		t.Fatalf("jumlah pass = %d, mau 1", n)
	}
	w := doJSON(t, h, "GET", "/api/desktop/orders/"+o.ID, tok, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"paid"`) {
		t.Fatalf("order setelah bayar: %s", w.Body.String())
	}
	w = doJSON(t, h, "GET", "/api/desktop/account", tok, nil)
	if !strings.Contains(w.Body.String(), `"requests_left":400`) {
		t.Fatalf("account setelah bayar: %s", w.Body.String())
	}
	// payment.failed setelah paid tidak mengubah apa pun
	fb, _ := json.Marshal(map[string]any{"type": "payment.failed", "data": map[string]any{"order_id": o.ID, "status": "failed"}})
	postWebhook(t, h, fb, now, "")
	if got, _ := st.GetOrder(o.ID); got.Status != store.OrderPaid {
		t.Fatalf("status = %s", got.Status)
	}
}

func TestSumopodWebhookExpiredFlatPayload(t *testing.T) {
	app, st, _ := appTestEnv(t)
	setEncrypted(t, st, settingSumopodWebhookSecret, testWebhookSecret())
	u, _ := prepaidKey(t, st, "exp@gmail.com")
	plan, _ := st.GetPlanByCode("daily-400")
	o, _ := st.CreatePendingOrder(u.ID, plan, time.Now(), 30*time.Minute, 3)
	// tanpa field type: jenis event diturunkan dari status
	b, _ := json.Marshal(map[string]any{"order_id": o.ID, "amount": 10000, "status": "expired"})
	if w := postWebhook(t, app.Handler(), b, time.Now().Unix(), ""); w.Code != 200 {
		t.Fatalf("webhook expired: %d", w.Code)
	}
	if got, _ := st.GetOrder(o.ID); got.Status != store.OrderExpired {
		t.Fatalf("status = %s", got.Status)
	}
}

func TestSumopodCreatePayment(t *testing.T) {
	for _, wrapped := range []bool{true, false} {
		var gotKey string
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/api/v1/payments" {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			gotKey = r.Header.Get("X-Api-Key")
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &gotBody)
			inner := `{"id":"pay_123","payment_code":"00020101021226QRIS","payment_link_url":"https://pay.example/p/123","expired_at":"2030-01-02T03:04:05Z"}`
			if wrapped {
				fmt.Fprintf(w, `{"success":true,"data":%s}`, inner)
			} else {
				fmt.Fprint(w, inner)
			}
		}))
		c := newSumopodClient(sumopodConfig{BaseURL: srv.URL, APIKey: "kunci-uji"})
		p, err := c.CreatePayment(t.Context(), "JC-20261211-ABCDEF", 10000)
		srv.Close()
		if err != nil {
			t.Fatalf("wrapped=%v: %v", wrapped, err)
		}
		if gotKey != "kunci-uji" || gotBody["order_id"] != "JC-20261211-ABCDEF" || gotBody["amount"] != float64(10000) ||
			gotBody["currency"] != "IDR" || gotBody["payment_method_type_code"] != "QRIS" {
			t.Fatalf("request ke SumoPod = key %q body %v", gotKey, gotBody)
		}
		if p.ID != "pay_123" || p.PaymentCode != "00020101021226QRIS" || p.PaymentURL != "https://pay.example/p/123" ||
			!p.ExpiresAt.Equal(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)) {
			t.Fatalf("wrapped=%v: payment = %+v", wrapped, p)
		}
	}
	// HTTP error → errPaymentGateway
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"message":"unauthorized"}`)
	}))
	defer srv.Close()
	if _, err := newSumopodClient(sumopodConfig{BaseURL: srv.URL, APIKey: "x"}).CreatePayment(t.Context(), "JC-1", 1); err == nil {
		t.Fatal("HTTP 401 harus error")
	}
}

func TestSumopodCreatePaymentNestedQRIS(t *testing.T) {
	qris := "00020101021226670016COM.NOBUBANK.WWW01189360050300000898240214" + "5802ID5909JENDERAL6007JAKARTA6304ABCD"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"data":{"id":"pay_7","payment_code":"","payment_link_url":"https://pay.example/7",
			"payment_method":{"type":"QR_CODE","actions":[{"descriptor":"QR_STRING","value":%q}]}}}`, qris)
	}))
	defer srv.Close()
	p, err := newSumopodClient(sumopodConfig{BaseURL: srv.URL, APIKey: "k"}).CreatePayment(t.Context(), "JC-2", 25000)
	if err != nil {
		t.Fatal(err)
	}
	if p.PaymentCode != qris || p.PaymentURL != "https://pay.example/7" {
		t.Fatalf("payment = %+v", p)
	}
	if got := payloadShape(map[string]any{"a": map[string]any{"b": "xyz"}}, ""); got != "a.b:str(3)" {
		t.Fatalf("shape = %q", got)
	}
}

func TestDesktopCreateOrderFlow(t *testing.T) {
	app, st, _ := appTestEnv(t)
	u, tok := prepaidKey(t, st, "order@gmail.com")
	h := app.Handler()
	body := []byte(`{"plan_code":"monthly-400"}`)

	// gateway belum dikonfigurasi → 503
	if w := doJSON(t, h, "POST", "/api/desktop/orders", tok, body); w.Code != 503 || errCode(t, w) != "payment_unavailable" {
		t.Fatalf("tanpa konfigurasi: %d %s", w.Code, w.Body.String())
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"data":{"id":"pay_9","payment_code":"QRISPAYLOAD","payment_link_url":"https://pay.example/9"}}`)
	}))
	defer srv.Close()
	_ = st.SetSetting(settingSumopodBaseURL, srv.URL)
	setEncrypted(t, st, settingSumopodAPIKey, "kunci-uji")
	// API key saja belum cukup: tanpa webhook secret pembayaran tak bisa diverifikasi
	if w := doJSON(t, h, "POST", "/api/desktop/orders", tok, body); w.Code != 503 || calls.Load() != 0 {
		t.Fatalf("tanpa webhook secret: %d, SumoPod dipanggil %d kali", w.Code, calls.Load())
	}
	setEncrypted(t, st, settingSumopodWebhookSecret, testWebhookSecret())

	if w := doJSON(t, h, "POST", "/api/desktop/orders", tok, []byte(`{"plan_code":"tidak-ada"}`)); w.Code != 409 || errCode(t, w) != "plan_unavailable" {
		t.Fatalf("paket tak dikenal: %d", w.Code)
	}
	w := doJSON(t, h, "POST", "/api/desktop/orders", tok, body)
	if w.Code != 201 {
		t.Fatalf("buat order: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Order map[string]any `json:"order"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	o := resp.Order
	if o["status"] != "pending" || o["qris"] != "QRISPAYLOAD" || o["payment_url"] != "https://pay.example/9" ||
		o["amount_idr"] != float64(25000) || o["paid_at"] != nil || !strings.HasPrefix(o["id"].(string), "JC-") {
		t.Fatalf("order = %v", o)
	}
	// daftar: qris tidak ikut
	w = doJSON(t, h, "GET", "/api/desktop/orders", tok, nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "QRISPAYLOAD") || !strings.Contains(w.Body.String(), o["id"].(string)) {
		t.Fatalf("daftar order = %s", w.Body.String())
	}
	// order milik user lain → 404
	_, tok2 := prepaidKey(t, st, "lain@gmail.com")
	if w := doJSON(t, h, "GET", "/api/desktop/orders/"+o["id"].(string), tok2, nil); w.Code != 404 || errCode(t, w) != "not_found" {
		t.Fatalf("order orang lain: %d", w.Code)
	}
	// akun standard tidak bisa membeli
	_ = st.SetUserBilling(u.ID, store.BillingStandard)
	app.invalidateUserKeys(u.ID)
	if w := doJSON(t, h, "POST", "/api/desktop/orders", tok, body); w.Code != 409 {
		t.Fatalf("akun standard: %d", w.Code)
	}
	if calls.Load() != 1 {
		t.Fatalf("SumoPod dipanggil %d kali", calls.Load())
	}
}

func TestSumopodSettingsEncrypted(t *testing.T) {
	app, st, _ := appTestEnv(t)
	cookie, csrf := loginAs(app, t, "admin@test", "Sandi-Kuat-123")
	b := map[string]string{settingSumopodAPIKey: "rahasia-api", settingSumopodWebhookSecret: testWebhookSecret()}
	if w := dashReq(app, "PUT", "/api/admin/settings", b, cookie, csrf); w.Code != 200 {
		t.Fatalf("put settings: %d %s", w.Code, w.Body.String())
	}
	raw, _ := st.GetSetting(settingSumopodAPIKey)
	if raw == "" || strings.Contains(raw, "rahasia-api") {
		t.Fatalf("api key tidak terenkripsi: %q", raw)
	}
	if cfg := app.sumopodConfig(); cfg.APIKey != "rahasia-api" || cfg.WebhookSecret != testWebhookSecret() || cfg.BaseURL != defaultSumopodBaseURL {
		t.Fatalf("config = %+v", cfg)
	}
	w := dashReq(app, "GET", "/api/admin/settings", nil, cookie, "")
	if strings.Contains(w.Body.String(), "rahasia-api") || !strings.Contains(w.Body.String(), `"sumopod_api_key_set":"true"`) {
		t.Fatalf("GET settings membocorkan secret: %s", w.Body.String())
	}
}

func TestDesktopUsageMonth(t *testing.T) {
	app, st, _ := appTestEnv(t)
	u, tok := prepaidKey(t, st, "usage@gmail.com")
	other, _ := prepaidKey(t, st, "other@gmail.com")
	now := time.Now().UTC()
	ins := func(uid int64, ts time.Time, status int) {
		if _, err := st.DB.Exec(`INSERT INTO request_logs (ts, user_id, requested_model, status, tokens_in, tokens_out, cost_usd) VALUES (?,?,?,?,?,?,?)`,
			ts.Format(time.RFC3339Nano), uid, "jenderal-model-flash", status, 100, 50, 0.123); err != nil {
			t.Fatal(err)
		}
	}
	ins(u.ID, now.Add(-time.Minute), 200)
	ins(u.ID, now.Add(-2*time.Minute), 500)
	ins(u.ID, now.AddDate(0, -2, 0), 200) // bulan lalu: tidak dihitung
	ins(other.ID, now.Add(-time.Minute), 200)

	w := doJSON(t, app.Handler(), "GET", "/api/desktop/usage", tok, nil)
	if w.Code != 200 {
		t.Fatalf("usage: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "cost") {
		t.Fatalf("biaya bocor: %s", w.Body.String())
	}
	var m struct {
		Days []struct {
			Date     string
			Requests int64
		} `json:"days"`
		Models []struct {
			Model    string
			Requests int64
		} `json:"models"`
		Totals struct {
			Requests, Errors, TokensIn int64
		} `json:"totals"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Totals.Requests != 2 || m.Totals.Errors != 1 {
		t.Fatalf("totals = %+v", m.Totals)
	}
	if len(m.Days) == 0 || len(m.Days) > 31 || len(m.Models) != 1 || m.Models[0].Requests != 2 {
		t.Fatalf("days=%d models=%+v", len(m.Days), m.Models)
	}
	if w := doJSON(t, app.Handler(), "GET", "/api/desktop/usage", "", nil); w.Code != 401 {
		t.Fatalf("tanpa token: %d", w.Code)
	}
}

func TestDesktopKeysScopedAndLimited(t *testing.T) {
	app, st, _ := appTestEnv(t)
	noFreeTier(t, st)
	setGoogleCreds(t, st)
	h := app.Handler()

	// akun dashboard (standard) hanya mendapat model Cloud lewat login desktop
	std, err := st.CreateUser("anggota@unsoed.ac.id", "Sandi-Kuat-123", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	fakeGoogle(t, &googleProfile{Email: "anggota@unsoed.ac.id", EmailVerified: true, Name: "A"})
	code := desktopSignIn(t, h, 53682, testVerifier).Query().Get("code")
	if w := postToken(t, h, code, testVerifier); w.Code != 200 {
		t.Fatalf("token standard: %d %s", w.Code, w.Body.String())
	}
	keys, _ := st.ListKeysByUser(std.ID)
	if len(keys) != 1 || keys[0].AllowedModels != strings.Join(cloudFreeModels, ",") {
		t.Fatalf("key desktop standard = %+v", keys)
	}

	// login berulang: paling banyak MaxDeviceKeys token aktif
	fakeGoogle(t, &googleProfile{Email: "banyak@gmail.com", EmailVerified: true, Name: "B"})
	var tokens []string
	for i := 0; i < store.MaxDeviceKeys+2; i++ {
		code := desktopSignIn(t, h, 53682, testVerifier).Query().Get("code")
		w := postToken(t, h, code, testVerifier)
		if w.Code != 200 {
			t.Fatalf("token %d: %d", i, w.Code)
		}
		var r struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		tokens = append(tokens, r.Token)
	}
	u, _ := st.GetUserByEmail("banyak@gmail.com")
	keys, _ = st.ListKeysByUser(u.ID)
	active := 0
	for _, k := range keys {
		if k.RevokedAt == "" {
			active++
		}
	}
	if active != store.MaxDeviceKeys {
		t.Fatalf("token aktif = %d, mau %d", active, store.MaxDeviceKeys)
	}
	if w := doJSON(t, h, "GET", "/api/desktop/account", tokens[0], nil); w.Code != 401 {
		t.Fatalf("token tertua harus dicabut: %d", w.Code)
	}
	if w := doJSON(t, h, "GET", "/api/desktop/account", tokens[len(tokens)-1], nil); w.Code != 200 {
		t.Fatalf("token terbaru: %d", w.Code)
	}
	// /v1/usage/me tidak membawa biaya untuk token desktop
	if w := doJSON(t, h, "GET", "/v1/usage/me", tokens[len(tokens)-1], nil); w.Code != 200 || strings.Contains(w.Body.String(), "cost") {
		t.Fatalf("usage/me: %d %s", w.Code, w.Body.String())
	}
}

func TestWebhookEventIgnoresNonPaymentStatus(t *testing.T) {
	cases := map[string]string{
		`{"type":"refund.completed","data":{"status":"completed"}}`: "refund.completed",
		`{"type":"payment.completed"}`:                              "payment.completed",
		`{"data":{"status":"paid"}}`:                                "payment.completed",
		`{"type":"payment","data":{"status":"expired"}}`:            "payment.expired",
	}
	for body, want := range cases {
		var top map[string]any
		if err := json.Unmarshal([]byte(body), &top); err != nil {
			t.Fatal(err)
		}
		if got := webhookEvent(top, flattenPayload(top)); got != want {
			t.Errorf("%s → %q, mau %q", body, got, want)
		}
	}
}

func TestDesktopOrderReusedThenBlockedWhilePlanActive(t *testing.T) {
	app, st, _ := appTestEnv(t)
	_, tok := prepaidKey(t, st, "sekali@gmail.com")
	h := app.Handler()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		fmt.Fprintf(w, `{"data":{"id":"pay_%d","payment_code":"QRIS%d","payment_link_url":"https://pay.example/%d"}}`, n, n, n)
	}))
	defer srv.Close()
	_ = st.SetSetting(settingSumopodBaseURL, srv.URL)
	setEncrypted(t, st, settingSumopodAPIKey, "kunci-uji")
	setEncrypted(t, st, settingSumopodWebhookSecret, testWebhookSecret())
	body := []byte(`{"plan_code":"monthly-400"}`)

	orderID := func(w *httptest.ResponseRecorder) string {
		var resp struct {
			Order map[string]any `json:"order"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		id, _ := resp.Order["id"].(string)
		return id
	}
	w := doJSON(t, h, "POST", "/api/desktop/orders", tok, body)
	if w.Code != 201 {
		t.Fatalf("order pertama: %d %s", w.Code, w.Body.String())
	}
	first := orderID(w)
	// order kedua sebelum membayar: order yang sama, SumoPod tidak dipanggil lagi
	w = doJSON(t, h, "POST", "/api/desktop/orders", tok, body)
	if w.Code != 200 || orderID(w) != first || calls.Load() != 1 {
		t.Fatalf("order ulang: %d %s (SumoPod %d kali)", w.Code, orderID(w), calls.Load())
	}
	// dibayar → paket aktif → order baru ditolak
	b, _ := json.Marshal(map[string]any{"type": "payment.completed", "data": map[string]any{
		"payment_id": "pay_1", "order_id": first, "amount": 25000, "status": "completed",
		"paid_at": time.Now().UTC().Format(time.RFC3339)}})
	if w := postWebhook(t, h, b, time.Now().Unix(), ""); w.Code != 200 {
		t.Fatalf("webhook: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, "POST", "/api/desktop/orders", tok, body)
	if w.Code != 409 || errCode(t, w) != "plan_active" || calls.Load() != 1 {
		t.Fatalf("paket aktif: %d %s", w.Code, w.Body.String())
	}
}

func TestDesktopSearch(t *testing.T) {
	app, st, key := appTestEnv(t)
	fs := &fakeSearcher{}
	app.search = fs
	_, tok := prepaidKey(t, st, "cari@gmail.com")
	if w := doJSON(t, app.Handler(), "POST", "/api/desktop/search", key, []byte(`{"query":"x"}`)); w.Code != 401 {
		t.Fatalf("key standard: %d", w.Code)
	}
	w := doJSON(t, app.Handler(), "POST", "/api/desktop/search", tok, []byte(`{"query":"  rilis   go  ","count":3}`))
	if w.Code != 200 || fs.got != "rilis go" || !strings.Contains(w.Body.String(), `"url":"https://go.dev/doc/go1.30"`) {
		t.Fatalf("search = %d %s (got %q)", w.Code, w.Body.String(), fs.got)
	}
	if w := doJSON(t, app.Handler(), "POST", "/api/desktop/search", tok, []byte(`{"query":" "}`)); w.Code != 400 {
		t.Fatalf("query kosong: %d", w.Code)
	}
	fs.err = websearch.ErrRateLimited
	if w := doJSON(t, app.Handler(), "POST", "/api/desktop/search", tok, []byte(`{"query":"a"}`)); w.Code != 503 || errCode(t, w) != "search_busy" {
		t.Fatalf("sibuk: %d %s", w.Code, w.Body.String())
	}
	fs.err = nil
	for i := 0; i < desktopSearchLimit; i++ {
		doJSON(t, app.Handler(), "POST", "/api/desktop/search", tok, []byte(`{"query":"a"}`))
	}
	if w := doJSON(t, app.Handler(), "POST", "/api/desktop/search", tok, []byte(`{"query":"a"}`)); w.Code != 429 || errCode(t, w) != "rate_limited" {
		t.Fatalf("batas: %d", w.Code)
	}
}
