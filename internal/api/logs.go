package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// queryLogs mengambil log request dengan filter (FR-5.1) sebagai peta baris.
// Isi prompt tidak disertakan — hanya penanda has_content; isinya diambil
// lewat endpoint terpisah yang tercatat di audit (NFR-14).
func (a *App) queryLogs(from, to, user, providerName, status string, limit int) ([]map[string]string, error) {
	where := []string{"l.ts >= ?", "l.ts < ?"}
	args := []any{from, to}
	if user != "" {
		// id persis atau potongan email
		if _, err := strconv.ParseInt(user, 10, 64); err == nil {
			where = append(where, "l.user_id = ?")
			args = append(args, user)
		} else {
			where = append(where, "u.email LIKE ?")
			args = append(args, "%"+user+"%")
		}
	}
	if providerName != "" {
		where = append(where, "l.provider_name = ?")
		args = append(args, providerName)
	}
	if status != "" {
		if strings.HasSuffix(status, "xx") && len(status) == 3 {
			// pola "4xx"/"5xx"
			prefix := status[:1]
			where = append(where, "substr(CAST(l.status AS TEXT),1,1) = ?")
			args = append(args, prefix)
		} else {
			where = append(where, "CAST(l.status AS TEXT) = ?")
			args = append(args, status)
		}
	}
	query := `SELECT l.id, l.ts, COALESCE(CAST(l.user_id AS TEXT),''), COALESCE(CAST(l.key_id AS TEXT),''),
		l.requested_model, l.provider_name, l.model_name, CAST(l.status AS TEXT), l.error_code,
		CAST(l.latency_ms AS TEXT), CAST(l.ttft_ms AS TEXT), CAST(l.tokens_in AS TEXT), CAST(l.tokens_out AS TEXT),
		CAST(l.cost_usd AS TEXT), CAST(l.attempts AS TEXT),
		CASE WHEN l.content_debug != '' THEN 'true' ELSE '' END,
		COALESCE(u.email,''), COALESCE(u.role,''), COALESCE(k.name,''), COALESCE(k.prefix,'')
		FROM request_logs l
		LEFT JOIN users u ON u.id = l.user_id
		LEFT JOIN api_keys k ON k.id = l.key_id
		WHERE ` + strings.Join(where, " AND ") + ` ORDER BY l.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := a.st.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := []string{"id", "ts", "user_id", "key_id", "requested_model", "provider_name", "model_name",
		"status", "error_code", "latency_ms", "ttft_ms", "tokens_in", "tokens_out", "cost_usd", "attempts", "has_content",
		"user_email", "user_role", "key_name", "key_prefix"}
	out := []map[string]string{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := map[string]string{}
		for i, c := range cols {
			if v, ok := vals[i].([]byte); ok {
				m[c] = string(v)
			} else if vals[i] != nil {
				m[c] = stringOf(vals[i])
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func stringOf(v any) string {
	type stringer interface{ String() string }
	if s, ok := v.(stringer); ok {
		return s.String()
	}
	b, err := marshalJSON(v)
	if err != nil {
		return ""
	}
	return trimQuotes(string(b))
}

func marshalJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

func trimQuotes(s string) string {
	s = strings.TrimPrefix(s, `"`)
	return strings.TrimSuffix(s, `"`)
}

var _ = time.Now
var _ = http.MethodGet
