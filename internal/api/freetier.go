package api

// Free tier harian JenderalCode Cloud: tiap user prepaid otomatis mendapat
// pass gratis per hari (zona JR_TZ), dibuat saat pertama dibutuhkan (akun,
// /v1/models, inferensi). Jumlahnya diatur lewat setting
// cloud_free_daily_requests (bawaan 100; "0" mematikan). Batas biaya
// tersembunyinya sebanding dengan paket berbayar (US$0,45 / 400 request).

import (
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jenderal/jenderalrouter/internal/store"
)

const (
	settingCloudFreeDaily   = "cloud_free_daily_requests"
	defaultCloudFreeDaily   = 100
	cloudFreeCostPerRequest = 0.45 / 400
)

// cloudFreeModels model yang dicakup free tier.
var cloudFreeModels = []string{"irham-model-flash"}

func (a *App) cloudFreeDailyRequests() int {
	v, _ := a.st.GetSetting(settingCloudFreeDaily)
	v = strings.TrimSpace(v)
	if v == "" {
		return defaultCloudFreeDaily
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return defaultCloudFreeDaily
	}
	return n
}

func (a *App) tzLocation() *time.Location {
	if l, err := time.LoadLocation(a.cfg.TZ); err == nil {
		return l
	}
	return time.FixedZone("WIB", 7*3600)
}

// ensureFreePass memberi pass gratis hari ini bila user prepaid belum
// punya. Galat hanya dicatat: tanpa pass gratis user tetap bisa memakai
// paket berbayar.
func (a *App) ensureFreePass(u *store.User, now time.Time) {
	if u == nil || u.Billing != store.BillingPrepaid {
		return
	}
	n := a.cloudFreeDailyRequests()
	if err := a.st.EnsureFreeDailyPass(u.ID, n, float64(n)*cloudFreeCostPerRequest, cloudFreeModels, a.tzLocation(), now); err != nil {
		slog.Error("membuat pass gratis harian gagal", "user", u.ID, "err", err)
	}
}
