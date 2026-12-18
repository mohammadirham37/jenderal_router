package api

import (
	"testing"
	"time"

	"github.com/jenderal/jenderalrouter/internal/store"
)

func TestUserSummariesShowPaidSubscription(t *testing.T) {
	app, st, _ := appTestEnv(t)
	now := time.Now()
	free, _ := st.CreatePrepaidUser("gratis@gmail.com", "Gratis")
	if err := st.EnsureFreePass(free.ID, 100, 5, []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	paid, _ := st.CreatePrepaidUser("bayar@gmail.com", "Bayar")
	if _, err := st.GrantPass(paid.ID, "monthly-400", "Bulanan 400", 400, 0, []string{"m"}, now.Add(-time.Hour), now.Add(30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	old, _ := st.CreatePrepaidUser("lama@gmail.com", "Lama")
	if _, err := st.GrantPass(old.ID, "monthly-400", "Bulanan 400", 400, 0, []string{"m"}, now.Add(-60*24*time.Hour), now.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, o := range []struct {
		id   string
		user int64
		idr  int64
	}{{"JC-1", paid.ID, 50000}, {"JC-2", paid.ID, 50000}, {"JC-3", old.ID, 50000}} {
		if _, err := st.DB.Exec(`INSERT INTO orders (id, user_id, plan_code, requests, duration_hours, amount_idr, status, expires_at, created_at, paid_at)
			VALUES (?, ?, 'monthly-400', 400, 720, ?, 'paid', ?, ?, ?)`, o.id, o.user, o.idr,
			store.BillingTime(now), store.BillingTime(now), store.BillingTime(now)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB.Exec(`INSERT INTO orders (id, user_id, plan_code, requests, duration_hours, amount_idr, status, expires_at, created_at)
		VALUES ('JC-4', ?, 'monthly-400', 400, 720, 50000, 'pending', ?, ?)`, free.ID, store.BillingTime(now), store.BillingTime(now)); err != nil {
		t.Fatal(err)
	}

	sum := app.userSummaries()
	if s := sum[free.ID]; s != nil && (s.PaidPlan != "" || s.PaidOrders != 0) {
		t.Fatalf("free tier dianggap berbayar: %+v", s)
	}
	if s := sum[paid.ID]; s == nil || s.PaidPlan != "Bulanan 400" || s.PaidUntil == "" || s.PaidOrders != 2 || s.PaidIDR != 100000 || s.LastPaidAt == "" {
		t.Fatalf("pelanggan aktif = %+v", s)
	}
	if s := sum[old.ID]; s == nil || s.PaidPlan != "" || s.PaidOrders != 1 {
		t.Fatalf("langganan berakhir = %+v", s)
	}
}
