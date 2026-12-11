package api

// Metering pass prabayar (JenderalCode Cloud) di jalur inferensi /v1.
// Hanya untuk user billing=prepaid; user standard tidak tersentuh.
//
// Sebelum diteruskan ke upstream: pesan 1 request pada pass aktif pertama
// yang mencakup model (atomik di store.ReservePassRequest). Setelah selesai:
// sukses → pesanan dipertahankan; gagal → pesanan dikembalikan. Biaya token
// yang benar-benar dihasilkan upstream selalu ditambahkan ke pass (batas
// biaya tersembunyi melindungi operator, juga saat stream putus di tengah).

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/jenderal/jenderalrouter/internal/apigate"
	"github.com/jenderal/jenderalrouter/internal/store"
)

// passMeter satu pesanan request pada pass.
type passMeter struct {
	st     *store.Store
	passID int64
	at     time.Time // saat request dipesan (jendela pengembalian)
	done   func()    // menandai perangkat masih aktif saat request selesai
}

func isPrepaid(ac *apigate.AuthContext) bool {
	return ac != nil && ac.User != nil && ac.User.Billing == store.BillingPrepaid
}

// meterModelNames nama request beserta padanannya (public_id ↔ alias).
func meterModelNames(st *store.Store, name string) []string {
	names := []string{name}
	if m, err := st.FindModelByPublicOrAlias(name); err == nil {
		names = append(names, m.PublicID)
		if m.Alias != "" {
			names = append(names, m.Alias)
		}
	}
	return names
}

func errNoActivePass() *apigate.APIError {
	return &apigate.APIError{Status: http.StatusPaymentRequired, Type: "insufficient_quota", Code: "no_active_pass",
		Message: "tidak ada paket aktif yang tersisa — beli paket di aplikasi JenderalCode"}
}

func errModelNotInPass(model string) *apigate.APIError {
	return &apigate.APIError{Status: http.StatusForbidden, Code: "model_not_allowed",
		Message: "model \"" + model + "\" tidak termasuk paket aktif Anda"}
}

// reservePass memesan satu request untuk user prabayar.
func (a *App) reservePass(ac *apigate.AuthContext, model string) (*passMeter, *apigate.APIError) {
	now := time.Now()
	if apiErr := a.checkDevice(ac, now); apiErr != nil {
		return nil, apiErr
	}
	a.ensureFreePass(ac.User, now)
	id, err := a.st.ReservePassRequest(ac.User.ID, meterModelNames(a.st, model), now)
	switch {
	case err == nil:
		userID, keyID := ac.User.ID, ac.Key.ID
		return &passMeter{st: a.st, passID: id, at: now, done: func() { a.devices.touch(userID, keyID, time.Now()) }}, nil
	case err == store.ErrModelNotCovered:
		return nil, errModelNotInPass(model)
	case err == store.ErrNoActivePass:
		return nil, errNoActivePass()
	default:
		slog.Error("memesan request pass gagal", "err", err)
		return nil, &apigate.APIError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "gagal memeriksa paket"}
	}
}

// settle menyelesaikan pesanan: ok=false mengembalikan request; biaya > 0
// selalu dicatat. Aman untuk m == nil (user standard).
func (m *passMeter) settle(ok bool, costUSD float64) {
	if m == nil {
		return
	}
	if m.done != nil {
		m.done()
	}
	if !ok {
		if err := m.st.ReleasePassRequest(m.passID, m.at); err != nil {
			slog.Error("mengembalikan request pass gagal", "pass", m.passID, "err", err)
		}
	}
	if err := m.st.AddPassCost(m.passID, costUSD); err != nil {
		slog.Error("mencatat biaya pass gagal", "pass", m.passID, "err", err)
	}
}

// passModelFilter untuk /v1/models: nil = tanpa filter (user standard).
func (a *App) passModelFilter(ac *apigate.AuthContext) func(names ...string) bool {
	if !isPrepaid(ac) {
		return nil
	}
	now := time.Now()
	a.ensureFreePass(ac.User, now)
	passes, _ := a.st.ActivePasses(ac.User.ID, now)
	return func(names ...string) bool {
		for _, p := range passes {
			if p.Covers(names...) {
				return true
			}
		}
		return false
	}
}
