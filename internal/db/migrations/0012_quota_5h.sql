-- Kuota harian diganti kuota per 5 jam (pemakaian kembali 0 setiap 5 jam).
-- Kuota default: 100 request per 5 jam, akun Unsoed 200. Kuota khusus
-- (custom) dan kuota key memakai angka yang sama, periodenya jadi 5 jam.
-- reset_at dikosongkan: worker langsung menjadwalkan jendela pertama dan
-- menolkan pemakaian. Tabel dibangun ulang karena CHECK periode.
UPDATE settings
SET value = json_set(json_remove(value, '$.day'), '$."5h"',
                     json_set(json_extract(value, '$.day'), '$.request_limit', 100))
WHERE key = 'default_quota' AND json_valid(value) AND json_extract(value, '$.day') IS NOT NULL;

CREATE TABLE quotas_new (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    scope          TEXT NOT NULL CHECK (scope IN ('user','key')),
    scope_id       INTEGER NOT NULL,
    period         TEXT NOT NULL CHECK (period IN ('5h','month')),
    token_limit    INTEGER NOT NULL DEFAULT 0, -- 0 = tak terbatas
    request_limit  INTEGER NOT NULL DEFAULT 0,
    cost_limit_usd REAL NOT NULL DEFAULT 0,
    used_tokens    INTEGER NOT NULL DEFAULT 0,
    used_requests  INTEGER NOT NULL DEFAULT 0,
    used_cost      REAL NOT NULL DEFAULT 0,
    reset_at       TEXT NOT NULL DEFAULT '',
    source         TEXT NOT NULL DEFAULT 'custom',
    UNIQUE (scope, scope_id, period)
);

INSERT INTO quotas_new (id, scope, scope_id, period, token_limit, request_limit, cost_limit_usd,
                        used_tokens, used_requests, used_cost, reset_at, source)
SELECT id, scope, scope_id, period, token_limit, request_limit, cost_limit_usd,
       used_tokens, used_requests, used_cost, reset_at, source
FROM quotas WHERE period = 'month';

INSERT INTO quotas_new (id, scope, scope_id, period, token_limit, request_limit, cost_limit_usd,
                        used_tokens, used_requests, used_cost, reset_at, source)
SELECT id, scope, scope_id, '5h', token_limit,
       CASE
           WHEN scope = 'user' AND source = 'default' THEN
               CASE WHEN scope_id IN (SELECT id FROM users
                                      WHERE lower(email) LIKE '%@unsoed.ac.id' OR lower(email) LIKE '%@mhs.unsoed.ac.id')
                    THEN 200 ELSE 100 END
           ELSE request_limit
       END,
       cost_limit_usd, 0, 0, 0, '', source
FROM quotas WHERE period = 'day';

DROP TABLE quotas;
ALTER TABLE quotas_new RENAME TO quotas;
CREATE INDEX IF NOT EXISTS idx_quotas_scope ON quotas(scope, scope_id);
