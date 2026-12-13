package api

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fnsearch/internal/config"
	"fnsearch/internal/metrics"
	"fnsearch/internal/model"
	"fnsearch/internal/progress"
	"fnsearch/internal/query"
	"fnsearch/internal/reconcile"
	"fnsearch/internal/settings"
	"fnsearch/internal/store"
)

// gatewayPrefix 是 fnOS 统一网关转发时保留的路径前缀（对应 ui/config 里 gatewayPrefix，
// 官方要求 /app/{appname}，大小写与 manifest.appname 一致）。
const gatewayPrefix = "/app/fnFastSearch"

// 前端单页内嵌进二进制（app.tgz 里只需一个可执行文件）。
//
//go:embed www
var webFiles embed.FS

// Server HTTP 服务：/api/search、/api/stats、/api/facets、/api/settings、/api/progress、/api/scan、/ 静态前端。
// 同一 Handler 同时服务 TCP 与 unix socket（fnOS 网关两条入口共用）。
// 设置/进度/扫描能力由 main 注入闭包，api 包不持有调度与采集细节。
type Server struct {
	Store        store.Store
	Started      time.Time
	DBPath       string                        // 索引库路径（progress 展示体积）
	Prog         *progress.Tracker             // 进度/事件/历史/最近索引
	Settings     func() settings.Settings      // 读当前设置
	SaveSettings func(settings.Settings) error // 校验+落库+热生效
	Scan         func(mode string) error       // 触发全量 diff（reconcile.ErrBusy=409）
	Watches      func() int                    // monitor watch 目录数
	Roots        func() []string               // 当前索引根（设置热更新；0 个=前端引导，v0.5）
	Metrics      *metrics.Sampler              // 按需资源采样（v0.4，仅性能页打开期间运行）
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /api/facets", s.handleFacets)
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("POST /api/settings", s.handleSaveSettings)
	mux.HandleFunc("GET /api/progress", s.handleProgress)
	mux.HandleFunc("POST /api/scan", s.handleScan)
	mux.HandleFunc("GET /api/metrics", s.handleMetrics)
	mux.HandleFunc("POST /api/metrics/stop", s.handleMetricsStop)
	mux.HandleFunc("GET /api/roots", s.handleRoots)

	sub, _ := fs.Sub(webFiles, "www")
	mux.Handle("/", http.FileServer(http.FS(sub)))
	return stripGatewayPrefix(requireGatewayUser(mux))
}

// requireGatewayUser 统一网关鉴权中间件：
// 1. 所有请求必须携带网关转发的 X-Trim-Userid，未登录/直连请求一律 401；
// 2. 修改设置、触发扫描、停止性能采样等管理动作要求 X-Trim-Isadmin=true，非管理员 403。
// 网关本身已校验 NAS 登录态；这里再补一层业务侧最小权限，防止绕过网关直连。
func requireGatewayUser(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("X-Trim-Userid")) == "" {
			http.Error(w, "未登录或缺少网关用户信息", http.StatusUnauthorized)
			return
		}
		if requiresAdmin(r) && !isGatewayAdmin(r) {
			http.Error(w, "需要管理员权限", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func isGatewayAdmin(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Trim-Isadmin")), "true")
}

func requiresAdmin(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch r.URL.Path {
	case "/api/settings", "/api/scan", "/api/metrics/stop":
		return true
	}
	return false
}

// stripGatewayPrefix 剥离 fnOS 统一网关保留的路径前缀：
// 网关把 /app/fnFastSearch/xxx 原样转发到 unix socket（不剥前缀），
// 这里统一剥掉后再交给内部 mux，TCP 直连（无前缀）不受影响。
// 前端全部用相对路径 fetch，页面挂在网关前缀下时 API 请求自动带前缀，无需改前端。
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
	// 加载更多时前端已知 total，可显式跳过重复 count(*)；缺省仍返回精确总数。
	q.SkipTotal = r.URL.Query().Get("withTotal") == "0"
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
	start := time.Now()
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
	// tookMs：服务端解析+SQL+排序分页耗时（不含网络与渲染），v0.4 查询耗时显示
	tookMs := math.Round(float64(time.Since(start).Microseconds())/100) / 10
	writeJSON(w, map[string]any{
		"total":  res.Total,
		"offset": q.Offset,
		"limit":  q.Limit,
		"items":  entryViews(res.Items),
		"tookMs": tookMs,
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
	var lastIndexAt int64
	if s.Prog != nil {
		lastIndexAt = s.Prog.LastIndex()
	}
	writeJSON(w, map[string]any{
		"files":         files,
		"dirs":          dirs,
		"lastReconcile": lastReconcile,
		"lastIndexAt":   lastIndexAt,
		"uptimeSeconds": int(time.Since(s.Started).Seconds()),
		"roots":         s.rootCount(), // v0.4.1：0=未配置，主页横幅引导
	})
}

// ---- 设置 / 进度 / 手动扫描（v0.3） ----

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.Settings())
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var ns settings.Settings
	if err := json.NewDecoder(r.Body).Decode(&ns); err != nil {
		http.Error(w, "设置 JSON 解析失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.SaveSettings(ns); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleProgress(w http.ResponseWriter, r *http.Request) {
	v := s.Prog.Snapshot()
	files, dirs, err := s.Store.Count()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// WAL 模式下数据可能主要驻留 -wal 文件（主库仅 checkpoint 后增长），
	// 体积按 db + wal + shm 三文件合计，避免显示严重偏小。
	var dbBytes int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if fi, serr := os.Stat(s.DBPath + suffix); serr == nil {
			dbBytes += fi.Size()
		}
	}
	lastReconcile, _, _ := s.Store.Meta("last_reconcile")
	sc := s.Settings().Sched
	var nextRunAt int64
	if fire, ok := settings.NextFire(sc, time.Now()); ok {
		nextRunAt = fire.Unix()
	}
	var watches int
	if s.Watches != nil {
		watches = s.Watches()
	}
	writeJSON(w, map[string]any{
		"state":          v.State,
		"mode":           v.Mode,
		"startedAt":      v.StartedAt,
		"elapsedSeconds": v.ElapsedSeconds,
		"scannedFiles":   v.ScannedFiles,
		"scannedDirs":    v.ScannedDirs,
		"currentPath":    v.CurrentPath,
		"speed":          v.Speed,
		"files":          files,
		"dirs":           dirs,
		"dbBytes":        dbBytes,
		"watches":        watches,
		"roots":          s.rootCount(),
		"eventsToday":    v.EventsToday,
		"lastIndexAt":    v.LastIndexAt,
		"lastReconcile":  lastReconcile,
		"schedSummary":   settings.Summary(sc),
		"nextRunAt":      nextRunAt,
		"history":        v.History,
	})
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	mode := r.URL.Query().Get("mode")
	// v0.4 起「全量扫描」与「对账」合并为同一入口（执行逻辑本就相同）
	if mode != "reconcile" {
		http.Error(w, "mode 需为 reconcile（v0.4 起全量扫描与对账已合并）", http.StatusBadRequest)
		return
	}
	if err := s.Scan("manual-reconcile"); err != nil {
		if errors.Is(err, reconcile.ErrBusy) {
			http.Error(w, "已有扫描进行中，请稍后再试", http.StatusConflict)
			return
		}
		if errors.Is(err, reconcile.ErrNoRoots) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, map[string]any{"ok": true})
}

// ---- 索引目录（v0.5） ----

func (s *Server) rootCount() int {
	if s.Roots == nil {
		return 0
	}
	return len(s.Roots())
}

// readableDir 廉价可读性探测：能打开并读到目录项（或空目录 EOF）即可读。
// 不用 Stat：fnOS 上未授权目录可能 stat 成功但 readdir 被拒。
func readableDir(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	return err == nil || err == io.EOF
}

// handleRoots 索引目录页数据：当前根 + 可读性；候选 = fnOS 授权目录 ∪ 自动探测
// 用户目录，去掉已在列表中的（供一键添加）。
func (s *Server) handleRoots(w http.ResponseWriter, r *http.Request) {
	var cur []string
	if s.Roots != nil {
		cur = s.Roots()
	}
	type item struct {
		Path     string `json:"path"`
		Readable bool   `json:"readable"`
	}
	items := make([]item, 0, len(cur))
	have := map[string]bool{}
	for _, p := range cur {
		items = append(items, item{Path: p, Readable: readableDir(p)})
		have[filepath.Clean(p)] = true
	}
	var cands []string
	for _, p := range append(config.AuthorizedRoots(), config.DeriveFnOSRoots("/")...) {
		k := filepath.Clean(p)
		if !have[k] {
			have[k] = true
			cands = append(cands, p)
		}
	}
	writeJSON(w, map[string]any{"roots": items, "candidates": cands})
}

// ---- 性能监控（v0.4，按需采样） ----

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		http.Error(w, "metrics 未启用", http.StatusServiceUnavailable)
		return
	}
	iv, _ := strconv.Atoi(r.URL.Query().Get("interval"))
	if iv == 0 {
		iv = 2000
	}
	s.Metrics.Ensure(iv) // 前端心跳：仅轮询期间采样
	writeJSON(w, s.Metrics.View())
}

func (s *Server) handleMetricsStop(w http.ResponseWriter, r *http.Request) {
	if s.Metrics != nil {
		s.Metrics.Stop() // 离开性能页/关闭设置：立即停采
	}
	writeJSON(w, map[string]any{"ok": true})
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
