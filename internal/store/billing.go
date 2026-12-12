package store

// JenderalCode Cloud: akun prabayar, paket, order, pass, dan kode login
// desktop. Waktu disimpan sebagai RFC3339 UTC tanpa pecahan detik
// (BillingTime) sehingga perbandingan string di SQL sama dengan urutan waktu.

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/jenderal/jenderalrouter/internal/crypto"
)

const (
	BillingStandard = "standard"
	BillingPrepaid  = "prepaid"

	KeyKindStandard = "standard"
	KeyKindDesktop  = "desktop"

	OrderPending = "pending"
	OrderPaid    = "paid"
	OrderFailed  = "failed"
	OrderExpired = "expired"

	// PendingOrderMaxAge batas umur order pending di JenderalRouter.
	PendingOrderMaxAge = time.Hour
)

var (
	// ErrNoActivePass tidak ada pass aktif yang masih punya sisa request/biaya.
	ErrNoActivePass = errors.New("tidak ada paket aktif")
	// ErrModelNotCovered ada pass aktif, tetapi tidak satu pun mencakup model.
	ErrModelNotCovered = errors.New("model tidak termasuk paket aktif")
	// ErrAmountMismatch nominal pembayaran tidak sama dengan order.
	ErrAmountMismatch = errors.New("nominal pembayaran tidak cocok")
	// ErrCodeInvalid kode otorisasi desktop tidak dikenal, terpakai, atau kedaluwarsa.
	ErrCodeInvalid = errors.New("kode otorisasi tidak sah")
)

// BillingTime format waktu penyimpanan tabel billing.
func BillingTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// ParseBillingTime membaca waktu billing (zero bila kosong/rusak).
func ParseBillingTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// ValidBilling melaporkan apakah nilai billing dikenal.
func ValidBilling(b string) bool { return b == BillingStandard || b == BillingPrepaid }

// SetUserBilling mengubah mode billing user (admin).
func (s *Store) SetUserBilling(userID int64, billing string) error {
	if !ValidBilling(billing) {
		return errors.New("billing tidak dikenal")
	}
	res, err := s.DB.Exec(`UPDATE users SET billing = ? WHERE id = ?`, billing, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetUserName mengisi nama tampilan user.
func (s *Store) SetUserName(userID int64, name string) error {
	_, err := s.DB.Exec(`UPDATE users SET name = ? WHERE id = ?`, name, userID)
	return err
}

// CreatePrepaidUser membuat akun member prabayar (login desktop) dalam satu
// INSERT — tidak pernah ada jeda di mana akun baru ber-billing standard.
// Password diisi acak (login tetap lewat Google).
func (s *Store) CreatePrepaidUser(email, name string) (*User, error) {
	rnd, _, err := crypto.NewAPIKey()
	if err != nil {
		return nil, err
	}
	hash, err := crypto.HashPassword(rnd)
	if err != nil {
		return nil, err
	}
	res, err := s.DB.Exec(`INSERT INTO users (email, password_hash, role, billing, name) VALUES (?,?,?,?,?)`,
		email, hash, RoleMember, BillingPrepaid, name)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if err := s.SyncDefaultQuotaForUser(id, RoleMember); err != nil {
		return nil, err
	}
	return s.GetUser(id)
}

// MaxDeviceKeys token perangkat desktop aktif per user; login baru
// mencabut yang tertua.
const MaxDeviceKeys = 5

// CreateDeviceKey membuat token perangkat desktop (kind=desktop). models =
// model yang diizinkan key ("*" = semua; untuk prabayar batasannya datang
// dari pass). Tidak menyimpan salinan terenkripsi: token hanya ada di
// perangkat. Batas MaxDeviceKeys ditegakkan pemanggil (cache gate).
func (s *Store) CreateDeviceKey(userID int64, name, plain, hash string, models ...string) (*APIKey, error) {
	if len(plain) < 8 {
		return nil, errors.New("key terlalu pendek")
	}
	allowed := "*"
	if len(models) > 0 {
		allowed = strings.Join(models, ",")
	}
	res, err := s.DB.Exec(`INSERT INTO api_keys (user_id, prefix, key_hash, name, allowed_models, kind)
		VALUES (?,?,?,?,?,?)`, userID, plain[:8], hash, name, allowed, KeyKindDesktop)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetAPIKey(id)
}

// ---- Paket ----

// Plan paket yang bisa dibeli. CostCapUSD tidak pernah dikirim ke klien
// (json:"-").
type Plan struct {
	ID            int64  `json:"-"`
	Code          string `json:"code"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	PriceIDR      int64  `json:"price_idr"`
	Requests      int    `json:"requests"`
	DurationHours int    `json:"duration_hours"`
	// WindowHours > 0: Requests adalah jatah per jendela sekian jam
	// (bergulir, mulai dari request pertama), bukan total.
	WindowHours int      `json:"window_hours"`
	Models      []string `json:"models"`
	CostCapUSD  float64  `json:"-"`
	Active      bool     `json:"-"`
}

const planCols = `id, code, name, description, price_idr, requests, duration_hours, window_hours, models, cost_cap_usd, active`

func scanPlan(scan func(...any) error) (*Plan, error) {
	p := &Plan{}
	var models string
	if err := scan(&p.ID, &p.Code, &p.Name, &p.Description, &p.PriceIDR, &p.Requests, &p.DurationHours,
		&p.WindowHours, &models, &p.CostCapUSD, &p.Active); err != nil {
		return nil, err
	}
	p.Models = splitList(models)
	return p, nil
}

// ListActivePlans paket aktif urut sort lalu harga.
func (s *Store) ListActivePlans() ([]*Plan, error) {
	rows, err := s.DB.Query(`SELECT ` + planCols + ` FROM plans WHERE active = 1 ORDER BY sort, price_idr, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Plan{}
	for rows.Next() {
		p, err := scanPlan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPlanByCode mengambil paket (aktif maupun tidak).
func (s *Store) GetPlanByCode(code string) (*Plan, error) {
	p, err := scanPlan(s.DB.QueryRow(`SELECT `+planCols+` FROM plans WHERE code = ?`, code).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

// ---- Order ----

// Order satu percobaan pembayaran paket.
type Order struct {
	ID               string
	UserID           int64
	PlanCode         string
	PlanName         string
	Requests         int
	DurationHours    int
	WindowHours      int
	Models           string
	CostCapUSD       float64
	AmountIDR        int64
	Status           string
	GatewayPaymentID string
	QRIS             string
	PaymentURL       string
	ExpiresAt        string
	CreatedAt        string
	PaidAt           string
	PassID           sql.NullInt64
}

const orderCols = `id, user_id, plan_code, plan_name, requests, duration_hours, window_hours, models, cost_cap_usd, amount_idr,
	status, gateway_payment_id, qris, payment_url, expires_at, created_at, paid_at, pass_id`

func scanOrder(scan func(...any) error) (*Order, error) {
	o := &Order{}
	err := scan(&o.ID, &o.UserID, &o.PlanCode, &o.PlanName, &o.Requests, &o.DurationHours, &o.WindowHours, &o.Models,
		&o.CostCapUSD, &o.AmountIDR, &o.Status, &o.GatewayPaymentID, &o.QRIS, &o.PaymentURL,
		&o.ExpiresAt, &o.CreatedAt, &o.PaidAt, &o.PassID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

const orderIDAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ" // tanpa 0/O/1/I/L

func newOrderID(now time.Time) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = orderIDAlphabet[int(b[i])%len(orderIDAlphabet)]
	}
	return "JC-" + now.UTC().Format("20060102") + "-" + string(b)
}

// CreatePendingOrder membuat order pending dari snapshot paket. Bila user
// sudah punya maxPending order pending, yang tertua ditandai expired lebih
// dulu sehingga setelah order baru jumlahnya tetap ≤ maxPending.
func (s *Store) CreatePendingOrder(userID int64, p *Plan, now time.Time, ttl time.Duration, maxPending int) (*Order, error) {
	if _, err := s.ExpirePendingOrders(now); err != nil {
		return nil, err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if maxPending > 0 {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM orders WHERE user_id = ? AND status = 'pending'`, userID).Scan(&n); err != nil {
			return nil, err
		}
		if excess := n - (maxPending - 1); excess > 0 {
			if _, err := tx.Exec(`UPDATE orders SET status = 'expired' WHERE id IN (
				SELECT id FROM orders WHERE user_id = ? AND status = 'pending' ORDER BY created_at, id LIMIT ?)`,
				userID, excess); err != nil {
				return nil, err
			}
		}
	}
	var id string
	for attempt := 0; ; attempt++ {
		id = newOrderID(now)
		_, err = tx.Exec(`INSERT INTO orders (id, user_id, plan_code, plan_name, requests, duration_hours, window_hours, models,
			cost_cap_usd, amount_idr, status, expires_at, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,'pending',?,?)`,
			id, userID, p.Code, p.Name, p.Requests, p.DurationHours, p.WindowHours, strings.Join(p.Models, ","),
			p.CostCapUSD, p.PriceIDR, BillingTime(now.Add(ttl)), BillingTime(now))
		if err == nil {
			break
		}
		if attempt >= 4 || !strings.Contains(err.Error(), "UNIQUE") {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetOrder(id)
}

// SetOrderPayment menyimpan detail pembayaran dari gateway.
func (s *Store) SetOrderPayment(id, paymentID, qris, paymentURL string, expiresAt time.Time) error {
	_, err := s.DB.Exec(`UPDATE orders SET gateway_payment_id = ?, qris = ?, payment_url = ?, expires_at = ? WHERE id = ?`,
		paymentID, qris, paymentURL, BillingTime(expiresAt), id)
	return err
}

// SetOrderQRIS mengisi payload QRIS order yang belum punya (diambil
// belakangan dari halaman checkout).
func (s *Store) SetOrderQRIS(id, qris string) error {
	_, err := s.DB.Exec(`UPDATE orders SET qris = ? WHERE id = ? AND qris = ''`, qris, id)
	return err
}

// GetOrder mengambil order berdasarkan id.
func (s *Store) GetOrder(id string) (*Order, error) {
	return scanOrder(s.DB.QueryRow(`SELECT `+orderCols+` FROM orders WHERE id = ?`, id).Scan)
}

// ListOrdersByUser order terbaru user (maks limit).
func (s *Store) ListOrdersByUser(userID int64, limit int) ([]*Order, error) {
	rows, err := s.DB.Query(`SELECT `+orderCols+` FROM orders WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Order{}
	for rows.Next() {
		o, err := scanOrder(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ExpirePendingOrders menandai expired order pending yang lewat batas waktu.
//
// Order juga dianggap kedaluwarsa setelah PendingOrderMaxAge sejak dibuat,
// walau QR di SumoPod berlaku lebih lama (24 jam): daftar order tidak
// menumpuk. Pembayaran yang tetap masuk belakangan tetap diproses
// (MarkOrderPaid menerima order expired).
func (s *Store) ExpirePendingOrders(now time.Time) (int64, error) {
	res, err := s.DB.Exec(`UPDATE orders SET status = 'expired' WHERE status = 'pending' AND (expires_at <= ? OR created_at <= ?)`,
		BillingTime(now), BillingTime(now.Add(-PendingOrderMaxAge)))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetOrderStatusFromPending mengubah status order hanya bila masih pending
// (payment.failed / payment.expired). changed=false bila sudah final.
func (s *Store) SetOrderStatusFromPending(id, status string) (bool, error) {
	res, err := s.DB.Exec(`UPDATE orders SET status = ? WHERE id = ? AND status = 'pending'`, status, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// MarkOrderPaid menandai order lunas dan membuat pass-nya dalam satu
// transaksi. Idempoten: order yang sudah paid → changed=false tanpa
// perubahan. Nominal harus sama persis (ErrAmountMismatch).
//
// Order yang sudah expired/failed secara lokal tetap diterima: uang sudah
// masuk di gateway, jadi pembeli tetap mendapat pass-nya.
func (s *Store) MarkOrderPaid(id string, amountIDR int64, paymentID string, paidAt time.Time) (changed bool, err error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	o, err := scanOrder(tx.QueryRow(`SELECT `+orderCols+` FROM orders WHERE id = ?`, id).Scan)
	if err != nil {
		return false, err
	}
	if o.Status == OrderPaid {
		return false, nil
	}
	if o.AmountIDR != amountIDR {
		return false, ErrAmountMismatch
	}
	starts := paidAt.UTC().Truncate(time.Second)
	expires := starts.Add(time.Duration(o.DurationHours) * time.Hour)
	res, err := tx.Exec(`INSERT INTO passes (user_id, order_id, plan_code, plan_name, requests_total, cost_cap_usd,
		models, starts_at, expires_at, window_hours) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		o.UserID, o.ID, o.PlanCode, o.PlanName, o.Requests, o.CostCapUSD, o.Models, BillingTime(starts), BillingTime(expires),
		o.WindowHours)
	if err != nil {
		return false, err
	}
	passID, _ := res.LastInsertId()
	if paymentID == "" {
		paymentID = o.GatewayPaymentID
	}
	if _, err := tx.Exec(`UPDATE orders SET status = 'paid', paid_at = ?, pass_id = ?, gateway_payment_id = ? WHERE id = ? AND status <> 'paid'`,
		BillingTime(starts), passID, paymentID, id); err != nil {
		return false, err
	}
	// order lain yang belum dibayar tidak berguna lagi (satu paket sekaligus)
	if _, err := tx.Exec(`UPDATE orders SET status = 'expired' WHERE user_id = ? AND status = 'pending' AND id <> ?`,
		o.UserID, id); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ---- Pass & metering ----

// Pass hak pakai prabayar.
type Pass struct {
	ID            int64
	UserID        int64
	PlanCode      string
	PlanName      string
	RequestsTotal int
	RequestsUsed  int
	CostCapUSD    float64
	CostUsedUSD   float64
	Models        []string
	StartsAt      string
	ExpiresAt     string
	// WindowHours > 0: RequestsTotal adalah jatah per jendela dan
	// RequestsUsed terpakai di jendela berjalan. ActivePasses sudah
	// menormalkannya: jendela yang lewat dilaporkan RequestsUsed = 0 dan
	// WindowStart kosong.
	WindowHours int
	WindowStart string
}

// WindowEndsAt akhir jendela berjalan (jatah penuh lagi), nol bila belum
// ada jendela berjalan atau pass tanpa jendela.
func (p *Pass) WindowEndsAt() time.Time {
	if p.WindowHours <= 0 || p.WindowStart == "" {
		return time.Time{}
	}
	return ParseBillingTime(p.WindowStart).Add(time.Duration(p.WindowHours) * time.Hour)
}

// normalizeWindow mengosongkan jendela yang sudah lewat.
func (p *Pass) normalizeWindow(now time.Time) {
	if p.WindowHours > 0 && p.WindowStart != "" && !now.Before(p.WindowEndsAt()) {
		p.WindowStart = ""
		p.RequestsUsed = 0
	}
}

// CostExhausted true bila batas biaya tersembunyi sudah tercapai.
func (p *Pass) CostExhausted() bool { return p.CostCapUSD > 0 && p.CostUsedUSD >= p.CostCapUSD }

// RequestsLeft sisa request yang benar-benar bisa dipakai.
func (p *Pass) RequestsLeft() int {
	if p.CostExhausted() || p.RequestsUsed >= p.RequestsTotal {
		return 0
	}
	return p.RequestsTotal - p.RequestsUsed
}

// Covers melaporkan apakah pass mencakup salah satu nama model ("*" = semua).
func (p *Pass) Covers(names ...string) bool {
	for _, m := range p.Models {
		if m == "*" {
			return true
		}
		for _, n := range names {
			if n != "" && m == n {
				return true
			}
		}
	}
	return false
}

// ActivePasses pass user yang sedang berlaku (sudah mulai, belum
// kedaluwarsa), termasuk yang habis — urut kedaluwarsa paling cepat.
func (s *Store) ActivePasses(userID int64, now time.Time) ([]*Pass, error) {
	ts := BillingTime(now)
	rows, err := s.DB.Query(`SELECT id, user_id, plan_code, plan_name, requests_total, requests_used, cost_cap_usd,
		cost_used_usd, models, starts_at, expires_at, window_hours, window_start FROM passes
		WHERE user_id = ? AND starts_at <= ? AND expires_at > ? ORDER BY expires_at, id`, userID, ts, ts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Pass{}
	for rows.Next() {
		p := &Pass{}
		var models string
		if err := rows.Scan(&p.ID, &p.UserID, &p.PlanCode, &p.PlanName, &p.RequestsTotal, &p.RequestsUsed,
			&p.CostCapUSD, &p.CostUsedUSD, &models, &p.StartsAt, &p.ExpiresAt, &p.WindowHours, &p.WindowStart); err != nil {
			return nil, err
		}
		p.Models = splitList(models)
		p.normalizeWindow(now)
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPass mengambil pass berdasarkan id (pengujian/admin).
func (s *Store) GetPass(id int64) (*Pass, error) {
	p := &Pass{}
	var models string
	err := s.DB.QueryRow(`SELECT id, user_id, plan_code, plan_name, requests_total, requests_used, cost_cap_usd,
		cost_used_usd, models, starts_at, expires_at, window_hours, window_start FROM passes WHERE id = ?`, id).
		Scan(&p.ID, &p.UserID, &p.PlanCode, &p.PlanName, &p.RequestsTotal, &p.RequestsUsed,
			&p.CostCapUSD, &p.CostUsedUSD, &models, &p.StartsAt, &p.ExpiresAt, &p.WindowHours, &p.WindowStart)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	p.Models = splitList(models)
	return p, err
}

// GrantPass membuat pass tanpa order (admin/pengujian).
func (s *Store) GrantPass(userID int64, planCode, planName string, requests int, costCap float64, models []string, starts, expires time.Time) (*Pass, error) {
	res, err := s.DB.Exec(`INSERT INTO passes (user_id, plan_code, plan_name, requests_total, cost_cap_usd, models, starts_at, expires_at)
		VALUES (?,?,?,?,?,?,?,?)`, userID, planCode, planName, requests, costCap, strings.Join(models, ","),
		BillingTime(starts), BillingTime(expires))
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetPass(id)
}

// ReservePassRequest memesan satu request pada pass aktif pertama (paling
// cepat kedaluwarsa) yang mencakup model dan masih punya sisa. Tiap
// pemesanan adalah satu UPDATE bersyarat yang dicek RowsAffected-nya, jadi
// request bersamaan tidak pernah melampaui requests_total.
//
// ErrModelNotCovered: ada pass aktif, tapi tak satu pun mencakup model.
// ErrNoActivePass: tidak ada pass aktif, atau semua yang mencakup model habis.
func (s *Store) ReservePassRequest(userID int64, modelNames []string, now time.Time) (int64, error) {
	passes, err := s.ActivePasses(userID, now)
	if err != nil {
		return 0, err
	}
	if len(passes) == 0 {
		return 0, ErrNoActivePass
	}
	covered := false
	ts := BillingTime(now)
	for _, p := range passes {
		if !p.Covers(modelNames...) {
			continue
		}
		covered = true
		var res sql.Result
		if p.WindowHours > 0 {
			// Jendela lewat (atau belum ada) → jendela baru mulai sekarang
			// dengan request ini sebagai yang pertama. Semua ekspresi SET
			// membaca nilai baris lama, jadi satu UPDATE tetap atomik.
			cutoff := BillingTime(now.Add(-time.Duration(p.WindowHours) * time.Hour))
			res, err = s.DB.Exec(`UPDATE passes SET
				requests_used = CASE WHEN window_start = '' OR window_start <= ? THEN 1 ELSE requests_used + 1 END,
				window_start  = CASE WHEN window_start = '' OR window_start <= ? THEN ? ELSE window_start END
				WHERE id = ? AND requests_total > 0
				AND (window_start = '' OR window_start <= ? OR requests_used < requests_total)
				AND (cost_cap_usd <= 0 OR cost_used_usd < cost_cap_usd)
				AND starts_at <= ? AND expires_at > ?`, cutoff, cutoff, ts, p.ID, cutoff, ts, ts)
		} else {
			res, err = s.DB.Exec(`UPDATE passes SET requests_used = requests_used + 1
				WHERE id = ? AND requests_used < requests_total
				AND (cost_cap_usd <= 0 OR cost_used_usd < cost_cap_usd)
				AND starts_at <= ? AND expires_at > ?`, p.ID, ts, ts)
		}
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return p.ID, nil
		}
	}
	if !covered {
		return 0, ErrModelNotCovered
	}
	return 0, ErrNoActivePass
}

// ReleasePassRequest mengembalikan request yang dipesan pada reservedAt
// (request gagal). Pass berjendela hanya dikembalikan bila jendela tempat
// request dipesan masih berjalan: tanpa itu request yang sengaja diputus di
// jendela lama mengurangi hitungan jendela baru.
func (s *Store) ReleasePassRequest(passID int64, reservedAt time.Time) error {
	_, err := s.DB.Exec(`UPDATE passes SET requests_used = requests_used - 1
		WHERE id = ? AND requests_used > 0 AND (window_hours = 0 OR window_start <= ?)`,
		passID, BillingTime(reservedAt))
	return err
}

// AddPassCost menambah biaya terpakai pass.
func (s *Store) AddPassCost(passID int64, costUSD float64) error {
	if costUSD <= 0 {
		return nil
	}
	_, err := s.DB.Exec(`UPDATE passes SET cost_used_usd = cost_used_usd + ? WHERE id = ?`, costUSD, passID)
	return err
}

// ---- Kode otorisasi login desktop ----

// DesktopAuthCode kode sekali pakai yang sudah ditukar.
type DesktopAuthCode struct {
	UserID        int64
	CodeChallenge string
	DeviceName    string
}

// CreateDesktopAuthCode menyimpan hash kode baru (sekalian membuang kode
// lama yang kedaluwarsa).
func (s *Store) CreateDesktopAuthCode(codeHash string, userID int64, challenge, device string, expires time.Time) error {
	_, _ = s.DB.Exec(`DELETE FROM desktop_auth_codes WHERE expires_at < ?`, BillingTime(time.Now().Add(-24*time.Hour)))
	_, err := s.DB.Exec(`INSERT INTO desktop_auth_codes (code_hash, user_id, code_challenge, device_name, expires_at)
		VALUES (?,?,?,?,?)`, codeHash, userID, challenge, device, BillingTime(expires))
	return err
}

// ConsumeDesktopAuthCode menandai kode terpakai secara atomik lalu
// mengembalikan isinya. Kode tak dikenal, sudah terpakai, atau kedaluwarsa
// → ErrCodeInvalid.
func (s *Store) ConsumeDesktopAuthCode(codeHash string, now time.Time) (*DesktopAuthCode, error) {
	res, err := s.DB.Exec(`UPDATE desktop_auth_codes SET used_at = ?
		WHERE code_hash = ? AND used_at = '' AND expires_at > ?`, BillingTime(now), codeHash, BillingTime(now))
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrCodeInvalid
	}
	c := &DesktopAuthCode{}
	err = s.DB.QueryRow(`SELECT user_id, code_challenge, device_name FROM desktop_auth_codes WHERE code_hash = ?`, codeHash).
		Scan(&c.UserID, &c.CodeChallenge, &c.DeviceName)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// splitList memecah daftar dipisah koma ("*" dipertahankan).
func splitList(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// FreeDailyPlanCode kode pass free tier harian lama (sebelum jendela 5 jam).
const FreeDailyPlanCode = "free-daily"

// FreePlanCode kode pass free tier JenderalCode Cloud: satu per user, tanpa
// kedaluwarsa, jatah per jendela windowHours.
const FreePlanCode = "free"

// freePassExpiry "tidak pernah" untuk pass free.
var freePassExpiry = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// IsFreePass true untuk pass free tier (baru maupun harian lama).
func (p *Pass) IsFreePass() bool {
	return p.PlanCode == FreePlanCode || p.PlanCode == FreeDailyPlanCode
}

// EnsureFreePass memastikan user punya pass free tier dengan jatah requests
// per jendela windowHours jam. Idempoten (indeks unik parsial idx_passes_free).
// Jatah mengikuti setting terbaru; penurunan di bawah yang sudah terpakai
// menunggu jendela berikutnya. requests <= 0 = free tier mati (jatah 0).
func (s *Store) EnsureFreePass(userID int64, requests, windowHours int, models []string, now time.Time) error {
	if requests <= 0 || windowHours <= 0 || len(models) == 0 {
		// Free tier mati: akhiri pass free (requests_total harus > 0).
		_, err := s.DB.Exec(`UPDATE passes SET expires_at = ? WHERE user_id = ? AND plan_code = ? AND expires_at > ?`,
			BillingTime(now), userID, FreePlanCode, BillingTime(now))
		return err
	}
	ml := strings.Join(models, ",")
	exp := BillingTime(freePassExpiry)
	if _, err := s.DB.Exec(`INSERT OR IGNORE INTO passes (user_id, plan_code, plan_name, requests_total, cost_cap_usd, models,
		starts_at, expires_at, window_hours) VALUES (?,?,?,?,0,?,?,?,?)`, userID, FreePlanCode, "Gratis", requests, ml,
		BillingTime(now.Add(-time.Minute)), exp, windowHours); err != nil {
		return err
	}
	_, err := s.DB.Exec(`UPDATE passes SET requests_total = ?, window_hours = ?, models = ?, expires_at = ?
		WHERE user_id = ? AND plan_code = ?
		AND (requests_total <> ? OR window_hours <> ? OR models <> ? OR expires_at <> ?)
		AND requests_used <= ?`, requests, windowHours, ml, exp, userID, FreePlanCode,
		requests, windowHours, ml, exp, requests)
	return err
}
