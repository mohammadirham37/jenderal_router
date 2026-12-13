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
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jenderal/jenderalrouter/internal/store"
)

const (
	settingCloudFreeDaily       = "cloud_free_daily_requests"
	settingCloudFreeDailyUnsoed = "cloud_free_daily_requests_unsoed"
	// settingCloudFreeOverrides jatah per 5 jam khusus per email, JSON
	// {"email": n}; mengalahkan jatah default dan Unsoed.
	settingCloudFreeOverrides = "cloud_free_requests_overrides"
	// settingCloudFreeAdmin jatah per 5 jam akun admin (bawaan 500).
	settingCloudFreeAdmin       = "cloud_free_requests_admin"
	defaultCloudFreeAdmin       = 500
	defaultCloudFreeDaily       = 100
	defaultCloudFreeDailyUnsoed = 200
	// cloudWindowHours panjang jendela jatah free tier.
	cloudWindowHours = 5
)

// cloudFreeModels model yang dicakup free tier.
var cloudFreeModels = []string{"jenderal-model-flash"}

// legacyCloudModel nama lama model Cloud; request dengan nama ini dipetakan
// ke cloudFreeModels[0] (aplikasi lama, API key dan percakapan tersimpan).
const legacyCloudModel = "irham-model-flash"

// canonicalModel memetakan nama model lama ke nama barunya.
func canonicalModel(name string) string {
	if strings.EqualFold(strings.TrimSpace(name), legacyCloudModel) && len(cloudFreeModels) > 0 {
		return cloudFreeModels[0]
	}
	return name
}

// cloudFreeDailyRequests jatah gratis per jendela untuk email ini.
func (a *App) cloudFreeDailyRequests(email string) int {
	if n, ok := a.cloudFreeOverride(email); ok {
		return n
	}
	if emailDomainAllowed(email) {
		return a.intSetting(settingCloudFreeDailyUnsoed, defaultCloudFreeDailyUnsoed)
	}
	return a.intSetting(settingCloudFreeDaily, defaultCloudFreeDaily)
}

// cloudFreeRequestsFor jatah per 5 jam untuk user ini: jatah khusus per
// email, lalu jatah admin, lalu jatah bawaan/Unsoed.
func (a *App) cloudFreeRequestsFor(u *store.User) int {
	if n, ok := a.cloudFreeOverride(u.Email); ok {
		return n
	}
	if u.Role == store.RoleAdmin {
		return a.intSetting(settingCloudFreeAdmin, defaultCloudFreeAdmin)
	}
	return a.cloudFreeDailyRequests(u.Email)
}

// cloudFreeOverride jatah khusus untuk email ini (bila diatur).
func (a *App) cloudFreeOverride(email string) (int, bool) {
	v, _ := a.st.GetSetting(settingCloudFreeOverrides)
	if strings.TrimSpace(v) == "" {
		return 0, false
	}
	var m map[string]int
	if err := json.Unmarshal([]byte(v), &m); err != nil {
		slog.Error("pengaturan jatah khusus tidak sah", "key", settingCloudFreeOverrides, "err", err)
		return 0, false
	}
	e := strings.ToLower(strings.TrimSpace(email))
	for k, n := range m {
		if strings.ToLower(strings.TrimSpace(k)) == e && n >= 0 {
			return n, true
		}
	}
	return 0, false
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
	if !a.cloudAccount(u) {
		return
	}
	n := a.cloudFreeRequestsFor(u)
	if err := a.st.EnsureFreePass(u.ID, n, cloudWindowHours, cloudFreeModels, now); err != nil {
		slog.Error("membuat pass gratis gagal", "user", u.ID, "err", err)
	}
}
