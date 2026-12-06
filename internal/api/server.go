package api

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"fnsearch/internal/model"
	"fnsearch/internal/query"
	"fnsearch/internal/store"
)

// gatewayPrefix 是 fnOS 网关转发时保留的路径前缀（对应 ui/config 里 gatewayPrefix）。
const gatewayPrefix = "/app/fnsearch"

// 前端单页内嵌进二进制（app.tgz 里只需一个可执行文件）。
//
//go:embed www
var webFiles embed.FS

// Server HTTP 服务：/api/search、/api/stats、/api/facets、/ 静态前端。
// 同一 Handler 同时服务 TCP 与 unix socket（fnOS 网关两条入口共用）。
type Server struct {
	Store   store.Store
	Started time.Time
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /api/facets", s.handleFacets)

	sub, _ := fs.Sub(webFiles, "www")
	mux.Handle("/", http.FileServer(http.FS(sub)))
	return stripGatewayPrefix(mux)
}

// stripGatewayPrefix 剥离 fnOS 网关保留的路径前缀：
// 网关把 /app/fnsearch/xxx 原样转发到 unix socket（不剥前缀），
// 这里统一剥掉后再交给内部 mux，TCP 直连（无前缀）不受影响。
func stripGatewayPrefix(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.Path; p == gatewayPrefix || strings.HasPrefix(p, gatewayPrefix+"/") {
			np := "/" + strings.TrimPrefix(strings.TrimPrefix(p, gatewayPrefix), "/")
			r.URL.Path = np
		}
		h.ServeHTTP(w, r)
	})
}

// queryFromRequest 将 q + 侧栏筛选参数组装成完整 Query。
func queryFromRequest(r *http.Request) (*query.Query, error) {
	q, err := query.Parse(r.URL.Query().Get("q"))
	if err != nil {
		return nil, err
	}
	if so, ok := query.SortFrom(r.URL.Query().Get("sort")); ok {
		q.Sort = so
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			q.Limit = n
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			q.Offset = n
		}
	}
	q.Kind = validKind(r.URL.Query().Get("kind"))
	q.MT = validMT(r.URL.Query().Get("mt"))
	return q, nil
}

func validKind(k string) string {
	switch k {
	case "dir", "doc", "img", "vid", "aud", "arc", "oth":
		return k
	}
	return ""
}

func validMT(m string) string {
	switch m {
	case "today", "7d", "30d", "older":
		return m
	}
	return ""
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q, err := queryFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	res, err := s.Store.Search(q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{
		"total":  res.Total,
		"offset": q.Offset,
		"limit":  q.Limit,
		"items":  entryViews(res.Items),
	})
}

// handleFacets 侧栏两组计数；与 search 共用 q/kind/mt 参数。
func (s *Server) handleFacets(w http.ResponseWriter, r *http.Request) {
	q, err := queryFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fc, err := s.Store.Facets(q, q.Kind, q.MT)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, fc)
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	files, dirs, err := s.Store.Count()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lastReconcile, _, _ := s.Store.Meta("last_reconcile") // 首日对账前为空
	writeJSON(w, map[string]any{
		"files":         files,
		"dirs":          dirs,
		"lastReconcile": lastReconcile,
		"uptimeSeconds": int(time.Since(s.Started).Seconds()),
	})
}

type entryView struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	IsDir bool   `json:"isDir"`
	Kind  string `json:"kind"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
	RawMT string `json:"modTime"`
}

func entryViews(items []model.Entry) []entryView {
	out := make([]entryView, 0, len(items))
	for _, e := range items {
		out = append(out, entryView{
			Path:  e.Path,
			Name:  e.Name,
			IsDir: e.IsDir,
			Kind:  model.KindOf(e.Name, e.IsDir),
			Size:  e.Size,
			Mtime: e.Mtime,
			RawMT: e.ModTime().Format(time.RFC3339),
		})
	}
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
