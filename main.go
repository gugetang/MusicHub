// MusicHub: 网页音乐播放器，本地音乐 + OpenList 云端 + Subsonic + 聚合搜索。
package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed public
var publicFS embed.FS

type App struct {
	store    *Store
	openlist *OpenListClient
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

func (a *App) syncOpenListConfig() {
	a.openlist.configure(
		a.store.getSetting("openlist_url", envOr("OPENLIST_URL", "")),
		a.store.getSetting("openlist_username", envOr("OPENLIST_USERNAME", "")),
		a.store.getSetting("openlist_password", envOr("OPENLIST_PASSWORD", "")),
	)
}

func main() {
	dataDir := envOr("DATA_DIR", "./data")
	store, err := openStore(dataDir)
	if err != nil {
		log.Fatal(err)
	}
	app := &App{store: store, openlist: newOpenListClient()}
	app.syncOpenListConfig()
	if store.getSetting("subsonic_password", "") == "" && os.Getenv("SUBSONIC_PASSWORD") != "" {
		store.setSetting("subsonic_password", os.Getenv("SUBSONIC_PASSWORD"))
	}
	if store.getSetting("subsonic_username", "") == "" && os.Getenv("SUBSONIC_USERNAME") != "" {
		store.setSetting("subsonic_username", os.Getenv("SUBSONIC_USERNAME"))
	}

	// 启动扫描本地音乐
	if dir := app.musicDir(); dir != "" {
		if _, err := os.Stat(dir); err == nil {
			if n, err := scanMusicDir(store, dir); err == nil {
				log.Printf("本地音乐扫描完成: %d 首 (%s)", n, dir)
			}
		}
	}

	mux := http.NewServeMux()
	sub := &subsonicServer{app: app}
	mux.HandleFunc("/rest/", sub.handle)

	mux.HandleFunc("/api/songs", func(w http.ResponseWriter, r *http.Request) {
		songs, err := store.listSongs(r.URL.Query().Get("q"))
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"songs": songs})
	})
	mux.HandleFunc("/api/albums", func(w http.ResponseWriter, r *http.Request) {
		albums, err := store.listAlbums()
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"albums": albums})
	})
	mux.HandleFunc("/api/scan", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "POST only"})
			return
		}
		dir := app.musicDir()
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
	})
	mux.HandleFunc("/api/stream/local/", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/stream/local/"), 10, 64)
		sg, err := store.songByID(id)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
			return
		}
		f, err := os.Open(sg.Path)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "文件不存在"})
			return
		}
		defer f.Close()
		info, _ := f.Stat()
		w.Header().Set("Content-Type", contentTypeFor(filepath.Ext(sg.Path)))
		http.ServeContent(w, r, filepath.Base(sg.Path), info.ModTime(), f) // 支持 Range
	})
	mux.HandleFunc("/api/cover/local/", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/cover/local/"), 10, 64)
		cover, mime := store.songCover(id)
		if len(cover) == 0 {
			cover, mime = placeholderCover(), "image/svg+xml"
		}
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(cover)
	})

	mux.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			writeJSON(w, 200, map[string]any{"results": []SearchResult{}})
			return
		}
		writeJSON(w, 200, map[string]any{"results": aggregateSearch(q)})
	})
	mux.HandleFunc("/api/resolve", func(w http.ResponseWriter, r *http.Request) {
		source := r.URL.Query().Get("source")
		id := r.URL.Query().Get("id")
		lxSongName = r.URL.Query().Get("name")
		lxSongSinger = r.URL.Query().Get("singer")
		var u string
		var err error
		if script := store.getSetting("lx_source_script", ""); script != "" {
			u, err = resolveLXScript(script, source, id)
		} else if scriptURL := store.getSetting("lx_source_url", envOr("LX_SOURCE_URL", "")); scriptURL != "" {
			u, err = resolveLX(scriptURL, source, id)
		} else {
			tpl := store.getSetting("resolve_url_template", envOr("RESOLVE_URL_TEMPLATE", ""))
			u, err = resolvePlayURL(tpl, source, id)
		}
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"url": u})
	})

	registerDownloadHandlers(mux, app, store)
	registerFavoriteHandlers(mux, store)
	registerMVHandlers(mux)
	registerLyricsHandlers(mux)
	registerDiscoverHandlers(mux)
	registerProxyHandlers(mux)

	mux.HandleFunc("/api/openlist/list", func(w http.ResponseWriter, r *http.Request) {
		app.syncOpenListConfig()
		p := r.URL.Query().Get("path")
		if p == "" {
			p = store.getSetting("openlist_root", envOr("OPENLIST_ROOT", "/"))
		}
		items, err := app.openlist.list(p)
		if err == nil {
			exts := map[string]bool{}
			for _, e := range strings.Split(store.getSetting("openlist_exts", "mp3,flac,m4a,ogg,wav,aac,opus"), ",") {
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
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"items": items})
	})
	mux.HandleFunc("/api/openlist/stream", func(w http.ResponseWriter, r *http.Request) {
		app.syncOpenListConfig()
		app.openlist.stream(w, r, r.URL.Query().Get("path"))
	})

	// 歌单
	mux.HandleFunc("/api/playlists", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			pls, err := store.listPlaylists()
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"playlists": pls})
		case http.MethodPost:
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			id, err := store.createPlaylist(body.Name)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"id": id})
		default:
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		}
	})
	mux.HandleFunc("/api/playlists/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/playlists/"), "/"), "/")
		pid, _ := strconv.ParseInt(parts[0], 10, 64)
		if pid == 0 {
			writeJSON(w, 400, map[string]string{"error": "bad playlist id"})
			return
		}
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			name, items, err := store.playlistItems(pid)
			if err != nil {
				writeJSON(w, 404, map[string]string{"error": "歌单不存在"})
				return
			}
			writeJSON(w, 200, map[string]any{"id": pid, "name": name, "items": items})
		case len(parts) == 1 && r.Method == http.MethodDelete:
			_ = store.deletePlaylist(pid)
			writeJSON(w, 200, map[string]bool{"ok": true})
		case len(parts) == 2 && parts[1] == "items" && r.Method == http.MethodPost:
			var it PlaylistItem
			if err := json.NewDecoder(r.Body).Decode(&it); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
			id, err := store.addPlaylistItem(pid, it)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"item_id": id})
		case len(parts) == 3 && parts[1] == "items" && r.Method == http.MethodDelete:
			itemID, _ := strconv.ParseInt(parts[2], 10, 64)
			_ = store.removePlaylistItem(pid, itemID)
			writeJSON(w, 200, map[string]bool{"ok": true})
		default:
			writeJSON(w, 404, map[string]string{"error": "not found"})
		}
	})

	// 设置（密码不明文回显，只报是否已设置；提交空密码=不改）
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeJSON(w, 200, map[string]any{
				"music_dir":             app.musicDir(),
				"openlist_url":          store.getSetting("openlist_url", envOr("OPENLIST_URL", "")),
				"openlist_username":     store.getSetting("openlist_username", envOr("OPENLIST_USERNAME", "")),
				"openlist_root":         store.getSetting("openlist_root", envOr("OPENLIST_ROOT", "/")),
				"openlist_exts":         store.getSetting("openlist_exts", "mp3,flac,m4a,ogg,wav,aac,opus"),
				"openlist_password_set": store.getSetting("openlist_password", envOr("OPENLIST_PASSWORD", "")) != "",
				"subsonic_username":     store.getSetting("subsonic_username", "admin"),
				"subsonic_password_set": store.getSetting("subsonic_password", "") != "",
				"resolve_url_template":  store.getSetting("resolve_url_template", envOr("RESOLVE_URL_TEMPLATE", "")),
				"lx_source_url":         store.getSetting("lx_source_url", envOr("LX_SOURCE_URL", "")),
				"lx_source_file_set":    store.getSetting("lx_source_script", "") != "",
			})
			return
		}
		if r.Method == http.MethodPost {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
			for _, k := range []string{"music_dir", "openlist_url", "openlist_username", "openlist_root", "openlist_exts", "subsonic_username", "resolve_url_template", "lx_source_url", "lx_source_script"} {
				if v, ok := body[k]; ok {
					store.setSetting(k, v)
				}
			}
			for _, k := range []string{"openlist_password", "subsonic_password"} {
				if v := body[k]; v != "" {
					store.setSetting(k, v)
				}
			}
			app.syncOpenListConfig()
			writeJSON(w, 200, map[string]bool{"ok": true})
			return
		}
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	})

	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok", "service": "MusicHub"})
	})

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

	port := envOr("PORT", "9528")
	fmt.Println("MusicHub listening on", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}
