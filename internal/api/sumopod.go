package api

// Pembayaran paket JenderalCode Cloud lewat SumoPod Managed Payment (QRIS).
//
// - Pengaturan (super admin): sumopod_base_url (default sandbox),
//   sumopod_api_key dan sumopod_webhook_secret — dua yang terakhir disimpan
//   terenkripsi AES-256-GCM seperti credential provider dan tidak pernah
//   dikembalikan sebagai teks biasa.
// - Buat pembayaran: POST {base}/api/v1/payments (header X-Api-Key).
// - Webhook: POST /api/billing/sumopod/webhook, diverifikasi dengan tanda
//   tangan Svix SEBELUM body diparsing.
//
// Bentuk respons SumoPod tidak didokumentasikan lengkap: parser menerima
// JSON polos maupun terbungkus "data" dan beberapa nama field alternatif.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jenderal/jenderalrouter/internal/store"
)

const (
	settingSumopodBaseURL       = "sumopod_base_url"
	settingSumopodAPIKey        = "sumopod_api_key"
	settingSumopodWebhookSecret = "sumopod_webhook_secret"

	defaultSumopodBaseURL = "https://api-pay-sandbox.sumopod.com"

	// svixTolerance selisih maksimum timestamp webhook terhadap jam server.
	svixTolerance = 5 * time.Minute
	// defaultPaymentTTL masa berlaku order bila SumoPod tidak mengirim waktu
	// kedaluwarsa. TODO: sesuaikan dengan masa berlaku QRIS SumoPod begitu
	// terdokumentasi (pembayaran yang tetap masuk setelahnya tetap diterima).
	defaultPaymentTTL = 30 * time.Minute
)

// encryptedSettings pengaturan yang disimpan terenkripsi (bukan teks biasa).
var encryptedSettings = map[string]bool{
	settingSumopodAPIKey:        true,
	settingSumopodWebhookSecret: true,
}

// sumopodConfig membaca konfigurasi SumoPod (secret didekripsi).
type sumopodConfig struct {
	BaseURL       string
	APIKey        string
	WebhookSecret string
}

func (a *App) sumopodConfig() sumopodConfig {
	c := sumopodConfig{BaseURL: defaultSumopodBaseURL}
	if v, _ := a.st.GetSetting(settingSumopodBaseURL); strings.TrimSpace(v) != "" {
		c.BaseURL = strings.TrimRight(strings.TrimSpace(v), "/")
	}
	c.APIKey = a.secretSetting(settingSumopodAPIKey)
	c.WebhookSecret = a.secretSetting(settingSumopodWebhookSecret)
	return c
}

// secretSetting membuka pengaturan terenkripsi ("" bila kosong/rusak).
func (a *App) secretSetting(key string) string {
	enc, _ := a.st.GetSetting(key)
	if enc == "" {
		return ""
	}
	v, err := a.st.DecryptSecret(enc)
	if err != nil {
		slog.Error("dekripsi pengaturan gagal", "key", key)
		return ""
	}
	return v
}

// ---- klien SumoPod ----

type sumopodClient struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

// sumopodPayment hasil pembuatan pembayaran.
type sumopodPayment struct {
	ID          string
	PaymentCode string // payload QRIS
	PaymentURL  string // halaman pembayaran (cadangan)
	ExpiresAt   time.Time
}

var errPaymentGateway = errors.New("gateway pembayaran gagal")

func newSumopodClient(c sumopodConfig) *sumopodClient {
	return &sumopodClient{baseURL: c.BaseURL, apiKey: c.APIKey, http: &http.Client{Timeout: 20 * time.Second}}
}

// CreatePayment POST /api/v1/payments (QRIS, IDR).
func (c *sumopodClient) CreatePayment(ctx context.Context, orderID string, amountIDR int64) (*sumopodPayment, error) {
	body, _ := json.Marshal(map[string]any{
		"order_id":                 orderID,
		"amount":                   amountIDR,
		"currency":                 "IDR",
		"payment_method_type_code": "QRIS",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/payments", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Api-Key", c.apiKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errPaymentGateway, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%w: HTTP %d: %s", errPaymentGateway, resp.StatusCode, truncate(string(raw), 300))
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("%w: respons bukan JSON", errPaymentGateway)
	}
	f := flattenPayload(top)
	p := &sumopodPayment{
		ID:          firstString(f, "id", "payment_id"),
		PaymentCode: firstString(f, "payment_code", "qr_string", "qris"),
		PaymentURL:  firstString(f, "payment_link_url", "payment_url", "checkout_url"),
		ExpiresAt:   firstTime(f, "expired_at", "expires_at", "expiry_time", "expiration_time", "expired_time", "expiry"),
	}
	if p.PaymentCode == "" {
		// Respons nyata tidak selalu menaruh QR di payment_code: cari
		// payload QRIS (EMVCo, diawali "000201") di mana pun letaknya.
		p.PaymentCode = findQRISPayload(top)
	}
	if p.PaymentCode == "" {
		slog.Warn("SumoPod: respons pembayaran tanpa payload QRIS", "order", orderID, "shape", payloadShape(top, ""))
	}
	if p.PaymentCode == "" && p.PaymentURL == "" {
		return nil, fmt.Errorf("%w: respons tanpa payment_code maupun payment_link_url", errPaymentGateway)
	}
	return p, nil
}

// findQRISPayload mencari string QRIS (payload EMVCo yang diawali "000201")
// di seluruh JSON, termasuk objek dan array bertingkat.
func findQRISPayload(v any) string {
	switch x := v.(type) {
	case string:
		if s := strings.TrimSpace(x); strings.HasPrefix(s, "000201") && len(s) >= 40 {
			return s
		}
	case map[string]any:
		// urutan kunci map acak: kunci yang jelas soal QR diperiksa dulu
		for _, k := range []string{"payment_code", "qr_string", "qris", "qr_code", "qris_string", "qr_content", "value"} {
			if s := findQRISPayload(x[k]); s != "" {
				return s
			}
		}
		for _, e := range x {
			if s := findQRISPayload(e); s != "" {
				return s
			}
		}
	case []any:
		for _, e := range x {
			if s := findQRISPayload(e); s != "" {
				return s
			}
		}
	}
	return ""
}

// payloadShape meringkas struktur JSON untuk log (nama field dan tipe,
// panjang string; tanpa nilai), mis. "data.id:str(36) data.amount:num".
func payloadShape(v any, prefix string) string {
	var parts []string
	var walk func(v any, p string, depth int)
	walk = func(v any, p string, depth int) {
		if depth > 6 || len(parts) > 80 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				name := k
				if p != "" {
					name = p + "." + k
				}
				walk(e, name, depth+1)
			}
		case []any:
			parts = append(parts, fmt.Sprintf("%s:arr(%d)", p, len(x)))
			if len(x) > 0 {
				walk(x[0], p+"[0]", depth+1)
			}
		case string:
			parts = append(parts, fmt.Sprintf("%s:str(%d)", p, len(x)))
		case float64:
			parts = append(parts, p+":num")
		case bool:
			parts = append(parts, p+":bool")
		case nil:
			parts = append(parts, p+":null")
		}
	}
	walk(v, prefix, 0)
	return strings.Join(parts, " ")
}

// flattenPayload menggabungkan objek "data" (bila ada) di atas field level
// atas, sehingga {"data":{...}} dan {...} terbaca sama.
func flattenPayload(top map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range top {
		out[k] = v
	}
	if d, ok := top["data"].(map[string]any); ok {
		for k, v := range d {
			out[k] = v
		}
	}
	return out
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		case json.Number:
			return v.String()
		}
	}
	return ""
}

// firstTime menerima RFC3339 (dengan/atau tanpa zona) atau detik Unix.
func firstTime(m map[string]any, keys ...string) time.Time {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			v = strings.TrimSpace(v)
			for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
				if t, err := time.Parse(layout, v); err == nil {
					return t
				}
			}
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				return time.Unix(n, 0)
			}
		case float64:
			if v > 0 {
				return time.Unix(int64(v), 0)
			}
		}
	}
	return time.Time{}
}

// numberField membaca angka (number atau string) — nominal IDR.
func numberField(m map[string]any, key string) (float64, bool) {
	switch v := m[key].(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	}
	return 0, false
}

// ---- webhook ----

var errSvixSignature = errors.New("tanda tangan webhook tidak sah")

// verifySvix memeriksa header svix-id/svix-timestamp/svix-signature:
// HMAC-SHA256 atas "{id}.{timestamp}.{body}" dengan secret base64 setelah
// "whsec_"; cukup satu tanda tangan "v1,…" yang cocok (bandingan waktu
// konstan) dan timestamp maksimal ±5 menit dari now.
func verifySvix(secret string, h http.Header, body []byte, now time.Time) error {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(secret), "whsec_"))
	if err != nil || len(key) == 0 {
		return errors.New("secret webhook tidak sah")
	}
	id, ts, sigs := h.Get("svix-id"), h.Get("svix-timestamp"), h.Get("svix-signature")
	if id == "" || ts == "" || sigs == "" {
		return errSvixSignature
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errSvixSignature
	}
	if d := now.Sub(time.Unix(sec, 0)); math.Abs(float64(d)) > float64(svixTolerance) {
		return errors.New("timestamp webhook di luar toleransi")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "."))
	mac.Write(body)
	expected := mac.Sum(nil)
	for _, part := range strings.Fields(sigs) {
		ver, sig, ok := strings.Cut(part, ",")
		if !ok || ver != "v1" {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(sig)
		if err != nil {
			continue
		}
		if hmac.Equal(got, expected) {
			return nil
		}
	}
	return errSvixSignature
}

// handleSumopodWebhook POST /api/billing/sumopod/webhook.
func (a *App) handleSumopodWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "baca body gagal"})
		return
	}
	cfg := a.sumopodConfig()
	if cfg.WebhookSecret == "" {
		slog.Warn("webhook SumoPod ditolak: sumopod_webhook_secret belum diatur")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "webhook belum dikonfigurasi"})
		return
	}
	if err := verifySvix(cfg.WebhookSecret, r.Header, body, time.Now()); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	var top map[string]any
	if err := json.Unmarshal(body, &top); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "payload bukan JSON"})
		return
	}
	result := a.applySumopodEvent(top, time.Now())
	if result == "error" {
		// kegagalan internal (DB): minta SumoPod mengirim ulang
		writeJSON(w, http.StatusInternalServerError, map[string]string{"result": result})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": result})
}

// webhookEvent menentukan jenis event: field type/event/event_type bila ada,
// selain itu dari status pembayaran.
func webhookEvent(top, f map[string]any) string {
	ev := strings.ToLower(firstString(top, "type", "event", "event_type"))
	switch ev {
	case "payment.completed", "payment.failed", "payment.expired":
		return ev
	}
	// Status hanya dibaca untuk event pembayaran (atau tanpa tipe): event
	// lain (mis. refund.completed) tidak boleh dianggap pembayaran lunas.
	if ev != "" && !strings.HasPrefix(ev, "payment") {
		return ev
	}
	switch strings.ToLower(firstString(f, "status")) {
	case "completed", "paid", "success", "succeeded", "settled", "settlement":
		return "payment.completed"
	case "failed", "failure", "cancelled", "canceled":
		return "payment.failed"
	case "expired":
		return "payment.expired"
	}
	return ev
}

// applySumopodEvent menerapkan event terverifikasi; mengembalikan ringkasan
// hasil (selalu dijawab 200 agar SumoPod tidak mengulang tanpa henti).
func (a *App) applySumopodEvent(top map[string]any, now time.Time) string {
	f := flattenPayload(top)
	orderID := firstString(f, "order_id")
	// hanya field payment_id eksplisit: "id" di payload bisa berarti id event
	paymentID := firstString(f, "payment_id")
	ev := webhookEvent(top, f)
	if orderID == "" {
		slog.Warn("webhook SumoPod tanpa order_id", "event", ev)
		return "ignored"
	}
	o, err := a.st.GetOrder(orderID)
	if err != nil {
		slog.Warn("webhook SumoPod untuk order tak dikenal", "order", orderID, "event", ev)
		return "ignored"
	}
	if paymentID != "" && o.GatewayPaymentID != "" && paymentID != o.GatewayPaymentID {
		slog.Warn("webhook SumoPod: payment_id tidak cocok", "order", orderID)
		return "ignored"
	}
	switch ev {
	case "payment.completed":
		amount, ok := numberField(f, "amount")
		if !ok || amount != math.Trunc(amount) {
			slog.Warn("webhook SumoPod: amount tidak sah", "order", orderID)
			return "ignored"
		}
		paidAt := firstTime(f, "paid_at")
		if paidAt.IsZero() || paidAt.After(now) {
			paidAt = now
		}
		// pass dihitung dari saat webhook diproses bila paid_at jauh di masa
		// lalu (mis. webhook diulang belakangan) — pembeli tidak dirugikan
		if now.Sub(paidAt) > 10*time.Minute {
			paidAt = now
		}
		changed, err := a.st.MarkOrderPaid(orderID, int64(amount), paymentID, paidAt)
		switch {
		case errors.Is(err, store.ErrAmountMismatch):
			slog.Error("webhook SumoPod: nominal tidak cocok", "order", orderID, "amount", amount, "expected", o.AmountIDR)
			_ = a.st.Audit(o.UserID, "billing.payment.amount_mismatch", "orders/"+orderID, nil,
				map[string]any{"amount": amount, "expected": o.AmountIDR})
			return "amount_mismatch"
		case err != nil:
			slog.Error("webhook SumoPod: menandai order lunas gagal", "order", orderID, "err", err)
			return "error"
		case changed:
			_ = a.st.Audit(o.UserID, "billing.order.paid", "orders/"+orderID, nil, map[string]any{"amount": o.AmountIDR, "plan": o.PlanCode})
			return "paid"
		}
		return "duplicate"
	case "payment.failed", "payment.expired":
		status := store.OrderFailed
		if ev == "payment.expired" {
			status = store.OrderExpired
		}
		changed, err := a.st.SetOrderStatusFromPending(orderID, status)
		if err != nil {
			slog.Error("webhook SumoPod: ubah status gagal", "order", orderID, "err", err)
			return "error"
		}
		if changed {
			return status
		}
		return "duplicate"
	}
	slog.Info("webhook SumoPod: event diabaikan", "event", ev, "order", orderID)
	return "ignored"
}
