// retryafter_dojson_test.go 钉住 doJSON（refresh / billing 等非 chat 请求）失败
// 时也解析 Retry-After：保活窗口据此决定重试等待，不靠猜。
package upstream

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestRefreshErrorParsesRetryAfter(t *testing.T) {
	c := testClient(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/token/refresh") {
			return nil, errors.New("wrong path: " + r.URL.Path)
		}
		resp := jsonResp(429, `{"error_msg":"Too Many Requests"}`)
		resp.Header.Set("Retry-After", "7")
		return resp, nil
	})
	err := c.RefreshToken(&auth.Auth{AccessToken: "at", RefreshToken: "rt", ExpiresAt: 1})
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("want *Error, got %T: %v", err, err)
	}
	if ue.Kind != ErrSoftRate {
		t.Fatalf("kind=%v want ErrSoftRate", ue.Kind)
	}
	if ue.RetryAfter != 7*time.Second {
		t.Fatalf("RetryAfter=%v want 7s", ue.RetryAfter)
	}
}
