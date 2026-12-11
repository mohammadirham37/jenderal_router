package usage

import (
	"time"

	"github.com/jenderal/jenderalrouter/internal/store"
)

// DayCount pemakaian satu hari (zona analitik) tanpa biaya — untuk klien.
type DayCount struct {
	Date      string `json:"date"`
	Requests  int64  `json:"requests"`
	Errors    int64  `json:"errors"`
	TokensIn  int64  `json:"tokens_in"`
	TokensOut int64  `json:"tokens_out"`
}

// MonthModel pemakaian per model tanpa biaya.
type MonthModel struct {
	Model     string `json:"model"`
	Requests  int64  `json:"requests"`
	TokensIn  int64  `json:"tokens_in"`
	TokensOut int64  `json:"tokens_out"`
}

// MonthUsage riwayat pemakaian satu user sejak awal bulan (zona analitik).
type MonthUsage struct {
	Month  string       `json:"month"` // YYYY-MM
	From   string       `json:"from"`  // YYYY-MM-DD
	To     string       `json:"to"`    // YYYY-MM-DD (hari ini)
	Days   []DayCount   `json:"days"`  // setiap hari dari From s.d. To, termasuk yang kosong
	Models []MonthModel `json:"models"`
	Totals DayCount     `json:"totals"`
}

// StartOfMonth awal bulan berjalan menurut zona analitik.
func StartOfMonth(now time.Time) time.Time {
	n := now.In(loc)
	return time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, loc)
}

// UserMonth pemakaian user di bulan berjalan, per hari dan per model.
// Biaya sengaja tidak ikut (batas biaya pass bersifat internal).
func UserMonth(st *store.Store, userID int64, now time.Time) (*MonthUsage, error) {
	from := StartOfMonth(now)
	today := StartOfToday(now)
	f, t := from.UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano)
	res := &MonthUsage{
		Month: from.Format("2006-01"), From: from.Format("2006-01-02"), To: today.Format("2006-01-02"),
		Days: []DayCount{}, Models: []MonthModel{},
	}
	byDay := map[string]DayCount{}
	rows, err := st.DB.Query(`SELECT date(ts, ?) d, COUNT(*),
		SUM(CASE WHEN status >= 400 OR status = 0 THEN 1 ELSE 0 END),
		COALESCE(SUM(tokens_in),0), COALESCE(SUM(tokens_out),0)
		FROM request_logs WHERE user_id = ? AND ts >= ? AND ts <= ? GROUP BY d`,
		dayModifier(), userID, f, t)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d DayCount
		if err := rows.Scan(&d.Date, &d.Requests, &d.Errors, &d.TokensIn, &d.TokensOut); err != nil {
			return nil, err
		}
		byDay[d.Date] = d
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for day := from; !day.After(today); day = day.AddDate(0, 0, 1) {
		key := day.Format("2006-01-02")
		d, ok := byDay[key]
		if !ok {
			d = DayCount{Date: key}
		}
		res.Days = append(res.Days, d)
		res.Totals.Requests += d.Requests
		res.Totals.Errors += d.Errors
		res.Totals.TokensIn += d.TokensIn
		res.Totals.TokensOut += d.TokensOut
	}

	mrows, err := st.DB.Query(`SELECT requested_model, COUNT(*),
		COALESCE(SUM(tokens_in),0), COALESCE(SUM(tokens_out),0)
		FROM request_logs WHERE user_id = ? AND ts >= ? AND ts <= ?
		GROUP BY requested_model ORDER BY COUNT(*) DESC`, userID, f, t)
	if err != nil {
		return nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var m MonthModel
		if err := mrows.Scan(&m.Model, &m.Requests, &m.TokensIn, &m.TokensOut); err != nil {
			return nil, err
		}
		res.Models = append(res.Models, m)
	}
	return res, mrows.Err()
}
