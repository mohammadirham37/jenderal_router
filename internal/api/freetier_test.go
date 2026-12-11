package api

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jenderal/jenderalrouter/internal/store"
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
	if p.RequestsTotal != 100 || p.CostCapUSD != 0 || p.WindowHours != 5 || len(p.Models) != 1 || p.Models[0] != "irham-model-flash" {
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
