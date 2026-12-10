// deadsession_test.go 钉住「登录态已失效」的识别口径。
//
// 背景（2026-12-10 线上）：CN 账号池的 refresh token 被上游批量吊销后，签到与余额
// 全部收到网关层 HTML 401（openresty / apisix），没有业务码 12153。此时重试、
// 冷却、换号都无意义，只有重新登录能恢复；面板必须据此把「签到失败」与
// 「账号需要重登」区分开，不能把 401 包装成「签到完成」。
package upstream

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestIsDeadSessionError(t *testing.T) {
	gateway := `<html><head><title>401 Authorization Required</title></head><body><center><h1>401 Authorization Required</h1></center><hr><center>openresty</center></body></html>`

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"吊销业务码 12153", &Error{Kind: ErrSessionDead, Status: http.StatusUnauthorized,
			Msg: `{"code":12153,"msg":"12153:refresh token failed:idsvc token: invalid_grant: refresh token revoked (http 401)"}`}, true},
		{"Offline user session", &Error{Kind: ErrSessionDead, Status: http.StatusUnauthorized,
			Msg: `{"code":12153,"msg":"Offline user session not found"}`}, true},
		{"网关 HTML 401（openresty）", &Error{Kind: ErrClient, Status: http.StatusUnauthorized, Msg: gateway}, true},
		{"网关 HTML 401（apisix）", &Error{Kind: ErrClient, Status: http.StatusUnauthorized,
			Msg: `<html><body>401 Authorization Required <em>Powered by <a href="https://apisix.apache.org/">apisix</a></em></body></html>`}, true},
		{"普通 500 不是登录态问题", &Error{Kind: ErrServer, Status: http.StatusInternalServerError, Msg: "internal error"}, false},
		{"429 限流不是登录态问题", &Error{Kind: ErrSoftRate, Status: http.StatusTooManyRequests, Msg: "rate limit"}, false},
		{"402 余额耗尽不是登录态问题", &Error{Kind: ErrHardCredit, Status: http.StatusPaymentRequired, Msg: "credits exhausted"}, false},
		{"未分类的裸 error 不误判", errors.New("dial tcp: i/o timeout"), false},
		{"包装后仍能识别", fmt.Errorf("checkin: %w", &Error{Kind: ErrSessionDead, Status: http.StatusUnauthorized,
			Msg: `{"code":12153,"msg":"Offline user session not found"}`}), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDeadSessionError(tc.err); got != tc.want {
				t.Errorf("IsDeadSessionError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
