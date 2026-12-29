package main

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

const maxDownloadBytes = 200 << 20

// normalizeQuality 归一化音质档：standard/high/lossless，未知按 high（旧默认 320k）
func normalizeQuality(quality string) string {
	switch strings.ToLower(strings.TrimSpace(quality)) {
	case "standard", "128k", "low":
		return "standard"
	case "lossless", "flac", "hires":
		return "lossless"
	default:
		return "high"
	}
}

// qualityChain 从所选音质逐级降档：源不支持无损/高品时自动退到能播的档位
func qualityChain(quality string) []string {
	switch normalizeQuality(quality) {
	case "lossless":
		return []string{"lossless", "high", "standard"}
	case "standard":
		return []string{"standard"}
	default:
		return []string{"high", "standard"}
	}
}

// resolveSongURL 按设置解析在线歌曲直链（与 /api/resolve 同逻辑）
func resolveSongURL(store *Store, source, id, name, singer string) (string, error) {
	return resolveSongURLQuality(store, source, id, name, singer, "")
}

func resolveSongURLQuality(store *Store, source, id, name, singer, quality string) (string, error) {
	if script := store.getSetting("lx_source_script", ""); script != "" {
		var lastErr error
		for _, q := range qualityChain(quality) {
			u, err := resolveLXScriptQuality(script, source, id, name, singer, q)
			if err == nil {
				return u, nil
			}
			lastErr = err
		}
		return "", lastErr
	}
	if scriptURL := store.getSetting("lx_source_url", envOr("LX_SOURCE_URL", "")); scriptURL != "" {
		var lastErr error
		for _, q := range qualityChain(quality) {
			u, err := resolveLXQuality(scriptURL, source, id, name, singer, q)
			if err == nil {
				return u, nil
			}
			lastErr = err
		}
		return "", lastErr
	}
	tpl := store.getSetting("resolve_url_template", envOr("RESOLVE_URL_TEMPLATE", ""))
	return resolvePlayURLQuality(tpl, source, id, normalizeQuality(quality))
}

func safeFileName(name string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "*", "_", "?", "_", "\"", "_", "<", "_", ">", "_", "|", "_")
	name = strings.TrimSpace(r.Replace(name))
	if name == "" {
		name = "song"
	}
	return name
}

func extFromURLOrType(u, contentType string) string {
	if parsed, err := url.Parse(u); err == nil {
		ext := strings.ToLower(path.Ext(parsed.Path))
		if audioExts[ext] {
			return ext
		}
	}
	if exts, _ := mime.ExtensionsByType(strings.Split(contentType, ";")[0]); len(exts) > 0 {
		for _, e := range exts {
			if audioExts[e] {
				return e
			}
		}
	}
	return ".mp3"
}

// fetchSong 拉取歌曲字节（下载/上传共用）
func fetchSong(store *Store, source, id, name, singer, stream string) (data []byte, fileName string, err error) {
	return fetchSongQuality(store, source, id, name, singer, stream, "")
}

func fetchSongQuality(store *Store, source, id, name, singer, stream, quality string) (data []byte, fileName string, err error) {
	u := stream
	if u == "" {
		u, err = resolveSongURLQuality(store, source, id, name, singer, quality)
		if err != nil {
			return nil, "", err
		}
	}
	if strings.HasPrefix(u, "/") {
		return nil, "", fmt.Errorf("本地/OpenList 歌曲请直接在原位置下载")
	}
	if _, err := validateOutboundURL(u); err != nil {
		return nil, "", err
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120 Safari/537.36")
	resp, err := safeHTTPClient(10 * time.Minute).Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, "", fmt.Errorf("下载失败 HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxDownloadBytes {
		return nil, "", fmt.Errorf("文件超过下载上限 %d MB", maxDownloadBytes>>20)
	}
	// 超限明确报错，绝不把截断的文件当完整歌曲上传/保存
	data, err = readAllLimited(resp.Body, maxDownloadBytes)
	if err != nil {
		return nil, "", fmt.Errorf("文件超过下载上限 %d MB", maxDownloadBytes>>20)
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("下载内容为空")
	}
	base := safeFileName(strings.TrimSpace(name))
	if singer != "" {
		base = safeFileName(singer) + " - " + base
	}
	return data, base + extFromURLOrType(u, resp.Header.Get("Content-Type")), nil
}

func registerDownloadHandlers(mux *http.ServeMux, app *App, store *Store) {
	// 下载到本地（浏览器保存）
	mux.HandleFunc("/api/download", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		data, fileName, err := fetchSongQuality(store, q.Get("source"), q.Get("id"), q.Get("name"), q.Get("singer"), q.Get("stream"), q.Get("quality"))
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(fileName))
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		_, _ = w.Write(data)
	}))

	// 上传到 OpenList 云盘根路径（仅管理员；响应不暴露云端路径）
	mux.HandleFunc("/api/upload-cloud", app.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		var body struct {
			Source  string `json:"source"`
			ID      string `json:"id"`
			Name    string `json:"name"`
			Singer  string `json:"singer"`
			Stream  string `json:"stream"`
			Quality string `json:"quality"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		data, fileName, err := fetchSongQuality(store, body.Source, body.ID, body.Name, body.Singer, body.Stream, body.Quality)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		app.syncOpenListConfig()
		root := normalizeOpenListRoot(store.getSetting("openlist_root", envOr("OPENLIST_ROOT", "/")))
		dest := strings.TrimRight(root, "/") + "/" + fileName
		if err := app.openlist.upload(dest, data); err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "name": fileName, "size": len(data)})
	}))
}
