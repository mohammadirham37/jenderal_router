# JenderalCode Cloud — akun prabayar & pembayaran

Sisi router dari kontrak JenderalCode Desktop ↔ JenderalRouter (spesifikasi
`docs/CLOUD_API.md` di repo JenderalCode Desktop). Pengguna masuk dengan
Google dari aplikasi desktop, membeli paket (QRIS lewat SumoPod), lalu memakai
model lewat API `/v1` biasa dengan token perangkat.

## Konsep

- **Billing user**: `standard` (default, kuota router seperti biasa) atau
  `prepaid` (inferensi hanya selama punya pass aktif). Akun yang dibuat oleh
  login desktop otomatis `prepaid`; admin bisa mengubahnya lewat
  `PATCH /api/admin/users/{id}` dengan `{"billing":"standard"|"prepaid"}`.
  Akun prabayar tidak dicek kuota standar — pass adalah kuotanya.
- **Token perangkat**: API key `jr-…` dengan `kind = desktop`, bernama
  `JenderalCode Desktop · <nama perangkat>`. Dipakai untuk `/v1/*` dan
  `/api/desktop/*`; logout mencabutnya.
- **Pencarian web desktop**: `POST /api/desktop/search` `{query, count}` →
  `{query, backend, results:[{title,url,snippet}]}` untuk tool `web_search`
  aplikasi (backend sama dengan tool pencarian chat web: SearXNG/Brave/Tavily
  bila dikonfigurasi, selain itu halaman Brave). Tidak memotong jatah request;
  dibatasi 120 pencarian per user per jam (`429 rate_limited`); `503
  search_busy` bila backend kena rate limit. Agar andal, isi
  `JR_BRAVE_API_KEY` (atau `JR_SEARXNG_URL`).
- **API key untuk agen lain** (OpenCode, Claude Code, Kilo Code, …) dikelola
  dari aplikasi desktop (Settings → JenderalCode Cloud AI → API keys), bukan
  dari web: `GET /api/desktop/keys` → `{keys:[{id,name,prefix,created_at,
  has_secret,last_used_at,requests_30d}], max_keys}` (hanya key `standard`
  aktif; token perangkat tidak pernah tampil), `POST /api/desktop/keys`
  `{name}` → `201 {key, plaintext}` (nama 1–40 huruf; paling banyak 5 key
  aktif, `409 key_limit`), `GET /api/desktop/keys/{id}/reveal` →
  `{plaintext}`, `DELETE /api/desktop/keys/{id}` → `204` (dicabut, langsung
  tidak berlaku). Key milik user lain atau token perangkat → `404`. Semua key
  memakai jatah pass yang sama dengan aplikasi. `POST /api/me/keys` (halaman
  Penggunaan API) kini hanya untuk admin; member diarahkan ke aplikasi.
- **Jendela 5 jam**: pass dengan `window_hours > 0` (kolom di `plans`,
  `orders`, `passes`; migrasi `0010_cloud_windows.sql`) memberi jatah
  `requests` **per jendela**, bukan total. Jendela bergulir: dimulai oleh
  request pertama (`passes.window_start`) dan habis `window_hours` jam
  kemudian; request berikutnya membuka jendela baru dengan jatah penuh.
  Pemesanan tetap satu `UPDATE` bersyarat (atomik). `window_hours = 0` =
  perilaku lama (total selama pass berlaku).
- **Token perangkat dibatasi**: paling banyak 5 token desktop aktif per user
  (login baru mencabut yang tertua, cache gate ikut dibersihkan). User
  standard (akun dashboard, mis. anggota Unsoed) yang masuk lewat desktop
  hanya mendapat model Cloud (`jenderal-model-flash`) pada token itu, bukan
  `*`, supaya login desktop tidak melewati batasan key dari admin.
- **Pengembalian request gagal**: hanya ke jendela tempat request dipesan;
  request jendela lama yang gagal setelah jendela baru dimulai tidak
  mengurangi hitungan jendela baru. `/v1/usage/me` tidak mengirim
  `cost_usd` untuk token desktop/akun prabayar. Status payload webhook hanya
  dibaca untuk event `payment*` (event lain seperti refund tidak pernah
  dianggap lunas).
- **Paket** (`plans`): yang dijual `monthly-400` "Bulanan" — Rp25.000, 400
  request per 5 jam, berlaku 30 hari (720 jam), model `jenderal-model-flash`,
  tanpa batas biaya (model di server sendiri). `daily-400` (Rp10.000, 400
  request/24 jam) tidak dijual lagi; pass yang sudah dibeli tetap berlaku.
  Belum ada UI/API admin; ubah langsung di tabel `plans` (kolom `models` =
  daftar dipisah koma, `*` = semua; `cost_cap_usd = 0` = tanpa batas biaya).
- **Pass**: dibuat saat order lunas, berlaku `duration_hours` sejak pembayaran.
  Pass bertumpuk; request memakai pass aktif yang paling cepat kedaluwarsa
  (pass gratis paling akhir).
- **Free tier**: tiap user prepaid otomatis mendapat satu pass `free`
  ("Gratis", tanpa kedaluwarsa, jendela 5 jam), dibuat saat pertama
  dibutuhkan (`/api/desktop/account`, `/v1/models`, inferensi). Jatah per
  jendela dari setting `cloud_free_daily_requests` (nama lama; bawaan 100,
  `0` = mati), langsung berlaku; email Unsoed (`@unsoed.ac.id`,
  `@mhs.unsoed.ac.id`) memakai `cloud_free_daily_requests_unsoed` (bawaan
  400). Model `jenderal-model-flash`, tanpa batas biaya. Indeks unik parsial
  `idx_passes_free` menjamin satu pass per user. Pass `free-daily` lama
  diakhiri oleh migrasi. Di `/api/desktop/account` pass berjendela membawa
  `window_hours`, `window_resets_at` (null bila jendela belum berjalan) dan
  `free`; `expires_at` pass gratis berisi akhir jendela (untuk klien lama),
  dan `expires_at` akun tidak menghitung pass gratis.
- **Riwayat pemakaian**: `GET /api/desktop/usage` memberi pemakaian bulan
  berjalan (zona `JR_TZ`) per hari dan per model dari `request_logs`: jumlah
  request, error, token masuk/keluar. Biaya tidak ikut. Riwayat bergantung pada
  `JR_LOG_RETENTION_DAYS` (bawaan 0 = simpan selamanya).
- **Banyak perangkat**: bawaannya satu akun boleh dipakai di banyak perangkat
  sekaligus (jatah tetap satu untuk semua perangkat; paling banyak 5 token
  desktop aktif).
- **Satu akun, satu perangkat** (opsional, setting `cloud_single_device` = "1",
  diatur di Pengaturan → JenderalCode Cloud; `internal/api/deviceguard.go`): bila akun
  tanpa pass berbayar tersisa mengirim prompt dari token perangkat lain saat
  perangkat sebelumnya masih aktif (request mulai/selesai < 2 menit lalu),
  perangkat yang datang belakangan dikeluarkan: token dicabut (cache gate
  ikut dibersihkan) dan request dijawab 401 `device_conflict` berisi
  peringatan. Perangkat yang sedang bekerja tidak terganggu. Email Unsoed dan
  akun dengan pass berbayar dikecualikan. Status di memori (hilang saat restart).

## Metering (`/v1/chat/completions`, `/v1/messages`)

Untuk user `prepaid` saja: sebelum diteruskan, satu request dipesan secara
atomik (`UPDATE … WHERE requests_used < requests_total AND cost_used_usd <
cost_cap_usd AND expires_at > now`, dicek `RowsAffected`).

| Kondisi | Respons |
| --- | --- |
| Tidak ada pass aktif / semua habis | `402` `insufficient_quota` / `no_active_pass` (Anthropic: `billing_error`) |
| Model tidak dicakup pass aktif mana pun | `403` `model_not_allowed` |
| Upstream gagal, stream kosong, atau batal sebelum token pertama | pesanan dikembalikan |
| Sukses | pesanan tetap; biaya (token × harga model) ditambahkan ke pass |

Biaya dihitung dari `price_in_per_1m` / `price_out_per_1m` model, jadi **harga
wajib diisi** untuk setiap model yang dijual. `/v1/models` untuk akun prabayar
hanya menampilkan model yang dicakup pass aktif.

## Login desktop

`GET /desktop/login?port&state&code_challenge&code_challenge_method=S256&device`
→ Google (client & redirect URI `/google/callback` yang sama dengan login web)
→ `http://127.0.0.1:<port>/callback?code&state` → `POST /api/desktop/token`
(`code` + `code_verifier`). Kode sekali pakai, disimpan sebagai hash, TTL 5
menit; verifier yang salah ikut menghanguskan kode. Batas laju: `/desktop/login`
30/menit dan `/api/desktop/token` 20/menit per IP; pembuatan order 10/menit per
user, maksimal 3 order pending per user.

## SumoPod

Pengaturan (super admin, `PUT /api/admin/settings`):

| Key | Isi |
| --- | --- |
| `sumopod_base_url` | default sandbox `https://api-pay-sandbox.sumopod.com`; ganti ke URL produksi saat siap |
| `sumopod_api_key` | header `X-Api-Key` — disimpan terenkripsi AES-256-GCM |
| `sumopod_webhook_secret` | `whsec_…` — disimpan terenkripsi |

Daftarkan URL webhook `https://<router>/api/billing/sumopod/webhook` di
dashboard SumoPod (mode tanda tangan Svix). Webhook diverifikasi
(HMAC-SHA256, toleransi ±5 menit) sebelum diparsing; `payment.completed`
menandai order lunas dan membuat pass dalam satu transaksi (idempoten, nominal
harus sama persis). Order pending yang lewat batas waktu ditandai `expired`
tiap menit; pembayaran yang tetap masuk setelahnya tetap dihormati.

Akun Unsoed (billing standard, login web): permintaan ke model Cloud
(`jenderal-model-flash`) dihitung di pass, bukan di kuota akun — pass gratis
`cloud_free_daily_requests_unsoed` (bawaan 200, migrasi 0011) per 5 jam plus
paket yang dibeli di aplikasi JenderalCode (order diizinkan untuk akun Unsoed).
Berlaku di semua jalur: `/v1` (API key/token desktop), `/api/me/chat` dan agen
chat. Model lain tetap memakai kuota akun per 5 jam (default 100 request, Unsoed 200). Jatah habis → `402 no_active_pass`
dengan pesan waktu reset dan cara membeli. `/api/me/usage` menyertakan `cloud`
(jatah, pass, paket) yang ditampilkan di Dashboard (kartu "Kuota
jenderal-model-flash" berisi cara membeli), Chat dan Kelola API.

Satu paket berbayar sekaligus: `POST /api/desktop/orders` menjawab `409
plan_active` selama pass berbayar masih berlaku (pass berjendela sampai
berakhir, pass lain sampai jatahnya habis), dan mengembalikan order pending
yang sama (`200`) untuk paket yang sama bila masih berlaku ≥ 10 menit.

Payload QRIS: respons `POST /api/v1/payments` produksi tidak berisi QR
(`payment_code` kosong; hanya `payment_link_url`). Router lalu mengambil
halaman checkout (`https`, hanya domain `pymnt.app`/`sumopod.com`), men-decode
SVG QR-nya (`internal/api/qrischeckout.go`, gozxing) dan hanya memakai hasil
yang lolos cek QRIS (awalan `000201` + CRC tag 63). Bila gagal, detail order
mencoba lagi paling cepat tiap menit; desktop tetap punya tombol halaman
pembayaran. Respons tanpa QR dicatat di log sebagai bentuk field saja.

Belum ada: pengecekan status ke SumoPod bila webhook tidak datang (endpoint
status belum terdokumentasi — lihat TODO di `internal/api/desktop.go`).
