// token_expiry_status_test.go 钉住 Status.TokenExpiresAt：login 态到期时刻透出给
// 面板（到期前告警），未知（0）时为 nil 且 JSON 省略。
package pool

import (
	"encoding/json"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestStatusTokenExpiresAt(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 1799157600})
	p.Add(&auth.Auth{UID: "u2", AccessToken: "at", RefreshToken: "rt"})

	st, _ := p.Status("u1")
	if st.TokenExpiresAt == nil || st.TokenExpiresAt.Unix() != 1799157600 {
		t.Fatalf("u1 token_expires_at=%v want 1799157600", st.TokenExpiresAt)
	}
	st2, _ := p.Status("u2")
	if st2.TokenExpiresAt != nil {
		t.Fatalf("u2 未知到期时间应为 nil: %v", st2.TokenExpiresAt)
	}
	raw, err := json.Marshal(st2)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" {
		t.Fatal("empty json")
	}
	if contains(raw, "token_expires_at") {
		t.Fatalf("未知到期时间不应输出字段: %s", raw)
	}
}

func contains(b []byte, s string) bool {
	for i := 0; i+len(s) <= len(b); i++ {
		if string(b[i:i+len(s)]) == s {
			return true
		}
	}
	return false
}
