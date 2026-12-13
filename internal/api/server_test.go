package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestStripGatewayPrefix v0.4.2：统一网关原样转发 /app/fnFastSearch/xxx（不剥前缀），
// 内部 mux 前必须剥离；TCP 直连与相似前缀路径不受影响。
func TestStripGatewayPrefix(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/app/fnFastSearch", "/"},
		{"/app/fnFastSearch/", "/"},
		{"/app/fnFastSearch/api/stats", "/api/stats"},
		{"/app/fnFastSearch/api/search?q=x", "/api/search"},
		{"/api/stats", "/api/stats"}, // TCP 直连无前缀
		{"/", "/"},
		{"/app/fnFastSearchOther/x", "/app/fnFastSearchOther/x"}, // 相似前缀不剥
		{"/app/fnsearch/api/stats", "/app/fnsearch/api/stats"},   // 大小写敏感，旧小写前缀不再生效
	}
	var got string
	h := stripGatewayPrefix(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
	}))
	for _, c := range cases {
		got = ""
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", c.in, nil))
		if got != c.want {
			t.Errorf("%s → %s，期望 %s", c.in, got, c.want)
		}
	}
}

func TestQueryFromRequestWithTotal(t *testing.T) {
	q, err := queryFromRequest(httptest.NewRequest("GET", "/api/search?q=report&offset=100&withTotal=0", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !q.SkipTotal || q.Offset != 100 {
		t.Errorf("withTotal=0 应仅对加载更多跳过总数：%+v", q)
	}
	q, err = queryFromRequest(httptest.NewRequest("GET", "/api/search?q=report", nil))
	if err != nil {
		t.Fatal(err)
	}
	if q.SkipTotal {
		t.Error("默认请求仍应返回精确总数")
	}
}

func TestRequireGatewayUserMissingHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/stats", nil)
	requireGatewayUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("未携带网关用户头时不应进入业务处理器")
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("缺少 X-Trim-Userid 应返回 401，实际 %d", rec.Code)
	}
}

func TestRequireGatewayUserNonAdminPostSettings(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/settings", nil)
	req.Header.Set("X-Trim-Userid", "1000")
	req.Header.Set("X-Trim-Isadmin", "false")
	requireGatewayUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("非管理员不应能修改设置")
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("非管理员 POST /api/settings 应返回 403，实际 %d", rec.Code)
	}
}

func TestRequireGatewayUserAdminAllowed(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/settings", nil)
	req.Header.Set("X-Trim-Userid", "1000")
	req.Header.Set("X-Trim-Isadmin", "true")
	requireGatewayUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("管理员应能通过鉴权，实际 %d", rec.Code)
	}
}
