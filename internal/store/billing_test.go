package store

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newPrepaidUser(t *testing.T, s *Store, email string) *User {
	t.Helper()
	u, err := s.CreatePrepaidUser(email, "Uji")
	if err != nil {
		t.Fatalf("CreatePrepaidUser: %v", err)
	}
	if u.Billing != BillingPrepaid || u.Role != RoleMember || u.Name != "Uji" {
		t.Fatalf("user prabayar tidak sah: %+v", u)
	}
	return u
}

func TestMigrationSeedsPlansAndDefaults(t *testing.T) {
	s := newTestStore(t)
	old, err := s.GetPlanByCode("daily-400")
	if err != nil || old.Active {
		t.Fatalf("paket harian harus ada tapi tidak dijual: %+v %v", old, err)
	}
	p, err := s.GetPlanByCode("monthly-400")
	if err != nil {
		t.Fatalf("paket bulanan tidak ada: %v", err)
	}
	if p.Name != "Bulanan" || p.PriceIDR != 25000 || p.Requests != 400 || p.DurationHours != 720 || p.WindowHours != 5 ||
		p.CostCapUSD != 0 || !p.Active || len(p.Models) != 1 || p.Models[0] != "jenderal-model-flash" {
		t.Fatalf("paket bulanan = %+v", p)
	}
	plans, _ := s.ListActivePlans()
	if len(plans) != 1 || plans[0].Code != "monthly-400" {
		t.Fatalf("paket dijual = %+v", plans)
	}
	u, err := s.CreateUser("lama@test", "Sandi-Kuat-123", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if u.Billing != BillingStandard {
		t.Errorf("billing default = %q, mau standard", u.Billing)
	}
}

func TestReserveReleaseAndCost(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "meter@test")
	now := time.Now()
	p, err := s.GrantPass(u.ID, "t", "Uji", 2, 0.01, []string{"jenderal-model-flash"}, now.Add(-time.Minute), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"jenderal-model-flash"}

	id, err := s.ReservePassRequest(u.ID, names, now)
	if err != nil || id != p.ID {
		t.Fatalf("reserve 1: id=%d err=%v", id, err)
	}
	// gagal → dikembalikan
	if err := s.ReleasePassRequest(id, now); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetPass(p.ID); got.RequestsUsed != 0 {
		t.Fatalf("setelah release used = %d", got.RequestsUsed)
	}
	// dua request sukses menghabiskan pass
	for i := 0; i < 2; i++ {
		if _, err := s.ReservePassRequest(u.ID, names, now); err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
	}
	if _, err := s.ReservePassRequest(u.ID, names, now); !errors.Is(err, ErrNoActivePass) {
		t.Fatalf("pass habis harus ErrNoActivePass, dapat %v", err)
	}
	// release tidak pernah membuat used negatif
	_ = s.ReleasePassRequest(p.ID, now)
	_ = s.ReleasePassRequest(p.ID, now)
	_ = s.ReleasePassRequest(p.ID, now)
	if got, _ := s.GetPass(p.ID); got.RequestsUsed != 0 {
		t.Fatalf("used = %d, mau 0", got.RequestsUsed)
	}
	// batas biaya: sisa request ada, tapi biaya tercapai → habis
	if err := s.AddPassCost(p.ID, 0.01); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetPass(p.ID)
	if !got.CostExhausted() || got.RequestsLeft() != 0 {
		t.Fatalf("pass harus exhausted: %+v", got)
	}
	if _, err := s.ReservePassRequest(u.ID, names, now); !errors.Is(err, ErrNoActivePass) {
		t.Fatalf("cost cap tercapai harus ErrNoActivePass, dapat %v", err)
	}
}

func TestReserveModelCoverageAndExpiry(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "cover@test")
	now := time.Now()
	if _, err := s.ReservePassRequest(u.ID, []string{"jenderal-model-flash"}, now); !errors.Is(err, ErrNoActivePass) {
		t.Fatalf("tanpa pass harus ErrNoActivePass, dapat %v", err)
	}
	// pass kedaluwarsa tidak dihitung aktif
	if _, err := s.GrantPass(u.ID, "old", "Lama", 10, 0, []string{"jenderal-model-flash"}, now.Add(-48*time.Hour), now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReservePassRequest(u.ID, []string{"jenderal-model-flash"}, now); !errors.Is(err, ErrNoActivePass) {
		t.Fatalf("pass kedaluwarsa harus ErrNoActivePass, dapat %v", err)
	}
	p, err := s.GrantPass(u.ID, "t", "Uji", 10, 0, []string{"jenderal-model-flash"}, now.Add(-time.Minute), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReservePassRequest(u.ID, []string{"mk/lain"}, now); !errors.Is(err, ErrModelNotCovered) {
		t.Fatalf("model lain harus ErrModelNotCovered, dapat %v", err)
	}
	// padanan nama (alias ↔ public_id) diterima
	if id, err := s.ReservePassRequest(u.ID, []string{"prov/flash", "jenderal-model-flash"}, now); err != nil || id != p.ID {
		t.Fatalf("padanan alias: id=%d err=%v", id, err)
	}
	// saat pass lewat waktunya, request ditolak walau sisa masih ada
	if _, err := s.ReservePassRequest(u.ID, []string{"jenderal-model-flash"}, now.Add(2*time.Hour)); !errors.Is(err, ErrNoActivePass) {
		t.Fatalf("setelah expiry harus ErrNoActivePass, dapat %v", err)
	}
}

func TestReserveStacksSoonestExpiryFirst(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "stack@test")
	now := time.Now()
	later, _ := s.GrantPass(u.ID, "t", "B", 5, 0, []string{"jenderal-model-flash"}, now.Add(-time.Minute), now.Add(20*time.Hour))
	sooner, _ := s.GrantPass(u.ID, "t", "A", 2, 0, []string{"jenderal-model-flash"}, now.Add(-time.Minute), now.Add(2*time.Hour))
	names := []string{"jenderal-model-flash"}
	for i, want := range []int64{sooner.ID, sooner.ID, later.ID, later.ID} {
		id, err := s.ReservePassRequest(u.ID, names, now)
		if err != nil || id != want {
			t.Fatalf("reserve %d: id=%d mau %d err=%v", i, id, want, err)
		}
	}
	passes, _ := s.ActivePasses(u.ID, now)
	if len(passes) != 2 || passes[0].ID != sooner.ID {
		t.Fatalf("urutan pass aktif salah: %+v", passes)
	}
}

// Banyak goroutine bersamaan tidak boleh melampaui requests_total.
func TestReserveConcurrentNeverOverspends(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "race@test")
	now := time.Now()
	a, _ := s.GrantPass(u.ID, "t", "A", 25, 0, []string{"jenderal-model-flash"}, now.Add(-time.Minute), now.Add(time.Hour))
	b, _ := s.GrantPass(u.ID, "t", "B", 15, 0, []string{"jenderal-model-flash"}, now.Add(-time.Minute), now.Add(3*time.Hour))

	var ok, denied atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.ReservePassRequest(u.ID, []string{"jenderal-model-flash"}, now)
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrNoActivePass):
				denied.Add(1)
			default:
				t.Errorf("error tak terduga: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 40 || denied.Load() != 160 {
		t.Fatalf("ok=%d denied=%d, mau 40/160", ok.Load(), denied.Load())
	}
	pa, _ := s.GetPass(a.ID)
	pb, _ := s.GetPass(b.ID)
	if pa.RequestsUsed != 25 || pb.RequestsUsed != 15 {
		t.Fatalf("used = %d/%d, mau 25/15", pa.RequestsUsed, pb.RequestsUsed)
	}
}

func TestMarkOrderPaidIdempotentAndAmountCheck(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "order@test")
	plan, _ := s.GetPlanByCode("daily-400")
	now := time.Now()
	o, err := s.CreatePendingOrder(u.ID, plan, now, 30*time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != OrderPending || o.AmountIDR != 10000 || len(o.ID) != len("JC-20261211-8F3K2Q") {
		t.Fatalf("order = %+v", o)
	}
	// nominal salah → ditolak tanpa perubahan
	if _, err := s.MarkOrderPaid(o.ID, 9999, "pay-1", now); !errors.Is(err, ErrAmountMismatch) {
		t.Fatalf("mau ErrAmountMismatch, dapat %v", err)
	}
	if got, _ := s.GetOrder(o.ID); got.Status != OrderPending {
		t.Fatalf("status berubah setelah nominal salah: %s", got.Status)
	}
	changed, err := s.MarkOrderPaid(o.ID, 10000, "pay-1", now)
	if err != nil || !changed {
		t.Fatalf("paid: changed=%v err=%v", changed, err)
	}
	// ulangan: tidak ada pass kedua
	changed, err = s.MarkOrderPaid(o.ID, 10000, "pay-1", now)
	if err != nil || changed {
		t.Fatalf("replay: changed=%v err=%v", changed, err)
	}
	passes, _ := s.ActivePasses(u.ID, now)
	if len(passes) != 1 || passes[0].RequestsTotal != 400 || passes[0].CostCapUSD != 0.45 {
		t.Fatalf("pass = %+v", passes)
	}
	exp := ParseBillingTime(passes[0].ExpiresAt).Sub(ParseBillingTime(passes[0].StartsAt))
	if exp != 24*time.Hour {
		t.Fatalf("durasi pass = %v", exp)
	}
	got, _ := s.GetOrder(o.ID)
	if got.Status != OrderPaid || got.PaidAt == "" || !got.PassID.Valid || got.GatewayPaymentID != "pay-1" {
		t.Fatalf("order setelah paid = %+v", got)
	}
	// failed/expired tidak menimpa order yang sudah paid
	if changed, _ := s.SetOrderStatusFromPending(o.ID, OrderFailed); changed {
		t.Fatal("order paid tidak boleh jadi failed")
	}
}

func TestPendingOrderLimitAndExpiry(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "limit@test")
	plan, _ := s.GetPlanByCode("daily-400")
	now := time.Now()
	var ids []string
	for i := 0; i < 5; i++ {
		o, err := s.CreatePendingOrder(u.ID, plan, now.Add(time.Duration(i)*time.Second), 30*time.Minute, 3)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, o.ID)
	}
	pending := 0
	orders, _ := s.ListOrdersByUser(u.ID, 20)
	for _, o := range orders {
		if o.Status == OrderPending {
			pending++
		}
	}
	if pending != 3 {
		t.Fatalf("pending = %d, mau 3", pending)
	}
	if o, _ := s.GetOrder(ids[0]); o.Status != OrderExpired {
		t.Fatalf("order tertua harus expired, status %s", o.Status)
	}
	if n, err := s.ExpirePendingOrders(now.Add(time.Hour)); err != nil || n != 3 {
		t.Fatalf("expire: n=%d err=%v", n, err)
	}
	// order yang sudah expired lokal tetap bisa dilunasi (uang sudah masuk)
	if changed, err := s.MarkOrderPaid(ids[0], 10000, "", now); err != nil || !changed {
		t.Fatalf("lunas setelah expired: changed=%v err=%v", changed, err)
	}
}

func TestDesktopAuthCodeSingleUseAndExpiry(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "code@test")
	now := time.Now()
	if err := s.CreateDesktopAuthCode("h1", u.ID, "chal", "Laptop", now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	c, err := s.ConsumeDesktopAuthCode("h1", now)
	if err != nil || c.UserID != u.ID || c.CodeChallenge != "chal" || c.DeviceName != "Laptop" {
		t.Fatalf("consume: %+v %v", c, err)
	}
	if _, err := s.ConsumeDesktopAuthCode("h1", now); !errors.Is(err, ErrCodeInvalid) {
		t.Fatalf("pemakaian ulang harus ditolak, dapat %v", err)
	}
	if err := s.CreateDesktopAuthCode("h2", u.ID, "chal", "Laptop", now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeDesktopAuthCode("h2", now.Add(6*time.Minute)); !errors.Is(err, ErrCodeInvalid) {
		t.Fatalf("kode kedaluwarsa harus ditolak, dapat %v", err)
	}
	if _, err := s.ConsumeDesktopAuthCode("tidak-ada", now); !errors.Is(err, ErrCodeInvalid) {
		t.Fatalf("kode tak dikenal harus ditolak, dapat %v", err)
	}
}

func TestWindowPassResetsAfterWindow(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "jendela@test")
	t0 := time.Now().UTC().Truncate(time.Second)
	if err := s.EnsureFreePass(u.ID, 2, 5, []string{"m"}, t0); err != nil {
		t.Fatal(err)
	}
	reserve := func(at time.Time) error {
		_, err := s.ReservePassRequest(u.ID, []string{"m"}, at)
		return err
	}
	// jendela mulai dari request pertama, bukan dari pembuatan pass
	if err := reserve(t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := reserve(t0.Add(2 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := reserve(t0.Add(3 * time.Hour)); err != ErrNoActivePass {
		t.Fatalf("jatah jendela habis harus ErrNoActivePass, dapat %v", err)
	}
	ps, _ := s.ActivePasses(u.ID, t0.Add(3*time.Hour))
	if len(ps) != 1 || ps[0].RequestsLeft() != 0 || !ps[0].WindowEndsAt().Equal(t0.Add(6*time.Hour)) {
		t.Fatalf("pass di jendela habis = %+v ends=%v", ps, ps[0].WindowEndsAt())
	}
	// setelah 5 jam sejak request pertama: jatah penuh lagi
	ps, _ = s.ActivePasses(u.ID, t0.Add(6*time.Hour))
	if ps[0].RequestsLeft() != 2 || !ps[0].WindowEndsAt().IsZero() {
		t.Fatalf("pass setelah jendela = %+v", ps[0])
	}
	if err := reserve(t0.Add(6 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	ps, _ = s.ActivePasses(u.ID, t0.Add(6*time.Hour))
	if ps[0].RequestsUsed != 1 || !ps[0].WindowEndsAt().Equal(t0.Add(11*time.Hour)) {
		t.Fatalf("jendela baru = %+v", ps[0])
	}
	// request gagal dikembalikan
	if err := s.ReleasePassRequest(ps[0].ID, t0.Add(6*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.GetPass(ps[0].ID); p.RequestsUsed != 0 {
		t.Fatalf("release = %+v", p)
	}
	// request dari jendela lama yang gagal belakangan tidak dikembalikan ke
	// jendela baru (jatah tidak bisa "dibawa" ke jendela berikutnya)
	if err := reserve(t0.Add(6*time.Hour + time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleasePassRequest(ps[0].ID, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.GetPass(ps[0].ID); p.RequestsUsed != 1 {
		t.Fatalf("release dari jendela lama mengubah jendela baru: %+v", p)
	}
}

func TestPaidWindowPassFromOrder(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "bulanan@test")
	plan, _ := s.GetPlanByCode("monthly-400")
	now := time.Now().UTC().Truncate(time.Second)
	o, err := s.CreatePendingOrder(u.ID, plan, now, 15*time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	if o.WindowHours != 5 {
		t.Fatalf("order window = %d", o.WindowHours)
	}
	if _, err := s.MarkOrderPaid(o.ID, 25000, "pay", now); err != nil {
		t.Fatal(err)
	}
	ps, _ := s.ActivePasses(u.ID, now.Add(time.Minute))
	if len(ps) != 1 || ps[0].WindowHours != 5 || ps[0].RequestsTotal != 400 ||
		ps[0].ExpiresAt != BillingTime(now.Add(720*time.Hour)) {
		t.Fatalf("pass bulanan = %+v", ps)
	}
}

// Order pending tidak menumpuk: kedaluwarsa setelah PendingOrderMaxAge walau
// QR berlaku 24 jam, dan order lain user ikut berakhir saat satu dibayar.
func TestPendingOrdersDoNotPileUp(t *testing.T) {
	s := newTestStore(t)
	u := newPrepaidUser(t, s, "pile@test")
	plan, _ := s.GetPlanByCode("daily-400")
	now := time.Now()
	a, err := s.CreatePendingOrder(u.ID, plan, now, 24*time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.CreatePendingOrder(u.ID, plan, now.Add(time.Second), 24*time.Hour, 0)
	c, _ := s.CreatePendingOrder(u.ID, plan, now.Add(2*time.Second), 24*time.Hour, 0)
	if n, _ := s.ExpirePendingOrders(now.Add(30 * time.Minute)); n != 0 {
		t.Fatalf("terlalu cepat kedaluwarsa: %d", n)
	}
	// satu dibayar → yang lain berakhir
	if changed, err := s.MarkOrderPaid(b.ID, b.AmountIDR, "", now); err != nil || !changed {
		t.Fatalf("lunas: %v %v", changed, err)
	}
	for _, id := range []string{a.ID, c.ID} {
		if o, _ := s.GetOrder(id); o.Status != OrderExpired {
			t.Errorf("%s status %s, mau expired", id, o.Status)
		}
	}
	// umur: order 24 jam berakhir setelah PendingOrderMaxAge
	d, _ := s.CreatePendingOrder(u.ID, plan, now, 24*time.Hour, 0)
	if n, _ := s.ExpirePendingOrders(now.Add(PendingOrderMaxAge + time.Minute)); n != 1 {
		t.Fatalf("expire karena umur: n=%d", n)
	}
	if o, _ := s.GetOrder(d.ID); o.Status != OrderExpired {
		t.Fatalf("status %s", o.Status)
	}
}
