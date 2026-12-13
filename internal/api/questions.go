package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Daftar pertanyaan user ke AI untuk halaman detail user (admin): pesan user
// terakhir dari isi request API yang dicatat (request_logs.content_debug,
// hanya bila pencatatan isi menyala, disimpan 7 hari) dan pesan user di chat
// web. Satu pertanyaan bisa memicu banyak request (agen yang memakai tool):
// request berurutan dengan pertanyaan yang sama digabung. Setiap akses
// tercatat di audit log, seperti membuka isi satu log.

const (
	maxQuestionScan   = 3000 // baris log berisi yang diperiksa
	maxQuestionsShown = 200
	maxQuestionRunes  = 4000
	attachedMarker    = "\n\n--- Attached files ---"
	compactionMarker  = "📋 **Summary of earlier conversation**"
)

type userQuestion struct {
	Source string `json:"source"` // desktop | api | chat
	// Kind question (pertanyaan user) | enhance (Enhance prompt) | commit
	// (pesan commit AI): dua yang terakhir dikirim aplikasi JenderalCode.
	Kind      string `json:"kind"`
	TS        string `json:"ts"` // terbaru
	FirstTS   string `json:"first_ts"`
	Question  string `json:"question"`
	Model     string `json:"model"`
	Requests  int    `json:"requests"`
	Attached  bool   `json:"attached,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	LogID     int64  `json:"log_id,omitempty"`
	KeyName   string `json:"key_name,omitempty"`
	KeyPrefix string `json:"key_prefix,omitempty"`
	ConvID    int64  `json:"conversation_id,omitempty"`
	ConvTitle string `json:"conversation_title,omitempty"`
	sortAt    time.Time
}

// questionText teks pertanyaan dari pesan user terakhir; kosong bila tidak ada.
func questionText(msgs []loggedMessage) (text string, attached bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "user" || strings.TrimSpace(msgs[i].Content) == "" {
			continue
		}
		text = msgs[i].Content
		break
	}
	if i := strings.Index(text, attachedMarker); i >= 0 {
		text, attached = text[:i], true
	}
	// ringkasan percakapan lama (aplikasi JenderalCode) digabung di depan
	// permintaan: ambil bagian setelah ringkasan bila ada
	if strings.HasPrefix(text, compactionMarker) {
		if i := strings.LastIndex(text, "\n\n"); i >= 0 && i+2 < len(text) {
			text = text[i+2:]
		}
	}
	return strings.TrimSpace(text), attached
}

// requestKind mengenali request otomatis aplikasi JenderalCode dan
// mengembalikan teks yang ditampilkan untuknya.
func requestKind(text string) (kind, shown string) {
	switch {
	case strings.HasPrefix(text, "Project: ") && strings.Contains(text, "\n<draft>\n"):
		draft := text[strings.Index(text, "\n<draft>\n")+len("\n<draft>\n"):]
		return "enhance", strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(draft), "</draft>"))
	case (strings.HasPrefix(text, "Branch: ") || strings.HasPrefix(text, "Changes: ")) && strings.Contains(text, "\n<diff>\n"):
		head := text
		if i := strings.Index(head, "\n<"); i >= 0 {
			head = head[:i]
		}
		return "commit", strings.TrimSpace(head)
	}
	return "question", text
}

func clipRunes(s string, n int) (string, bool) {
	r := []rune(s)
	if len(r) <= n {
		return s, false
	}
	return string(r[:n]) + "…", true
}

func parseTS(s string) time.Time {
	for _, f := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(f, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// handleUserQuestions GET /api/admin/users/{id}/questions.
func (a *App) handleUserQuestions(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	owner, ok := a.manageable(w, r, id)
	if !ok {
		return
	}
	out := []*userQuestion{}
	loc := a.questionLocation()

	// ?day=YYYY-MM-DD (zona waktu JR_TZ): hanya pertanyaan hari itu.
	// Batas waktu ditulis tanpa zona agar perbandingan teks cocok dengan
	// request_logs.ts (RFC3339 UTC) maupun messages.created_at (SQLite UTC).
	logFrom, logTo, msgFrom, msgTo := "", "\uffff", "", "\uffff"
	day := r.URL.Query().Get("day")
	if day != "" {
		d, err := time.ParseInLocation("2006-01-02", day, loc)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "day harus berformat YYYY-MM-DD"})
			return
		}
		from, to := d.UTC(), d.AddDate(0, 0, 1).UTC()
		logFrom, logTo = from.Format("2006-01-02T15:04:05"), to.Format("2006-01-02T15:04:05")
		msgFrom, msgTo = from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05")
	}

	rows, err := a.st.DB.Query(`SELECT l.id, l.ts, l.requested_model, l.key_id, COALESCE(k.name, ''), COALESCE(k.prefix, ''), COALESCE(k.kind, ''), l.content_debug
		FROM request_logs l LEFT JOIN api_keys k ON k.id = l.key_id
		WHERE l.user_id = ? AND l.content_debug != '' AND l.key_id IS NOT NULL AND l.ts >= ? AND l.ts < ?
		ORDER BY l.id DESC LIMIT ?`, id, logFrom, logTo, maxQuestionScan)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	var last *userQuestion
	var lastKey int64 = -1
	for rows.Next() {
		var logID int64
		var keyID sql.NullInt64
		var ts, model, keyName, keyPrefix, keyKind, content string
		if err := rows.Scan(&logID, &ts, &model, &keyID, &keyName, &keyPrefix, &keyKind, &content); err != nil {
			continue
		}
		var c contentLog
		if json.Unmarshal([]byte(content), &c) != nil {
			continue
		}
		q, attached := questionText(c.Request.Messages)
		if q == "" {
			continue
		}
		kind, q := requestKind(q)
		q, cut := clipRunes(q, maxQuestionRunes)
		source := "api"
		if keyKind == "desktop" {
			source = "desktop"
		}
		// baris diurutkan dari yang terbaru: request lebih lama dengan
		// pertanyaan & key yang sama adalah langkah agen yang sama
		if last != nil && last.Question == q && lastKey == keyID.Int64 {
			last.Requests++
			last.FirstTS = ts
			continue
		}
		last = &userQuestion{Source: source, Kind: kind, TS: ts, FirstTS: ts, Question: q, Model: model, Requests: 1,
			Attached: attached, Truncated: cut, LogID: logID, KeyName: keyName, KeyPrefix: keyPrefix, sortAt: parseTS(ts)}
		lastKey = keyID.Int64
		out = append(out, last)
	}
	rows.Close()

	crow, err := a.st.DB.Query(`SELECT m.created_at, m.content, COALESCE(NULLIF(m.model, ''), c.model), c.id, c.title
		FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE c.user_id = ? AND m.role = 'user' AND trim(m.content) != '' AND m.created_at >= ? AND m.created_at < ?
		ORDER BY m.id DESC LIMIT ?`, id, msgFrom, msgTo, maxQuestionsShown)
	if err == nil {
		for crow.Next() {
			var ts, content, model, title string
			var convID int64
			if crow.Scan(&ts, &content, &model, &convID, &title) != nil {
				continue
			}
			q, cut := clipRunes(strings.TrimSpace(content), maxQuestionRunes)
			out = append(out, &userQuestion{Source: "chat", Kind: "question", TS: ts, FirstTS: ts, Question: q, Model: model, Requests: 1,
				Truncated: cut, ConvID: convID, ConvTitle: title, sortAt: parseTS(ts)})
		}
		crow.Close()
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].sortAt.After(out[j].sortAt) })
	if len(out) > maxQuestionsShown {
		out = out[:maxQuestionsShown]
	}
	a.audit(r, "user.questions.view", "users/"+fmtInt(id), nil, map[string]string{"owner": owner.Email})
	writeJSON(w, 200, map[string]any{
		"questions":      out,
		"day":            day,
		"days":           a.questionDays(id, loc),
		"tz":             loc.String(),
		"logging":        a.contentLogging(id, nil),
		"retention_days": int(contentRetention / (24 * time.Hour)),
	})
}

func (a *App) questionLocation() *time.Location {
	if l, err := time.LoadLocation(a.cfg.TZ); err == nil {
		return l
	}
	return time.UTC
}

type questionDay struct {
	Day      string `json:"day"`
	Requests int    `json:"requests"` // request API berisi (bukan jumlah pertanyaan)
	Chats    int    `json:"chats"`    // pesan user di chat web
}

// questionDays hari (zona waktu JR_TZ) yang punya catatan, terbaru dulu:
// request berisi selama masa simpan isi, dan pesan chat web 90 hari terakhir.
func (a *App) questionDays(userID int64, loc *time.Location) []questionDay {
	counts := map[string]*questionDay{}
	add := func(ts string, chat bool) {
		t := parseTS(ts)
		if t.IsZero() {
			return
		}
		d := t.In(loc).Format("2006-01-02")
		c := counts[d]
		if c == nil {
			c = &questionDay{Day: d}
			counts[d] = c
		}
		if chat {
			c.Chats++
		} else {
			c.Requests++
		}
	}
	if rows, err := a.st.DB.Query(`SELECT ts FROM request_logs WHERE user_id = ? AND content_debug != '' AND key_id IS NOT NULL`, userID); err == nil {
		for rows.Next() {
			var ts string
			if rows.Scan(&ts) == nil {
				add(ts, false)
			}
		}
		rows.Close()
	}
	since := time.Now().AddDate(0, 0, -90).UTC().Format("2006-01-02 15:04:05")
	if rows, err := a.st.DB.Query(`SELECT m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE c.user_id = ? AND m.role = 'user' AND m.created_at >= ?`, userID, since); err == nil {
		for rows.Next() {
			var ts string
			if rows.Scan(&ts) == nil {
				add(ts, true)
			}
		}
		rows.Close()
	}
	out := make([]questionDay, 0, len(counts))
	for _, c := range counts {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day > out[j].Day })
	return out
}
