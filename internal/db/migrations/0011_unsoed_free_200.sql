-- Free tier akun Unsoed: 200 request per 5 jam (sebelumnya 400). Akun Unsoed
-- kini juga memakai pass untuk model Cloud (irham-model-flash), jadi nilai
-- ini berlaku untuk web, API dan aplikasi. Nilai yang sudah diubah admin
-- (selain 400 bawaan) dibiarkan.
UPDATE settings SET value = '200' WHERE key = 'cloud_free_daily_requests_unsoed' AND value = '400';
-- Pass gratis yang sudah ada mengikuti jatah baru saat dipakai berikutnya
-- (EnsureFreePass memperbarui requests_total).
