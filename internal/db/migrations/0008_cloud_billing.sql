-- JenderalCode Cloud: akun prabayar dari JenderalCode Desktop, paket, order
-- pembayaran (SumoPod QRIS), pass pemakaian, dan kode otorisasi login desktop.
--
-- users.billing: 'standard' = kuota biasa router (perilaku lama, default);
--                'prepaid'  = inferensi hanya selama punya pass aktif.
-- api_keys.kind: 'desktop' = token perangkat JenderalCode Desktop (juga
--                otentikasi /api/desktop/*); 'standard' = key biasa.
ALTER TABLE users ADD COLUMN billing TEXT NOT NULL DEFAULT 'standard' CHECK (billing IN ('standard','prepaid'));
ALTER TABLE users ADD COLUMN name TEXT NOT NULL DEFAULT '';
ALTER TABLE api_keys ADD COLUMN kind TEXT NOT NULL DEFAULT 'standard' CHECK (kind IN ('standard','desktop'));

-- Paket yang bisa dibeli. models = daftar nama model (public_id/alias/combo)
-- dipisah koma, '*' = semua. cost_cap_usd tidak pernah dikirim ke klien;
-- 0 = tanpa batas biaya.
CREATE TABLE IF NOT EXISTS plans (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    code           TEXT NOT NULL UNIQUE,
    name           TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    price_idr      INTEGER NOT NULL CHECK (price_idr > 0),
    requests       INTEGER NOT NULL CHECK (requests > 0),
    duration_hours INTEGER NOT NULL CHECK (duration_hours > 0),
    models         TEXT NOT NULL DEFAULT '',
    cost_cap_usd   REAL NOT NULL DEFAULT 0,
    active         INTEGER NOT NULL DEFAULT 1,
    sort           INTEGER NOT NULL DEFAULT 0,
    created_at     TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT OR IGNORE INTO plans (code, name, description, price_idr, requests, duration_hours, models, cost_cap_usd, active, sort)
VALUES ('daily-400', 'Harian 400', '400 request · berlaku 24 jam', 10000, 400, 24, 'irham-model-flash', 0.45, 1, 0);

-- Satu percobaan pembayaran. Isi paket disalin (snapshot) saat order dibuat
-- agar perubahan paket oleh admin tidak mengubah apa yang sudah dibeli.
-- Waktu disimpan RFC3339 UTC tanpa pecahan detik (bisa dibandingkan leksikal).
CREATE TABLE IF NOT EXISTS orders (
    id                 TEXT PRIMARY KEY,               -- JC-YYYYMMDD-XXXXXX (= order_id SumoPod)
    user_id            INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    plan_code          TEXT NOT NULL,
    plan_name          TEXT NOT NULL DEFAULT '',
    requests           INTEGER NOT NULL,
    duration_hours     INTEGER NOT NULL,
    models             TEXT NOT NULL DEFAULT '',
    cost_cap_usd       REAL NOT NULL DEFAULT 0,
    amount_idr         INTEGER NOT NULL,
    status             TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','paid','failed','expired')),
    gateway_payment_id TEXT NOT NULL DEFAULT '',
    qris               TEXT NOT NULL DEFAULT '',
    payment_url        TEXT NOT NULL DEFAULT '',
    expires_at         TEXT NOT NULL,
    created_at         TEXT NOT NULL,
    paid_at            TEXT NOT NULL DEFAULT '',
    pass_id            INTEGER
);
CREATE INDEX IF NOT EXISTS idx_orders_user ON orders(user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_orders_status ON orders(status, expires_at);

-- Hak pakai hasil pembayaran. Pass bertumpuk; request diambil dari pass
-- aktif yang paling cepat kedaluwarsa. order_id UNIQUE = satu pass per order.
CREATE TABLE IF NOT EXISTS passes (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    order_id       TEXT UNIQUE REFERENCES orders(id) ON DELETE SET NULL,
    plan_code      TEXT NOT NULL DEFAULT '',
    plan_name      TEXT NOT NULL DEFAULT '',
    requests_total INTEGER NOT NULL CHECK (requests_total > 0),
    requests_used  INTEGER NOT NULL DEFAULT 0,
    cost_cap_usd   REAL NOT NULL DEFAULT 0,
    cost_used_usd  REAL NOT NULL DEFAULT 0,
    models         TEXT NOT NULL DEFAULT '',
    starts_at      TEXT NOT NULL,
    expires_at     TEXT NOT NULL,
    created_at     TEXT NOT NULL DEFAULT (datetime('now')),
    CHECK (requests_used >= 0 AND requests_used <= requests_total)
);
CREATE INDEX IF NOT EXISTS idx_passes_user ON passes(user_id, expires_at);

-- Kode otorisasi sekali pakai untuk login desktop (loopback + PKCE S256).
-- Kode disimpan sebagai hash SHA-256; TTL 5 menit.
CREATE TABLE IF NOT EXISTS desktop_auth_codes (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    code_hash      TEXT NOT NULL UNIQUE,
    user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_challenge TEXT NOT NULL,
    device_name    TEXT NOT NULL DEFAULT '',
    expires_at     TEXT NOT NULL,
    used_at        TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL DEFAULT (datetime('now'))
);
