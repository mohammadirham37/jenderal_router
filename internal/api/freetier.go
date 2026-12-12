package api

// Free tier JenderalCode Cloud: tiap user prepaid otomatis mendapat satu
// pass gratis (plan_code "free") dengan jatah per jendela 5 jam yang
// bergulir (mulai dari request pertama), dibuat saat pertama dibutuhkan
// (akun, /v1/models, inferensi). Jatahnya diatur lewat setting
// cloud_free_daily_requests (nama lama; bawaan 100 per jendela, "0"
// mematikan); email Unsoed (@unsoed.ac.id / @mhs.unsoed.ac.id) memakai
// cloud_free_daily_requests_unsoed (bawaan 200). Akun Unsoed (billing
// standard, login web) juga mendapat pass ini: permintaan mereka ke model
// Cloud dihitung di pass, bukan di kuota harian. Tanpa batas biaya: model
// berjalan di server sendiri.

import (
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jenderal/jenderalrouter/internal/store"
)

const (
	settingCloudFreeDaily       = "cloud_free_daily_requests"
	settingCloudFreeDailyUnsoed = "cloud_free_daily_requests_unsoed"
	defaultCloudFreeDaily       = 100
	defaultCloudFreeDailyUnsoed = 200
	// cloudWindowHours panjang jendela jatah free tier.
	cloudWindowHours = 5
)

// cloudFreeModels model yang dicakup free tier.
var cloudFreeModels = []string{"irham-model-flash"}

// cloudFreeDailyRequests jatah gratis per jendela untuk email ini.
func (a *App) cloudFreeDailyRequests(email string) int {
	if emailDomainAllowed(email) {
		return a.intSetting(settingCloudFreeDailyUnsoed, defaultCloudFreeDailyUnsoed)
	}
	return a.intSetting(settingCloudFreeDaily, defaultCloudFreeDaily)
}

func (a *App) intSetting(key string, def int) int {
	v, _ := a.st.GetSetting(key)
	v = strings.TrimSpace(v)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	return n
}

func (a *App) tzLocation() *time.Location {
	if l, err := time.LoadLocation(a.cfg.TZ); err == nil {
		return l
	}
	return time.FixedZone("WIB", 7*3600)
}

// ensureFreePass memastikan user prepaid punya pass free tier dengan jatah
// terbaru. Galat hanya dicatat: tanpa pass gratis user tetap bisa memakai
// paket berbayar.
func (a *App) ensureFreePass(u *store.User, now time.Time) {
	if u == nil || (u.Billing != store.BillingPrepaid && !isUnsoedUser(u)) {
		return
	}
	n := a.cloudFreeDailyRequests(u.Email)
	if err := a.st.EnsureFreePass(u.ID, n, cloudWindowHours, cloudFreeModels, now); err != nil {
		slog.Error("membuat pass gratis gagal", "user", u.ID, "err", err)
	}
}
