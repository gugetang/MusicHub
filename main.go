// MusicHub: 网页音乐播放器，本地音乐 + OpenList 云端 + Subsonic + 聚合搜索。
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed public
var publicFS embed.FS

type App struct {
	store     *Store
	openlist  *OpenListClient
	limitMu   sync.Mutex
	rateLimit *rateLimiter
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func (a *App) musicDir() string {
	return a.store.getSetting("music_dir", envOr("MUSIC_DIR", "./music"))
}

func (a *App) openListRoot() string {
	return normalizeOpenListRoot(a.store.getSetting("openlist_root", envOr("OPENLIST_ROOT", "/")))
}

func (a *App) syncOpenListConfig() {
	a.openlist.configure(
		a.store.getSetting("openlist_url", envOr("OPENLIST_URL", "")),
		a.store.getSetting("openlist_token", envOr("OPENLIST_TOKEN", "")),
		a.openListRoot(),
	)
}

// serveCover 封面 MIME 白名单 + nosniff + CSP sandbox（防内嵌封面伪装成 HTML/SVG 脚本）
func serveCover(w http.ResponseWriter, cover []byte, mime string) {
	allowed := map[string]bool{
		"image/jpeg": true, "image/png": true, "image/gif": true,
		"image/webp": true, "image/bmp": true, "image/svg+xml": true,
	}
	mime = strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	if len(cover) == 0 {
		cover, mime = placeholderCover(), "image/svg+xml"
	} else if !allowed[mime] {
		if sniffed := http.DetectContentType(cover); allowed[strings.Split(sniffed, ";")[0]] {
			mime = strings.Split(sniffed, ";")[0]
		} else {
			cover, mime = placeholderCover(), "image/svg+xml"
		}
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(cover)
}

// securityHeaders 全站安全头 + 请求体大小上限（设置含 LX 脚本，放宽到 8MB，其余 1MB）
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		if r.Body != nil && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) {
			limit := int64(1 << 20)
			if r.URL.Path == "/api/settings" {
				limit = 8 << 20
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(runHealthcheck())
	}
	dataDir := envOr("DATA_DIR", "./data")
	store, err := openStore(dataDir)
	if err != nil {
		log.Fatal(err)
	}
	app := &App{store: store, openlist: newOpenListClient()}
	app.syncOpenListConfig()
	// Subsonic 账号不再启动时把 env 写进 DB：authOK/设置页直接以 env 为
	// 未设置时的默认值，用户明确清空后写墓碑、env 不复活（见 store.go 三态语义）。

	// 启动扫描后台化，不阻塞监听；失败只记日志
	go func() {
		dir := app.musicDir()
		if dir == "" {
			log.Printf("未设置音乐目录，跳过启动扫描")
			return
		}
		if n, err := scanMusicDir(store, dir); err != nil {
			log.Printf("启动扫描失败 (%s): %v", dir, err)
		} else {
			log.Printf("本地音乐扫描完成: %d 首 (%s)", n, dir)
		}
	}()

	port := envOr("PORT", "9528")
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           securityHeaders(newMux(app)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
		// 不设 WriteTimeout：音频流/代理是长连接，靠响应头超时与字节上限兜底
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	fmt.Println("MusicHub listening on", port)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// runHealthcheck `musichub healthcheck`：请求本机 PORT 的 /api/health，成功 exit 0
func runHealthcheck() int {
	port := envOr("PORT", "9528")
	if _, err := strconv.Atoi(port); err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck: PORT 无效:", port)
		return 1
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Get("http://127.0.0.1:" + port + "/api/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck: HTTP", resp.StatusCode)
		return 1
	}
	return 0
}

func newMux(app *App) http.Handler {
	store := app.store
	mux := http.NewServeMux()
	sub := &subsonicServer{app: app}
	mux.HandleFunc("/rest/", sub.handle)
	registerAuthHandlers(mux, app)
	registerCloudHandlers(mux, app)

	mux.HandleFunc("/api/songs", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		songs, err := store.listSongs(r.URL.Query().Get("q"))
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"songs": songs})
	}))
	mux.HandleFunc("/api/albums", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		albums, err := store.listAlbums()
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"albums": albums})
	}))
	mux.HandleFunc("/api/scan", app.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "POST only"})
			return
		}
		dir := app.musicDir()
		if dir == "" {
			writeJSON(w, 400, map[string]string{"error": "未设置音乐目录"})
			return
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		n, err := scanMusicDir(store, dir)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"scanned": n})
	}))
	mux.HandleFunc("/api/stream/local/", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/stream/local/"), 10, 64)
		sg, err := store.songByID(id)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
			return
		}
		path, err := app.localSongFilePath(sg)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "文件不存在"})
			return
		}
		f, err := os.Open(path)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "文件不存在"})
			return
		}
		defer f.Close()
		modTime := time.Time{}
		if info, err := f.Stat(); err == nil {
			modTime = info.ModTime()
		}
		w.Header().Set("Content-Type", contentTypeFor(filepath.Ext(path)))
		http.ServeContent(w, r, filepath.Base(path), modTime, f) // 支持 Range
	}))
	mux.HandleFunc("/api/cover/local/", app.publicLimited("cover", 1200, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/cover/local/"), 10, 64)
		cover, mime := store.songCover(id)
		serveCover(w, cover, mime)
	}))

	mux.HandleFunc("/api/search", app.publicLimited("search", 120, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		typ := strings.TrimSpace(r.URL.Query().Get("type"))
		if typ == "" {
			typ = "song"
		}
		if typ != "song" && typ != "mv" {
			writeJSON(w, 400, map[string]string{"error": "type 只能为 song 或 mv"})
			return
		}
		if q == "" {
			writeJSON(w, 200, map[string]any{"results": []SearchResult{}, "type": typ})
			return
		}
		var results []SearchResult
		if typ == "mv" {
			results = aggregateMVSearch(q)
		} else {
			results = aggregateSearch(q)
		}
		writeJSON(w, 200, map[string]any{"results": results, "type": typ})
	}))
	mux.HandleFunc("/api/resolve", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		source := r.URL.Query().Get("source")
		id := r.URL.Query().Get("id")
		name := r.URL.Query().Get("name")
		singer := r.URL.Query().Get("singer")
		u, err := resolveSongURLQuality(store, source, id, name, singer, r.URL.Query().Get("quality"))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if _, err := validateOutboundURL(u); err != nil {
			writeJSON(w, 502, map[string]string{"error": "解析源返回的播放链接无效"})
			return
		}
		writeJSON(w, 200, map[string]string{"url": u})
	}))

	registerDownloadHandlers(mux, app, store)
	registerFavoriteHandlers(mux, app)
	registerMVHandlers(mux, app)
	registerLyricsHandlers(mux, app)
	registerDiscoverHandlers(mux, app)
	registerProxyHandlers(mux, app)
	registerImportHandlers(mux, app)
	registerShareHandlers(mux, app)

	mux.HandleFunc("/api/openlist/list", app.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		app.syncOpenListConfig()
		p := r.URL.Query().Get("path")
		if p == "" {
			p = app.openListRoot()
		}
		if _, err := listPathForRequest(app.openListRoot(), p); err != nil {
			writeJSON(w, 403, map[string]string{"error": err.Error()})
			return
		}
		items, err := app.openlist.list(p)
		if err == nil {
			// openlist_exts 未设置或清空=默认音频扩展名（与前端 parseExts 一致，避免把非音频文件当歌曲）
			extsVal, extsSet := store.lookupSetting("openlist_exts")
			if !extsSet || strings.TrimSpace(extsVal) == "" {
				extsVal = "mp3,flac,m4a,ogg,wav,aac,opus"
			}
			{
				exts := map[string]bool{}
				for _, e := range strings.Split(extsVal, ",") {
					e = strings.TrimSpace(strings.ToLower(e))
					if e != "" {
						if !strings.HasPrefix(e, ".") {
							e = "." + e
						}
						exts[e] = true
					}
				}
				filtered := items[:0]
				for _, it := range items {
					if it.IsDir || exts[strings.ToLower(pathExt(it.Name))] {
						filtered = append(filtered, it)
					}
				}
				items = filtered
			}
		}
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"items": items})
	}))
	mux.HandleFunc("/api/openlist/stream", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		app.syncOpenListConfig()
		p := r.URL.Query().Get("path")
		if _, err := confineOpenListPath(app.openListRoot(), p); err != nil {
			writeJSON(w, 403, map[string]string{"error": err.Error()})
			return
		}
		app.openlist.stream(w, r, p)
	}))

	// 歌单
	mux.HandleFunc("/api/playlists", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			pls, err := store.listPlaylists(currentUser(r).ID)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"playlists": pls})
		case http.MethodPost:
			var body struct {
				Name string `json:"name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
			id, err := store.createPlaylist(currentUser(r).ID, body.Name)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"id": id})
		default:
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		}
	}))
	mux.HandleFunc("/api/playlists/", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/playlists/"), "/"), "/")
		pid, _ := strconv.ParseInt(parts[0], 10, 64)
		if pid == 0 {
			writeJSON(w, 400, map[string]string{"error": "bad playlist id"})
			return
		}
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			name, items, err := store.playlistItems(currentUser(r).ID, pid)
			if errors.Is(err, errNotFound) {
				writeJSON(w, 404, map[string]string{"error": "歌单不存在"})
				return
			}
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"id": pid, "name": name, "items": items})
		case len(parts) == 1 && r.Method == http.MethodDelete:
			if err := store.deletePlaylist(currentUser(r).ID, pid); errors.Is(err, errNotFound) {
				writeJSON(w, 404, map[string]string{"error": "歌单不存在"})
				return
			} else if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
		case len(parts) == 2 && parts[1] == "items" && r.Method == http.MethodPost:
			var it PlaylistItem
			if err := json.NewDecoder(r.Body).Decode(&it); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
			id, err := store.addPlaylistItem(currentUser(r).ID, pid, it)
			if errors.Is(err, errNotFound) {
				writeJSON(w, 404, map[string]string{"error": "歌单不存在"})
				return
			}
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"item_id": id})
		case len(parts) == 3 && parts[1] == "items" && r.Method == http.MethodDelete:
			itemID, _ := strconv.ParseInt(parts[2], 10, 64)
			if err := store.removePlaylistItem(currentUser(r).ID, pid, itemID); errors.Is(err, errNotFound) {
				writeJSON(w, 404, map[string]string{"error": "歌单条目不存在"})
				return
			} else if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
		default:
			writeJSON(w, 404, map[string]string{"error": "not found"})
		}
	}))

	registerSettingsHandler(mux, app)

	mux.HandleFunc("/api/health", app.publicLimited("health", 600, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := store.db.PingContext(ctx); err != nil {
			writeJSON(w, 503, map[string]string{"status": "error", "service": "MusicHub", "error": "db unavailable"})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok", "service": "MusicHub"})
	}))

	// 静态前端（embed 单二进制）
	subFS, err := fs.Sub(publicFS, "public")
	if err != nil {
		log.Fatal(err)
	}
	fileServer := http.FileServer(http.FS(subFS))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/rest/") {
			writeJSON(w, 404, map[string]string{"error": "not found"})
			return
		}
		// 分享链接 /share/<token> 重定向到 /?share=<token>（相对资源路径才正确）
		if strings.HasPrefix(r.URL.Path, "/share/") {
			token := strings.Trim(strings.TrimPrefix(r.URL.Path, "/share/"), "/")
			if token != "" && !strings.Contains(token, "/") {
				http.Redirect(w, r, "/?share="+url.QueryEscape(token), http.StatusFound)
				return
			}
		}
		// SPA 回退
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(subFS, p); err != nil {
			r.URL.Path = "/"
		}
		fileServer.ServeHTTP(w, r)
	})
	return app.authMiddleware(mux)
}

// normalizeBaseURLForCompare 归一化后比较两个 OpenList 地址是否同一站点
func normalizeBaseURLForCompare(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.TrimRight(raw, "/")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host + strings.TrimRight(u.Path, "/")
}

// 设置（密码不明文回显，只报是否已设置）
//
// POST 语义：
//   - 字段缺失 = 不改；普通字段传空字符串 = 明确清空（写墓碑，env 不复活）；
//   - 密码字段传空 = 不改（兼容现有表单）；clear_openlist_token /
//     clear_subsonic_password / clear_lx_source_script 为 true 时明确清空，
//     但同请求带非空新值时以新值为准；
//   - lx_source_script 缺失 = 不改，传空 = 清空脚本；
//   - openlist_url 变更且未同时提供新 Token 时，自动清空旧 Token（防旧 Token 被
//     发往新域名），响应带 openlist_token_cleared=true 供前端提示重填；
//   - 全部变更一个事务写入，失败整体回滚并返回 500。
func registerSettingsHandler(mux *http.ServeMux, app *App) {
	store := app.store
	mux.HandleFunc("/api/settings", app.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			extsVal, extsSet := store.lookupSetting("openlist_exts")
			if !extsSet {
				extsVal = "mp3,flac,m4a,ogg,wav,aac,opus"
			}
			writeJSON(w, 200, map[string]any{
				"music_dir":             app.musicDir(),
				"openlist_url":          store.getSetting("openlist_url", envOr("OPENLIST_URL", "")),
				"openlist_root":         app.openListRoot(),
				"openlist_exts":         extsVal,
				"openlist_token_set":    store.getSetting("openlist_token", envOr("OPENLIST_TOKEN", "")) != "",
				"subsonic_username":     store.getSetting("subsonic_username", envOr("SUBSONIC_USERNAME", "admin")),
				"subsonic_password_set": store.getSetting("subsonic_password", envOr("SUBSONIC_PASSWORD", "")) != "",
				"resolve_url_template":  store.getSetting("resolve_url_template", envOr("RESOLVE_URL_TEMPLATE", "")),
				"lx_source_url":         store.getSetting("lx_source_url", envOr("LX_SOURCE_URL", "")),
				"lx_source_file_set":    store.getSetting("lx_source_script", "") != "",
			})
			return
		}
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		var body struct {
			MusicDir            *string `json:"music_dir"`
			OpenListURL         *string `json:"openlist_url"`
			OpenListRoot        *string `json:"openlist_root"`
			OpenListExts        *string `json:"openlist_exts"`
			OpenListToken       *string `json:"openlist_token"`
			SubsonicUsername    *string `json:"subsonic_username"`
			SubsonicPassword    *string `json:"subsonic_password"`
			ResolveURLTemplate  *string `json:"resolve_url_template"`
			LXSourceURL         *string `json:"lx_source_url"`
			LXSourceScript      *string `json:"lx_source_script"`
			ClearLXSourceScript bool    `json:"clear_lx_source_script"`
			ClearOpenListToken  bool    `json:"clear_openlist_token"`
			ClearSubsonicPass   bool    `json:"clear_subsonic_password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		// URL 类字段非空时校验协议（OpenList 可局域网，只限 http/https）
		for name, v := range map[string]*string{
			"openlist_url": body.OpenListURL, "lx_source_url": body.LXSourceURL,
		} {
			if v != nil && strings.TrimSpace(*v) != "" {
				if _, err := validateOutboundURL(*v); err != nil {
					writeJSON(w, 400, map[string]string{"error": name + " 无效: " + err.Error()})
					return
				}
			}
		}
		if body.ResolveURLTemplate != nil && strings.TrimSpace(*body.ResolveURLTemplate) != "" {
			tpl := strings.TrimSpace(*body.ResolveURLTemplate)
			if !strings.HasPrefix(tpl, "http://") && !strings.HasPrefix(tpl, "https://") {
				writeJSON(w, 400, map[string]string{"error": "resolve_url_template 须以 http:// 或 https:// 开头"})
				return
			}
		}
		if body.LXSourceScript != nil && len(*body.LXSourceScript) > lxMaxScript {
			writeJSON(w, 400, map[string]string{"error": "音源脚本过大"})
			return
		}

		updates := map[string]string{}
		setIf := func(key string, v *string) {
			if v != nil {
				updates[key] = *v // 空字符串 = 明确清空（墓碑）
			}
		}
		setIf("music_dir", body.MusicDir)
		setIf("openlist_root", body.OpenListRoot)
		setIf("openlist_exts", body.OpenListExts)
		setIf("subsonic_username", body.SubsonicUsername)
		setIf("resolve_url_template", body.ResolveURLTemplate)
		setIf("lx_source_url", body.LXSourceURL)
		setIf("lx_source_script", body.LXSourceScript)
		if body.ClearLXSourceScript && (body.LXSourceScript == nil || *body.LXSourceScript == "") {
			updates["lx_source_script"] = ""
		}
		// 密码：非空才更新；clear_* 明确清空
		newOpenListToken := body.OpenListToken != nil && strings.TrimSpace(*body.OpenListToken) != ""
		if newOpenListToken {
			updates["openlist_token"] = strings.TrimSpace(*body.OpenListToken)
		} else if body.ClearOpenListToken {
			updates["openlist_token"] = ""
		}
		if body.SubsonicPassword != nil && *body.SubsonicPassword != "" {
			updates["subsonic_password"] = *body.SubsonicPassword
		} else if body.ClearSubsonicPass {
			updates["subsonic_password"] = ""
		}
		// openlist_url 变更：未带新 Token 则清旧 Token，绝不把旧 Token 发往新域名
		tokenCleared := false
		if body.OpenListURL != nil {
			oldURL := store.getSetting("openlist_url", envOr("OPENLIST_URL", ""))
			updates["openlist_url"] = *body.OpenListURL
			if normalizeBaseURLForCompare(oldURL) != normalizeBaseURLForCompare(*body.OpenListURL) &&
				!newOpenListToken && !body.ClearOpenListToken {
				if store.getSetting("openlist_token", envOr("OPENLIST_TOKEN", "")) != "" {
					tokenCleared = true
				}
				updates["openlist_token"] = "" // 墓碑：env Token 同样不发往新域名
			}
		}
		if err := store.setSettings(updates); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		app.syncOpenListConfig()
		resp := map[string]any{"ok": true}
		if tokenCleared {
			resp["openlist_token_cleared"] = true
		}
		writeJSON(w, 200, resp)
	}))
}
