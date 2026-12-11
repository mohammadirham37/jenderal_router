-- JenderalCode Cloud: jatah per jendela 5 jam (bergulir, mulai dari request
-- pertama) menggantikan jatah harian.
--
-- window_hours > 0: requests / requests_total = jatah PER JENDELA, dan
-- requests_used = terpakai di jendela yang sedang berjalan (window_start).
-- Jendela baru dimulai oleh request pertama setelah jendela lama lewat.
-- window_hours = 0: perilaku lama (requests = total selama pass berlaku).
ALTER TABLE plans ADD COLUMN window_hours INTEGER NOT NULL DEFAULT 0 CHECK (window_hours >= 0);
ALTER TABLE orders ADD COLUMN window_hours INTEGER NOT NULL DEFAULT 0;
ALTER TABLE passes ADD COLUMN window_hours INTEGER NOT NULL DEFAULT 0;
ALTER TABLE passes ADD COLUMN window_start TEXT NOT NULL DEFAULT '';

-- Free tier: satu pass 'free' per user yang tidak kedaluwarsa (jatahnya
-- mengikuti setting, diperbarui saat dipakai).
CREATE UNIQUE INDEX IF NOT EXISTS idx_passes_free ON passes(user_id) WHERE plan_code = 'free';

-- Pass gratis harian yang masih berjalan diakhiri sekarang (diganti pass 'free').
UPDATE passes SET expires_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
    WHERE plan_code = 'free-daily' AND expires_at > strftime('%Y-%m-%dT%H:%M:%SZ', 'now');

-- Paket: harian tidak dijual lagi (pass yang sudah dibeli tetap berlaku);
-- Bulanan Rp25.000 = 400 request per 5 jam selama 30 hari, tanpa batas biaya
-- (model di server sendiri).
UPDATE plans SET active = 0 WHERE code = 'daily-400';
INSERT OR IGNORE INTO plans (code, name, description, price_idr, requests, duration_hours, window_hours, models, cost_cap_usd, active, sort)
VALUES ('monthly-400', 'Bulanan', '400 request per 5 jam · berlaku 30 hari', 25000, 400, 720, 5, 'irham-model-flash', 0, 1, 0);
