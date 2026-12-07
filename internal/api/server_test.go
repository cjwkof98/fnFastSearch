package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestStripGatewayPrefix v1.4.2：统一网关原样转发 /app/fnFastSearch/xxx（不剥前缀），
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
