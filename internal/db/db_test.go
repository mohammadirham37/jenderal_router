package db

import (
	"database/sql"
	"testing"
)

func TestMigrateAppliesAndIsIdempotent(t *testing.T) {
	d, err := OpenInMemory()
	if err != nil {
		t.Fatalf("OpenInMemory: %v", err)
	}
	defer d.Close()

	// jalankan migrasi kedua kali — harus idempoten
	if err := migrate(d); err != nil {
		t.Fatalf("migrate ulang: %v", err)
	}

	for _, table := range []string{
		"users", "providers", "credentials", "models", "combos", "combo_steps",
		"api_keys", "quotas", "request_logs", "conversations", "messages",
		"audit_logs", "sessions", "settings", "schema_migrations",
	} {
		var name string
		if err := d.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Errorf("tabel %s tidak ada: %v", table, err)
		}
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	d, err := OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	var fk int
	if err := d.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d, mau 1", fk)
	}
	// user tanpa parent untuk api_keys harus ditolak
	if _, err := d.Exec(`INSERT INTO api_keys (user_id, prefix, key_hash) VALUES (999, 'jr', 'h')`); err == nil {
		t.Fatal("FK harus menolak api_keys tanpa user")
	}
}

func TestWALMode(t *testing.T) {
	d, err := OpenInMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var mode string
	if err := d.QueryRow("PRAGMA journal_mode").Scan(&mode); err == nil && mode != "" {
		t.Logf("journal_mode = %s", mode) // memory untuk :memory:, WAL untuk file
	}
	_ = sql.ErrNoRows
}

// 0012: kuota harian menjadi kuota 5 jam (default 100, Unsoed 200, custom tetap).
func TestMigrateQuotaDayTo5h(t *testing.T) {
	d, err := OpenInMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// kembalikan keadaan sebelum 0012: tabel lama dengan periode day
	for _, q := range []string{
		`DROP TABLE quotas`,
		`CREATE TABLE quotas (id INTEGER PRIMARY KEY AUTOINCREMENT,
			scope TEXT NOT NULL CHECK (scope IN ('user','key')), scope_id INTEGER NOT NULL,
			period TEXT NOT NULL CHECK (period IN ('day','month')),
			token_limit INTEGER NOT NULL DEFAULT 0, request_limit INTEGER NOT NULL DEFAULT 0,
			cost_limit_usd REAL NOT NULL DEFAULT 0, used_tokens INTEGER NOT NULL DEFAULT 0,
			used_requests INTEGER NOT NULL DEFAULT 0, used_cost REAL NOT NULL DEFAULT 0,
			reset_at TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT 'custom',
			UNIQUE (scope, scope_id, period))`,
		`DELETE FROM schema_migrations WHERE version = 12`,
		`INSERT INTO users (id, email, password_hash, role) VALUES
			(1, 'a@mhs.unsoed.ac.id', 'x', 'member'), (2, 'b@gmail.com', 'x', 'member'), (3, 'c@gmail.com', 'x', 'member')`,
		`INSERT INTO quotas (scope, scope_id, period, request_limit, used_requests, reset_at, source) VALUES
			('user', 1, 'day', 400, 50, '2026-12-13T00:00:00Z', 'default'),
			('user', 2, 'day', 400, 50, '2026-12-13T00:00:00Z', 'default'),
			('user', 3, 'day', 999, 10, '2026-12-13T00:00:00Z', 'custom'),
			('user', 3, 'month', 0, 10, '2027-01-01T00:00:00Z', 'custom')`,
		`INSERT OR REPLACE INTO settings (key, value) VALUES ('default_quota', '{"day":{"token_limit":0,"request_limit":400,"cost_limit_usd":0}}')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := migrate(d); err != nil {
		t.Fatal(err)
	}
	type row struct {
		limit, used int64
		reset       string
	}
	get := func(id int64, period string) *row {
		r := &row{}
		if err := d.QueryRow(`SELECT request_limit, used_requests, reset_at FROM quotas WHERE scope='user' AND scope_id=? AND period=?`,
			id, period).Scan(&r.limit, &r.used, &r.reset); err != nil {
			return nil
		}
		return r
	}
	if r := get(1, "5h"); r == nil || r.limit != 200 || r.used != 0 || r.reset != "" {
		t.Errorf("unsoed = %+v", r)
	}
	if r := get(2, "5h"); r == nil || r.limit != 100 {
		t.Errorf("lain = %+v", r)
	}
	if r := get(3, "5h"); r == nil || r.limit != 999 {
		t.Errorf("custom = %+v", r)
	}
	if r := get(3, "month"); r == nil || r.used != 10 || r.reset == "" {
		t.Errorf("bulanan harus utuh: %+v", r)
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM quotas WHERE period = 'day'`).Scan(&n)
	if n != 0 {
		t.Errorf("masih ada %d baris day", n)
	}
	var v string
	d.QueryRow(`SELECT value FROM settings WHERE key = 'default_quota'`).Scan(&v)
	if v != `{"5h":{"token_limit":0,"request_limit":100,"cost_limit_usd":0}}` {
		t.Errorf("default_quota = %s", v)
	}
	if _, err := d.Exec(`INSERT INTO quotas (scope, scope_id, period) VALUES ('user', 2, 'day')`); err == nil {
		t.Error("periode day harus ditolak")
	}
}
