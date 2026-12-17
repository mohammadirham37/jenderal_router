package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jenderal/jenderalrouter/internal/store"
)

func TestDesktopAPIKeys(t *testing.T) {
	app, st, stdKey := appTestEnv(t)
	h := app.Handler()
	u, tok := prepaidKey(t, st, "kunci@gmail.com")
	_, otherTok := prepaidKey(t, st, "lain@gmail.com")

	if w := doJSON(t, h, "GET", "/api/desktop/keys", stdKey, nil); w.Code != 401 {
		t.Fatalf("key standard tidak boleh mengelola: %d", w.Code)
	}
	w := doJSON(t, h, "GET", "/api/desktop/keys", tok, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"keys":[]`) || !strings.Contains(w.Body.String(), `"max_keys":5`) {
		t.Fatalf("daftar awal = %d %s (token perangkat tidak boleh ikut)", w.Code, w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/api/desktop/keys", tok, []byte(`{"name":"  \t "}`)); w.Code != 400 {
		t.Fatalf("nama kosong: %d", w.Code)
	}

	w = doJSON(t, h, "POST", "/api/desktop/keys", tok, []byte(`{"name":"  OpenCode   laptop "}`))
	if w.Code != 201 {
		t.Fatalf("buat = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Key       desktopKeyView `json:"key"`
		Plaintext string         `json:"plaintext"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Key.Name != "OpenCode laptop" || created.Plaintext == "" || !created.Key.HasSecret {
		t.Fatalf("hasil buat = %+v", created)
	}
	k, err := st.GetAPIKey(created.Key.ID)
	if err != nil || k.UserID != u.ID || k.Kind == store.KeyKindDesktop {
		t.Fatalf("key tersimpan = %+v %v", k, err)
	}
	// key baru langsung bisa dipakai di /v1
	if w := doJSON(t, h, "GET", "/v1/usage/me", created.Plaintext, nil); w.Code != 200 {
		t.Fatalf("key baru di /v1: %d %s", w.Code, w.Body.String())
	}
	// salin ulang: hanya pemilik
	path := fmt.Sprintf("/api/desktop/keys/%d", created.Key.ID)
	if w := doJSON(t, h, "GET", path+"/reveal", tok, nil); w.Code != 200 || !strings.Contains(w.Body.String(), created.Plaintext) {
		t.Fatalf("reveal = %d", w.Code)
	}
	if w := doJSON(t, h, "GET", path+"/reveal", otherTok, nil); w.Code != 404 {
		t.Fatalf("reveal user lain = %d", w.Code)
	}
	if w := doJSON(t, h, "DELETE", path, otherTok, nil); w.Code != 404 {
		t.Fatalf("hapus user lain = %d", w.Code)
	}
	// token perangkat sendiri tidak bisa dicabut lewat sini
	dev, _ := st.ListKeysByUser(u.ID)
	for _, d := range dev {
		if d.Kind == store.KeyKindDesktop {
			if w := doJSON(t, h, "DELETE", fmt.Sprintf("/api/desktop/keys/%d", d.ID), tok, nil); w.Code != 404 {
				t.Fatalf("cabut token perangkat = %d", w.Code)
			}
		}
	}
	// batas key aktif
	for i := 1; i < maxUserAPIKeys; i++ {
		if w := doJSON(t, h, "POST", "/api/desktop/keys", tok, []byte(`{"name":"k"}`)); w.Code != 201 {
			t.Fatalf("buat ke-%d = %d", i+1, w.Code)
		}
	}
	if w := doJSON(t, h, "POST", "/api/desktop/keys", tok, []byte(`{"name":"lebih"}`)); w.Code != 409 || errCode(t, w) != "key_limit" {
		t.Fatalf("lewat batas = %d %s", w.Code, w.Body.String())
	}
	// cabut → tidak berlaku lagi, hilang dari daftar, slot kembali
	if w := doJSON(t, h, "DELETE", path, tok, nil); w.Code != 204 {
		t.Fatalf("cabut = %d", w.Code)
	}
	if w := doJSON(t, h, "GET", "/v1/usage/me", created.Plaintext, nil); w.Code != 401 {
		t.Fatalf("key dicabut masih jalan: %d", w.Code)
	}
	if w := doJSON(t, h, "DELETE", path, tok, nil); w.Code != 404 {
		t.Fatalf("cabut dua kali = %d", w.Code)
	}
	w = doJSON(t, h, "GET", "/api/desktop/keys", tok, nil)
	if strings.Contains(w.Body.String(), "OpenCode laptop") {
		t.Fatalf("key dicabut masih tampil: %s", w.Body.String())
	}
	if w := doJSON(t, h, "POST", "/api/desktop/keys", tok, []byte(`{"name":"baru"}`)); w.Code != 201 {
		t.Fatalf("buat setelah cabut = %d", w.Code)
	}
}

func TestCleanKeyName(t *testing.T) {
	if got := cleanKeyName("a\x00b  c\n" + strings.Repeat("x", 60)); got != "a b c "+strings.Repeat("x", 34) {
		t.Fatalf("cleanKeyName = %q", got)
	}
}
