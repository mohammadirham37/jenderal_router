-- JenderalCode Cloud: free tier harian. Pass gratis (plan_code 'free-daily')
-- dibuat otomatis untuk user prepaid, satu per user per hari (zona JR_TZ).
-- Indeks unik parsial menjamin INSERT OR IGNORE tidak menggandakannya.
CREATE UNIQUE INDEX IF NOT EXISTS idx_passes_free_daily
    ON passes(user_id, starts_at) WHERE plan_code = 'free-daily';
