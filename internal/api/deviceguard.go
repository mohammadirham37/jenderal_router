package api

// Penjaga "satu akun, satu perangkat" untuk free tier JenderalCode Cloud.
//
// Bila satu akun prepaid (satu email) mengirim prompt dari dua token
// perangkat berbeda pada waktu yang sama — perangkat lain masih aktif dalam
// deviceActiveWindow terakhir — perangkat yang datang belakangan dikeluarkan:
// tokennya dicabut dan request-nya dijawab 401 device_conflict berisi
// peringatan. Perangkat yang sedang bekerja tidak terganggu, sehingga giliran
// agennya tidak terputus di tengah jalan.
//
// Default MATI: satu akun boleh dipakai di banyak perangkat sekaligus
// (jatahnya tetap satu untuk semua perangkat). Menyala hanya bila setting
// cloud_single_device = "1". Saat menyala, berlaku hanya bila akun bergantung
// pada free tier (tidak punya pass berbayar yang masih tersisa), dan tidak
// untuk email Unsoed. Status disimpan di memori: router satu
// proses, dan restart cukup mengosongkannya.

import (
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jenderal/jenderalrouter/internal/apigate"
	"github.com/jenderal/jenderalrouter/internal/store"
)

// deviceActiveWindow berapa lama sebuah perangkat dianggap "sedang dipakai"
// setelah request terakhirnya mulai atau selesai. Giliran agen berisi banyak
// request berurutan dengan jeda tool di antaranya.
const deviceActiveWindow = 2 * time.Minute

const deviceConflictMessage = "Akun JenderalCode Cloud ini sedang dipakai di perangkat lain pada waktu yang sama, " +
	"jadi perangkat ini dikeluarkan. Free tier hanya boleh dipakai di satu perangkat — " +
	"jangan gunakan satu akun di lebih dari satu perangkat. Masuk lagi di Settings → JenderalCode Cloud."

type deviceSeen struct {
	keyID int64
	at    time.Time
}

type deviceGuard struct {
	mu   sync.Mutex
	last map[int64]deviceSeen // user id → perangkat terakhir yang aktif
}

func newDeviceGuard() *deviceGuard { return &deviceGuard{last: map[int64]deviceSeen{}} }

// admit mencatat perangkat keyID milik userID pada now. false = perangkat
// lain milik user yang sama masih aktif (konflik); enforce=false hanya
// mencatat tanpa pernah menolak.
func (g *deviceGuard) admit(userID, keyID int64, now time.Time, enforce bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s, ok := g.last[userID]; ok && enforce && s.keyID != keyID && now.Sub(s.at) < deviceActiveWindow {
		return false
	}
	g.last[userID] = deviceSeen{keyID: keyID, at: now}
	return true
}

// touch memperbarui waktu aktif bila perangkat ini masih yang tercatat
// (dipanggil saat request selesai: stream panjang tetap terhitung aktif).
func (g *deviceGuard) touch(userID, keyID int64, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s, ok := g.last[userID]; ok && s.keyID == keyID && now.After(s.at) {
		g.last[userID] = deviceSeen{keyID: keyID, at: now}
	}
}

func errDeviceConflict() *apigate.APIError {
	return &apigate.APIError{Status: http.StatusUnauthorized, Type: "authentication_error", Code: "device_conflict",
		Message: deviceConflictMessage}
}

// hasPaidPass true bila user punya pass berbayar (bukan free tier) yang
// masih bisa dipakai.
func (a *App) hasPaidPass(userID int64, now time.Time) bool {
	passes, err := a.st.ActivePasses(userID, now)
	if err != nil {
		return true // jangan mengeluarkan orang karena galat DB
	}
	for _, p := range passes {
		if !p.IsFreePass() && p.RequestsLeft() > 0 {
			return true
		}
	}
	return false
}

// checkDevice menjalankan penjaga untuk request inferensi prepaid. Konflik
// mencabut token perangkat ini.
func (a *App) checkDevice(ac *apigate.AuthContext, now time.Time) *apigate.APIError {
	if ac.Key == nil || ac.Key.Kind != store.KeyKindDesktop {
		return nil
	}
	enforce := a.st.CloudSingleDevice() && !emailDomainAllowed(ac.User.Email) && !a.hasPaidPass(ac.User.ID, now)
	if a.devices.admit(ac.User.ID, ac.Key.ID, now, enforce) {
		return nil
	}
	if err := a.st.RevokeAPIKey(ac.Key.ID); err != nil && err != store.ErrNotFound {
		slog.Error("mencabut token perangkat ganda gagal", "key", ac.Key.ID, "err", err)
	}
	a.gate.InvalidateKey(ac.Key.KeyHash)
	slog.Warn("akun dipakai di dua perangkat; perangkat baru dikeluarkan", "user", ac.User.ID, "key", ac.Key.ID)
	return errDeviceConflict()
}
