package api

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jenderal/jenderalrouter/internal/crypto"
	"github.com/jenderal/jenderalrouter/internal/store"
)

// secondDevice menerbitkan token perangkat kedua untuk user yang sama.
func secondDevice(t *testing.T, st *store.Store, u *store.User) string {
	t.Helper()
	plain, hash, _ := crypto.NewAPIKey()
	if _, err := st.CreateDeviceKey(u.ID, desktopKeyPrefix+"Kedua", plain, hash); err != nil {
		t.Fatal(err)
	}
	return plain
}

// freeTierModelEnv: free tier mencakup model mock agar request sukses.
func freeTierModelEnv(t *testing.T, email string) (*App, *store.Store, *store.User, string) {
	t.Helper()
	var status atomic.Int32
	status.Store(200)
	app, st, _, _ := meterEnv(t, &status)
	_ = st.SetSetting(settingCloudFreeDaily, "")
	saved := cloudFreeModels
	cloudFreeModels = []string{"mk/mock-model"}
	t.Cleanup(func() { cloudFreeModels = saved })
	u, tok := prepaidKey(t, st, email)
	if err := st.SetCloudSingleDevice(true); err != nil {
		t.Fatal(err)
	}
	return app, st, u, tok
}

func TestMultiDeviceAllowedByDefault(t *testing.T) {
	app, st, u, tokA := freeTierModelEnv(t, "multi@gmail.com")
	if err := st.SetCloudSingleDevice(false); err != nil {
		t.Fatal(err)
	}
	h := app.Handler()
	tokB := secondDevice(t, st, u)
	for i, tok := range []string{tokA, tokB, tokA, tokB} {
		if w := doJSON(t, h, "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", false)); w.Code != 200 {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	// jatah tetap satu untuk semua perangkat
	if fp := freePasses(t, st, u.ID, time.Now()); len(fp) != 1 || fp[0].RequestsUsed != 4 {
		t.Fatalf("pass gratis = %+v", fp)
	}
}

func TestDeviceConflictLogsOutSecondDevice(t *testing.T) {
	app, st, u, tokA := freeTierModelEnv(t, "dua@gmail.com")
	h := app.Handler()
	tokB := secondDevice(t, st, u)

	if w := doJSON(t, h, "POST", "/v1/chat/completions", tokA, inferBody("mk/mock-model", false)); w.Code != 200 {
		t.Fatalf("perangkat A: %d %s", w.Code, w.Body.String())
	}
	// B prompt pada waktu yang sama → B dikeluarkan dengan peringatan
	w := doJSON(t, h, "POST", "/v1/chat/completions", tokB, inferBody("mk/mock-model", false))
	if w.Code != 401 || !strings.Contains(w.Body.String(), "device_conflict") || !strings.Contains(w.Body.String(), "lebih dari satu perangkat") {
		t.Fatalf("perangkat B: %d %s", w.Code, w.Body.String())
	}
	// token B dicabut: API desktop menolaknya
	if w := doJSON(t, h, "GET", "/api/desktop/account", tokB, nil); w.Code != 401 {
		t.Fatalf("token B harus dicabut: %d", w.Code)
	}
	// A tetap jalan, dan request B tidak memakai kuota
	if w := doJSON(t, h, "POST", "/v1/chat/completions", tokA, inferBody("mk/mock-model", false)); w.Code != 200 {
		t.Fatalf("perangkat A setelah konflik: %d %s", w.Code, w.Body.String())
	}
	fp := freePasses(t, st, u.ID, time.Now())
	if len(fp) != 1 || fp[0].RequestsUsed != 2 {
		t.Fatalf("pass gratis = %+v", fp)
	}
}

func TestDeviceGuardAllowsSequentialUse(t *testing.T) {
	g := newDeviceGuard()
	now := time.Now()
	if !g.admit(1, 10, now, true) {
		t.Fatal("perangkat pertama ditolak")
	}
	if g.admit(1, 11, now.Add(time.Minute), true) {
		t.Fatal("perangkat kedua dalam jendela harus ditolak")
	}
	// selesai request memperpanjang masa aktif perangkat yang tercatat
	g.touch(1, 10, now.Add(90*time.Second))
	if g.admit(1, 11, now.Add(3*time.Minute), true) {
		t.Fatal("perangkat A masih aktif (touch) tapi B diterima")
	}
	// setelah perangkat lama diam lebih dari jendela, pindah perangkat boleh
	if !g.admit(1, 11, now.Add(90*time.Second+deviceActiveWindow+time.Second), true) {
		t.Fatal("pindah perangkat setelah jeda harus boleh")
	}
	// user lain tidak saling memengaruhi; enforce=false tak pernah menolak
	if !g.admit(2, 20, now, true) || !g.admit(2, 21, now, false) {
		t.Fatal("user lain / enforce=false ditolak")
	}
}

func TestDeviceGuardSkipsPaidAndUnsoed(t *testing.T) {
	// akun dengan pass berbayar tidak terkena
	app, st, u, tokA := freeTierModelEnv(t, "bayar2@gmail.com")
	h := app.Handler()
	now := time.Now()
	if _, err := st.GrantPass(u.ID, "daily-400", "Harian 400", 10, 0, []string{"mk/mock-model"}, now.Add(-time.Minute), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	tokB := secondDevice(t, st, u)
	for _, tok := range []string{tokA, tokB, tokA} {
		if w := doJSON(t, h, "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", false)); w.Code != 200 {
			t.Fatalf("akun berbayar dua perangkat: %d %s", w.Code, w.Body.String())
		}
	}
	// akun Unsoed tidak terkena
	us, tokU1 := prepaidKey(t, st, "mhs@mhs.unsoed.ac.id")
	tokU2 := secondDevice(t, st, us)
	for _, tok := range []string{tokU1, tokU2} {
		if w := doJSON(t, h, "POST", "/v1/chat/completions", tok, inferBody("mk/mock-model", false)); w.Code != 200 {
			t.Fatalf("akun Unsoed dua perangkat: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestUnsoedFreeTierIs200(t *testing.T) {
	app, st, _ := appTestEnv(t)
	for email, want := range map[string]int{"a@unsoed.ac.id": 200, "b@mhs.unsoed.ac.id": 200, "c@gmail.com": 100} {
		u, err := st.CreatePrepaidUser(email, "Uji")
		if err != nil {
			t.Fatal(err)
		}
		app.ensureFreePass(u, time.Now())
		fp := freePasses(t, st, u.ID, time.Now())
		if len(fp) != 1 || fp[0].RequestsTotal != want {
			t.Fatalf("%s: pass gratis = %+v, mau %d", email, fp, want)
		}
	}
	_ = st.SetSetting(settingCloudFreeDailyUnsoed, "250")
	if n := app.cloudFreeDailyRequests("x@unsoed.ac.id"); n != 250 {
		t.Fatalf("setting Unsoed = %d", n)
	}
}
