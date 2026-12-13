package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jenderal/jenderalrouter/internal/crypto"
	"github.com/jenderal/jenderalrouter/internal/store"
	"github.com/jenderal/jenderalrouter/internal/usage"
)

// noFreeTier mematikan free tier agar test berangkat dari "tanpa pass".
func noFreeTier(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.SetSetting(settingCloudFreeDaily, "0"); err != nil {
		t.Fatal(err)
	}
}

func freePasses(t *testing.T, st *store.Store, userID int64, now time.Time) []*store.Pass {
	t.Helper()
	ps, err := st.ActivePasses(userID, now)
	if err != nil {
		t.Fatal(err)
	}
	var out []*store.Pass
	for _, p := range ps {
		if p.PlanCode == store.FreePlanCode {
			out = append(out, p)
		}
	}
	return out
}

func TestFreeWindowPass(t *testing.T) {
	var status atomic.Int32
	status.Store(200)
	app, st, u, tok := meterEnv(t, &status)
	h := app.Handler()
	_ = st.SetSetting(settingCloudFreeDaily, "") // bawaan: 100 per jendela

	// akun memberi satu pass gratis, sekali saja
	for i := 0; i < 3; i++ {
		w := doJSON(t, h, "GET", "/api/desktop/account", tok, nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"requests_left":100`) || strings.Contains(w.Body.String(), "cost") ||
			!strings.Contains(w.Body.String(), `"window_hours":5`) || !strings.Contains(w.Body.String(), `"free":true`) {
			t.Fatalf("account: %d %s", w.Code, w.Body.String())
		}
	}
	now := time.Now()
	fp := freePasses(t, st, u.ID, now)
	if len(fp) != 1 {
		t.Fatalf("pass gratis = %d, mau 1", len(fp))
	}
	p := fp[0]
	if p.RequestsTotal != 100 || p.CostCapUSD != 0 || p.WindowHours != 5 || len(p.Models) != 1 || p.Models[0] != "jenderal-model-flash" {
		t.Fatalf("pass gratis = %+v", p)
	}
	if store.ParseBillingTime(p.ExpiresAt).Before(now.AddDate(10, 0, 0)) {
		t.Fatalf("pass gratis harus tanpa kedaluwarsa: %s", p.ExpiresAt)
	}

	// model di luar free tier tetap ditolak (bukan 402)
	if w := doJSON(t, h, "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", false)); w.Code != 403 {
		t.Fatalf("model di luar free tier: %d %s", w.Code, w.Body.String())
	}

	// setting berubah → jatah pass ikut berubah, tetap satu pass
	_ = st.SetSetting(settingCloudFreeDaily, "150")
	app.ensureFreePass(u, now)
	if got := freePasses(t, st, u.ID, now); len(got) != 1 || got[0].ID != p.ID || got[0].RequestsTotal != 150 {
		t.Fatalf("pass gratis setelah setting = %+v", got)
	}
	// "0" mematikan free tier; menyalakan lagi memulihkan pass yang sama
	_ = st.SetSetting(settingCloudFreeDaily, "0")
	app.ensureFreePass(u, now)
	if got := freePasses(t, st, u.ID, now.Add(time.Second)); len(got) != 0 {
		t.Fatalf("free tier mati tapi pass = %+v", got)
	}
	_ = st.SetSetting(settingCloudFreeDaily, "100")
	app.ensureFreePass(u, now.Add(2*time.Second))
	if got := freePasses(t, st, u.ID, now.Add(3*time.Second)); len(got) != 1 || got[0].ID != p.ID {
		t.Fatalf("free tier nyala lagi: %+v", got)
	}

	// user standard tidak pernah mendapat pass gratis
	std, err := st.CreateUser("std@test", "Sandi-Kuat-123", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	app.ensureFreePass(std, now)
	if got := freePasses(t, st, std.ID, now); len(got) != 0 {
		t.Fatalf("user standard dapat pass gratis: %+v", got)
	}

	// "0" mematikan free tier untuk hari tanpa pass
	noFreeTier(t, st)
	u2, _ := prepaidKey(t, st, "nol@gmail.com")
	app.ensureFreePass(u2, now)
	if got := freePasses(t, st, u2.ID, now); len(got) != 0 {
		t.Fatalf("free tier mati tapi pass dibuat: %+v", got)
	}
}

func TestFreeDailySettingValidated(t *testing.T) {
	app, _, _ := appTestEnv(t)
	cookie, csrf := loginAs(app, t, "admin@test", "Sandi-Kuat-123")
	for _, v := range []string{"-1", "abc", "999999"} {
		if w := dashReq(app, "PUT", "/api/admin/settings", map[string]string{settingCloudFreeDaily: v}, cookie, csrf); w.Code != 400 {
			t.Fatalf("nilai %q harus ditolak: %d %s", v, w.Code, w.Body.String())
		}
	}
	if w := dashReq(app, "PUT", "/api/admin/settings", map[string]string{settingCloudFreeDaily: "50"}, cookie, csrf); w.Code != 200 {
		t.Fatalf("nilai sah ditolak: %d %s", w.Code, w.Body.String())
	}
	if n := app.cloudFreeDailyRequests("x@gmail.com"); n != 50 {
		t.Fatalf("setting tidak terbaca: %d", n)
	}
}

// Akun Unsoed (billing standard): model Cloud dihitung di pass (gratis per
// 5 jam + paket), model lain tetap memakai kuota harian.
func TestUnsoedCloudModelUsesPass(t *testing.T) {
	app, st, _ := appTestEnv(t)
	h := app.Handler()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"c","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Halo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
	}))
	defer mock.Close()
	p := seedMockProvider(t, st, "Mock", "mk", mock.URL)
	if _, err := st.CreateModel(p.ID, "flash-model", "jenderal-model-flash", "Flash", 0, 0, 100000, store.ModelCap{}, true); err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser("mhs@mhs.unsoed.ac.id", "Sandi-Kuat-123", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateUser("lain@example.com", "Sandi-Kuat-123", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetDefaultQuota(store.DefaultQuota{"5h": {RequestLimit: 5}}); err != nil {
		t.Fatal(err)
	}
	// akun Unsoed memakai batas 5 jam sendiri pada kuota default
	if err := st.SetUnsoed5hRequests(2); err != nil {
		t.Fatal(err)
	}
	if q, _ := st.GetQuota("user", u.ID, "5h"); q == nil || q.RequestLimit != 2 {
		t.Fatalf("kuota 5 jam Unsoed = %+v", q)
	}
	if q, _ := st.GetQuota("user", other.ID, "5h"); q == nil || q.RequestLimit != 5 {
		t.Fatalf("kuota 5 jam akun lain = %+v", q)
	}
	_ = st.SetSetting(settingCloudFreeDailyUnsoed, "3")
	plain, hash, _ := crypto.NewAPIKey()
	if _, err := st.CreateAPIKey(u.ID, "uji", plain, hash, "", "", "", 0, 0, ""); err != nil {
		t.Fatal(err)
	}

	// 3 request model Cloud (lewat alias) memakai pass gratis, bukan kuota harian
	for i := 0; i < 3; i++ {
		if w := doJSON(t, h, "POST", "/v1/chat/completions", plain, inferBody("jenderal-model-flash", false)); w.Code != 200 {
			t.Fatalf("flash #%d: %d %s", i+1, w.Code, w.Body.String())
		}
	}
	w := doJSON(t, h, "POST", "/v1/chat/completions", plain, inferBody("jenderal-model-flash", false))
	if w.Code != 402 || errCode(t, w) != "no_active_pass" || !strings.Contains(w.Body.String(), "Rp25.000") ||
		!strings.Contains(w.Body.String(), "3 request per 5 jam") {
		t.Fatalf("jatah habis: %d %s", w.Code, w.Body.String())
	}
	// kuota harian (2) masih utuh untuk model lain, lalu habis seperti biasa
	for i := 0; i < 2; i++ {
		if w := doJSON(t, h, "POST", "/v1/chat/completions", plain, inferBody("mk/mock-model", false)); w.Code != 200 {
			t.Fatalf("model lain #%d: %d %s", i+1, w.Code, w.Body.String())
		}
	}
	// pencatatan pemakaian asinkron: tunggu kuota terhitung
	for deadline := time.Now().Add(5 * time.Second); usage.QuotaCheck(st, u.ID, 0).OK && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if w := doJSON(t, h, "POST", "/v1/chat/completions", plain, inferBody("mk/mock-model", false)); w.Code != 429 {
		t.Fatalf("kuota harian model lain: %d %s", w.Code, w.Body.String())
	}
	if fp := freePasses(t, st, u.ID, time.Now()); len(fp) != 1 || fp[0].RequestsUsed != 3 {
		t.Fatalf("pass gratis Unsoed = %+v", fp)
	}

	// ringkasan untuk dashboard/chat/API
	cv := app.meCloudView(u, time.Now())
	if cv == nil || cv["free_requests"] != 3 || cv["requests_left"] != 0 || cv["other_models_use_quota"] != true ||
		cv["plan"] == nil || cv["paid"] != nil {
		t.Fatalf("meCloudView = %+v", cv)
	}
	if other, _ := st.CreateUser("lain@gmail.com", "Sandi-Kuat-123", store.RoleMember); app.meCloudView(other, time.Now()) != nil {
		t.Fatal("akun standard non-Unsoed tidak punya ringkasan Cloud")
	}

	// akun Unsoed boleh membeli paket (lolos cek billing; gateway belum diatur)
	dp, dh, _ := crypto.NewAPIKey()
	if _, err := st.CreateDeviceKey(u.ID, desktopKeyPrefix+"Uji", dp, dh, cloudFreeModels...); err != nil {
		t.Fatal(err)
	}
	if w := doJSON(t, h, "POST", "/api/desktop/orders", dp, []byte(`{"plan_code":"monthly-400"}`)); w.Code != 503 || errCode(t, w) != "payment_unavailable" {
		t.Fatalf("order Unsoed: %d %s", w.Code, w.Body.String())
	}
}

// Dengan "aturan Cloud AI untuk semua akun", API key akun non-admin mana pun
// hanya bisa memakai model Cloud, dihitung di pass gratis per 5 jam; admin
// tidak terpengaruh.
func TestCloudRulesAllUsers(t *testing.T) {
	app, st, _ := appTestEnv(t)
	h := app.Handler()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"c","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Halo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
	}))
	defer mock.Close()
	p := seedMockProvider(t, st, "Mock", "mk", mock.URL)
	if _, err := st.CreateModel(p.ID, "flash-model", "jenderal-model-flash", "Flash", 0, 0, 100000, store.ModelCap{}, true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCloudRulesAllUsers(true); err != nil {
		t.Fatal(err)
	}
	_ = st.SetSetting(settingCloudFreeDaily, "2")
	newKey := func(email, role string) (*store.User, string) {
		u, err := st.CreateUser(email, "Sandi-Kuat-123", role)
		if err != nil {
			t.Fatal(err)
		}
		plain, hash, _ := crypto.NewAPIKey()
		if _, err := st.CreateAPIKey(u.ID, "uji", plain, hash, "", "", "", 0, 0, ""); err != nil {
			t.Fatal(err)
		}
		return u, plain
	}
	u, key := newKey("lain@example.com", store.RoleMember)

	if w := doJSON(t, h, "POST", "/v1/chat/completions", key, inferBody("mk/mock-model", false)); w.Code != 403 || errCode(t, w) != "model_not_allowed" {
		t.Fatalf("model lain: %d %s", w.Code, w.Body.String())
	}
	for i := 0; i < 2; i++ {
		if w := doJSON(t, h, "POST", "/v1/chat/completions", key, inferBody("jenderal-model-flash", false)); w.Code != 200 {
			t.Fatalf("flash #%d: %d %s", i+1, w.Code, w.Body.String())
		}
	}
	if w := doJSON(t, h, "POST", "/v1/chat/completions", key, inferBody("jenderal-model-flash", false)); w.Code != 402 || errCode(t, w) != "no_active_pass" {
		t.Fatalf("jatah habis: %d %s", w.Code, w.Body.String())
	}
	w := doJSON(t, h, "GET", "/v1/models", key, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "jenderal-model-flash") || strings.Contains(w.Body.String(), "mock-model") {
		t.Fatalf("/v1/models: %d %s", w.Code, w.Body.String())
	}
	if cv := app.meCloudView(u, time.Now()); cv == nil || cv["other_models_use_quota"] != false || cv["free_requests"] != 2 {
		t.Fatalf("meCloudView = %+v", cv)
	}

	// admin ikut aturan yang sama, dengan jatah admin (bawaan 500)
	admin, adminKey := newKey("boss@example.com", store.RoleAdmin)
	if w := doJSON(t, h, "POST", "/v1/chat/completions", adminKey, inferBody("mk/mock-model", false)); w.Code != 403 {
		t.Fatalf("admin model lain: %d %s", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/v1/chat/completions", adminKey, inferBody("jenderal-model-flash", false)); w.Code != 200 {
		t.Fatalf("admin flash: %d %s", w.Code, w.Body.String())
	}
	if n := app.cloudFreeRequestsFor(admin); n != defaultCloudFreeAdmin {
		t.Fatalf("jatah admin = %d", n)
	}
}

// Jatah khusus per email mengalahkan jatah default/Unsoed.
func TestCloudFreeOverride(t *testing.T) {
	app, st, _ := appTestEnv(t)
	_ = st.SetSetting(settingCloudFreeOverrides, `{"Khusus@Example.com": 500}`)
	if n := app.cloudFreeDailyRequests("khusus@example.com"); n != 500 {
		t.Fatalf("khusus = %d", n)
	}
	if n := app.cloudFreeDailyRequests("lain@example.com"); n != defaultCloudFreeDaily {
		t.Fatalf("lain = %d", n)
	}
	if n := app.cloudFreeDailyRequests("mhs@mhs.unsoed.ac.id"); n != defaultCloudFreeDailyUnsoed {
		t.Fatalf("unsoed = %d", n)
	}
	u, _ := st.CreateUser("khusus@example.com", "Sandi-Kuat-123", store.RoleMember)
	_ = st.SetCloudRulesAllUsers(true)
	if fp := freePasses(t, st, u.ID, time.Now()); len(fp) != 0 {
		t.Fatalf("belum ada pass: %+v", fp)
	}
	app.ensureFreePass(u, time.Now())
	if fp := freePasses(t, st, u.ID, time.Now()); len(fp) != 1 || fp[0].RequestsTotal != 500 {
		t.Fatalf("pass gratis = %+v", fp)
	}
}

// Nama lama model Cloud (irham-model-flash) tetap diterima dan dihitung di
// pass yang sama, juga lewat API key yang hanya mengizinkan nama lama.
func TestLegacyCloudModelName(t *testing.T) {
	app, st, _ := appTestEnv(t)
	h := app.Handler()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"c","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Halo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
	}))
	defer mock.Close()
	p := seedMockProvider(t, st, "Mock", "mk", mock.URL)
	if _, err := st.CreateModel(p.ID, "flash-model", "jenderal-model-flash", "Flash", 0, 0, 100000, store.ModelCap{}, true); err != nil {
		t.Fatal(err)
	}
	_ = st.SetCloudRulesAllUsers(true)
	u, err := st.CreateUser("lama@example.com", "Sandi-Kuat-123", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	plain, hash, _ := crypto.NewAPIKey()
	if _, err := st.CreateAPIKey(u.ID, "uji", plain, hash, "", "", "", 0, 0, ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"irham-model-flash", "jenderal-model-flash"} {
		if w := doJSON(t, h, "POST", "/v1/chat/completions", plain, inferBody(name, false)); w.Code != 200 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if fp := freePasses(t, st, u.ID, time.Now()); len(fp) != 1 || fp[0].RequestsUsed != 2 {
		t.Fatalf("pass gratis = %+v", fp)
	}
}
