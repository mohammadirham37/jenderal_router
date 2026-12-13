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
	"strconv"
	"strings"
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

// errCloudWindowUsed jatah model Cloud akun Unsoed habis untuk jendela ini.
func (a *App) errCloudWindowUsed(u *store.User, now time.Time) *apigate.APIError {
	msg := "jatah " + cloudFreeModels[0] + " Anda (" + strconv.Itoa(a.cloudFreeDailyRequests(u.Email)) + " request per 5 jam) sudah habis"
	if t := a.cloudNextReset(u.ID, now); !t.IsZero() {
		msg += "; kembali pukul " + t.In(a.tzLocation()).Format("15:04")
	}
	msg += ". Tambahan 400 request per 5 jam (Rp25.000/bulan, khusus " + cloudFreeModels[0] + ") bisa dibeli di aplikasi JenderalCode"
	// 402 no_active_pass seperti akun prabayar: aplikasi JenderalCode lalu
	// menawarkan pembelian paket (429 akan dicoba ulang oleh klien).
	return &apigate.APIError{Status: http.StatusPaymentRequired, Type: "insufficient_quota", Code: "no_active_pass", Message: msg}
}

// cloudNextReset saat paling awal jendela pass user terisi lagi (nol bila
// tidak ada).
func (a *App) cloudNextReset(userID int64, now time.Time) time.Time {
	passes, err := a.st.ActivePasses(userID, now)
	if err != nil {
		return time.Time{}
	}
	var next time.Time
	for _, p := range passes {
		if t := p.WindowEndsAt(); !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	return next
}

func errModelNotInPass(model string) *apigate.APIError {
	return &apigate.APIError{Status: http.StatusForbidden, Code: "model_not_allowed",
		Message: "model \"" + model + "\" tidak termasuk paket aktif Anda"}
}

// isUnsoedUser akun email Unsoed (login web). Billing-nya standard, tetapi
// model Cloud (cloudFreeModels) dihitung lewat pass: pass gratis per 5 jam
// plus paket yang dibeli di aplikasi JenderalCode.
func isUnsoedUser(u *store.User) bool { return u != nil && emailDomainAllowed(u.Email) }

// isCloudModel apakah nama model (atau padanan alias/public_id-nya) termasuk
// model Cloud.
func (a *App) isCloudModel(model string) bool {
	for _, n := range meterModelNames(a.st, model) {
		for _, m := range cloudFreeModels {
			if strings.EqualFold(n, m) {
				return true
			}
		}
	}
	return false
}

// cloudOnly akun yang di semua jalur (chat web, API key, aplikasi desktop)
// hanya memakai model Cloud (jenderal-model-flash) lewat pass: akun prabayar,
// dan semua akun non-admin bila pengaturan "aturan Cloud AI untuk semua
// akun" aktif. Admin selalu memakai kuota standar dan semua model.
func (a *App) cloudOnly(u *store.User) bool {
	if u == nil {
		return false
	}
	if u.Billing == store.BillingPrepaid {
		return true
	}
	return u.Role != store.RoleAdmin && a.st.CloudRulesAllUsers()
}

// cloudAccount akun yang punya pass (gratis per 5 jam + paket berbayar):
// akun cloudOnly, dan akun Unsoed (untuk model Cloud-nya).
func (a *App) cloudAccount(u *store.User) bool {
	return u != nil && (a.cloudOnly(u) || isUnsoedUser(u))
}

// passMetered request user ini untuk model ini dihitung di pass, bukan di
// kuota standar. Pass hanya mencakup model Cloud, jadi akun cloudOnly
// ditolak (403) untuk model lain.
func (a *App) passMetered(u *store.User, model string) bool {
	if a.cloudOnly(u) {
		return true
	}
	return isUnsoedUser(u) && a.isCloudModel(model)
}

// cloudModelVisible apakah model/combo ini ditampilkan ke akun Cloud.
func (a *App) cloudModelVisible(names ...string) bool {
	for _, n := range names {
		if n != "" && a.isCloudModel(n) {
			return true
		}
	}
	return false
}

// reservePass memesan satu request untuk pemanggil API (key/token desktop).
func (a *App) reservePass(ac *apigate.AuthContext, model string) (*passMeter, *apigate.APIError) {
	now := time.Now()
	if apiErr := a.checkDevice(ac, now); apiErr != nil {
		return nil, apiErr
	}
	userID, keyID := ac.User.ID, ac.Key.ID
	m, apiErr := a.reserveUserPass(ac.User, model, now)
	if m != nil {
		m.done = func() { a.devices.touch(userID, keyID, time.Now()) }
	}
	return m, apiErr
}

// reserveUserPass memesan satu request pada pass user (juga untuk chat web,
// yang tidak lewat API key).
func (a *App) reserveUserPass(u *store.User, model string, now time.Time) (*passMeter, *apigate.APIError) {
	a.ensureFreePass(u, now)
	id, err := a.st.ReservePassRequest(u.ID, meterModelNames(a.st, model), now)
	switch {
	case err == nil:
		return &passMeter{st: a.st, passID: id, at: now}, nil
	case err == store.ErrModelNotCovered:
		return nil, errModelNotInPass(model)
	case err == store.ErrNoActivePass:
		if u.Billing != store.BillingPrepaid {
			return nil, a.errCloudWindowUsed(u, now)
		}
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
	if ac == nil || !a.cloudOnly(ac.User) {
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
