package main

// 分享：歌曲/歌单生成不可猜 token 链接，游客只可看/播分享内容。
// token 明文只在创建响应出现一次，DB 只存 SHA256；可撤销、可设过期。

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type shareRecord struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	PlaylistID int64  `json:"playlist_id,omitempty"`
	Title      string `json:"title"`
	ExpiresAt  int64  `json:"expires_at"`
	Revoked    bool   `json:"revoked"`
	CreatedAt  int64  `json:"created_at"`
	userID     int64
	songJSON   string
}

func shareTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newShareToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

var errShareGone = errors.New("分享已失效或不存在")

func (s *Store) shareByToken(token string) (*shareRecord, error) {
	if len(token) < 20 || len(token) > 100 {
		return nil, errShareGone
	}
	var rec shareRecord
	var revoked int
	err := s.db.QueryRow(`SELECT id,user_id,kind,COALESCE(playlist_id,0),COALESCE(song_json,''),COALESCE(title,''),expires_at,revoked,created_at
		FROM shares WHERE token_hash=?`, shareTokenHash(token)).
		Scan(&rec.ID, &rec.userID, &rec.Kind, &rec.PlaylistID, &rec.songJSON, &rec.Title, &rec.ExpiresAt, &revoked, &rec.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errShareGone
	}
	if err != nil {
		return nil, err
	}
	rec.Revoked = revoked != 0
	if rec.Revoked || (rec.ExpiresAt > 0 && time.Now().Unix() > rec.ExpiresAt) {
		return nil, errShareGone
	}
	return &rec, nil
}

// shareSongs 返回分享内容歌曲（歌单实时读 DB，歌单被删则失效）
func (a *App) shareSongs(rec *shareRecord) (string, []PlaylistItem, error) {
	if rec.Kind == "song" {
		var it PlaylistItem
		if err := json.Unmarshal([]byte(rec.songJSON), &it); err != nil || strings.TrimSpace(it.Title) == "" {
			return "", nil, errShareGone
		}
		return rec.Title, []PlaylistItem{it}, nil
	}
	name, items, err := a.store.playlistItems(rec.userID, rec.PlaylistID)
	if err != nil {
		return "", nil, errShareGone
	}
	return name, items, nil
}

func registerShareHandlers(mux *http.ServeMux, app *App) {
	store := app.store

	// 创建 / 列表 / 撤销（登录用户自己的分享）
	mux.HandleFunc("/api/shares", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		u := currentUser(r)
		switch r.Method {
		case http.MethodGet:
			rows, err := store.db.Query(`SELECT id,kind,COALESCE(playlist_id,0),COALESCE(title,''),expires_at,revoked,created_at
				FROM shares WHERE user_id=? ORDER BY id DESC LIMIT 100`, u.ID)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			defer rows.Close()
			out := []shareRecord{}
			for rows.Next() {
				var rec shareRecord
				var revoked int
				if err := rows.Scan(&rec.ID, &rec.Kind, &rec.PlaylistID, &rec.Title, &rec.ExpiresAt, &revoked, &rec.CreatedAt); err != nil {
					writeJSON(w, 500, map[string]string{"error": err.Error()})
					return
				}
				rec.Revoked = revoked != 0
				out = append(out, rec)
			}
			writeJSON(w, 200, map[string]any{"shares": out})
		case http.MethodPost:
			if !app.limiter().allow(fmt.Sprintf("share-create|%d|%s", u.ID, clientIP(r)), 30, 10*time.Minute) {
				writeJSON(w, 429, map[string]string{"error": "创建分享过于频繁"})
				return
			}
			var body struct {
				Kind        string        `json:"kind"`
				PlaylistID  int64         `json:"playlist_id"`
				Song        *PlaylistItem `json:"song"`
				ExpiresDays int           `json:"expires_days"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
			var title, songJSON string
			switch body.Kind {
			case "playlist":
				name, _, err := store.playlistItems(u.ID, body.PlaylistID)
				if err != nil {
					writeJSON(w, 404, map[string]string{"error": "歌单不存在"})
					return
				}
				title = name
			case "song":
				if body.Song == nil || strings.TrimSpace(body.Song.Title) == "" {
					writeJSON(w, 400, map[string]string{"error": "缺少歌曲信息"})
					return
				}
				it := *body.Song
				// 在线歌直链会过期不存；本地/云端靠 ref_id 服务端定位
				if isOnlineSource(it.Source) {
					it.Stream = ""
				}
				raw, _ := json.Marshal(it)
				songJSON = string(raw)
				title = it.Title
				if it.Artist != "" {
					title += " · " + it.Artist
				}
			default:
				writeJSON(w, 400, map[string]string{"error": "kind 只能为 playlist 或 song"})
				return
			}
			token, err := newShareToken()
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			var expiresAt int64
			if body.ExpiresDays > 0 {
				if body.ExpiresDays > 365 {
					body.ExpiresDays = 365
				}
				expiresAt = time.Now().Add(time.Duration(body.ExpiresDays) * 24 * time.Hour).Unix()
			}
			res, err := store.db.Exec(`INSERT INTO shares(token_hash,user_id,kind,playlist_id,song_json,title,expires_at,created_at)
				VALUES(?,?,?,?,?,?,?,?)`,
				shareTokenHash(token), u.ID, body.Kind, body.PlaylistID, songJSON, title, expiresAt, time.Now().Unix())
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			id, _ := res.LastInsertId()
			writeJSON(w, 200, map[string]any{
				"id": id, "token": token, "path": "/share/" + token,
				"title": title, "expires_at": expiresAt,
			})
		default:
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		}
	}))

	mux.HandleFunc("/api/shares/", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		id, _ := strconv.ParseInt(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/shares/"), "/"), 10, 64)
		res, err := store.db.Exec(`UPDATE shares SET revoked=1 WHERE id=? AND user_id=? AND revoked=0`, id, currentUser(r).ID)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			writeJSON(w, 404, map[string]string{"error": "分享不存在或已撤销"})
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))

	// 游客读取分享（只限该分享内容）
	mux.HandleFunc("/api/share/", app.publicLimited("share", 300, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/share/"), "/")
		parts := strings.Split(rest, "/")
		token := parts[0]
		rec, err := store.shareByToken(token)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": errShareGone.Error()})
			return
		}
		title, songs, err := app.shareSongs(rec)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": errShareGone.Error()})
			return
		}
		if len(parts) == 1 {
			if r.Method != http.MethodGet {
				writeJSON(w, 405, map[string]string{"error": "method not allowed"})
				return
			}
			for i := range songs {
				songs[i].Stream = "" // 不暴露内部 stream 地址，统一走 share stream
			}
			owner := ""
			_ = store.db.QueryRow(`SELECT COALESCE(nickname,'') FROM users WHERE id=?`, rec.userID).Scan(&owner)
			writeJSON(w, 200, map[string]any{
				"kind": rec.Kind, "title": title, "owner": owner,
				"songs": songs, "expires_at": rec.ExpiresAt,
			})
			return
		}
		if len(parts) == 2 && parts[1] == "stream" {
			if app.rateLimited(w, r, "share-stream", 120, time.Minute) {
				return
			}
			idx, _ := strconv.Atoi(r.URL.Query().Get("index"))
			if idx < 0 || idx >= len(songs) {
				writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
				return
			}
			app.serveSharedSong(w, r, songs[idx])
			return
		}
		writeJSON(w, 404, map[string]string{"error": "not found"})
	}))
}

func isOnlineSource(source string) bool {
	switch source {
	case "netease", "qq", "kugou", "kuwo", "migu":
		return true
	}
	return false
}

// serveSharedSong 只播分享内的这一首：本地读文件、云端走 OpenList、在线解析后代理转发
func (a *App) serveSharedSong(w http.ResponseWriter, r *http.Request, it PlaylistItem) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	switch {
	case it.Source == "local":
		id, err := strconv.ParseInt(strings.TrimSpace(it.RefID), 10, 64)
		if err != nil || id == 0 {
			// 旧歌单条目 ref_id 可能为空，从 stream 路径取 id
			id, _ = strconv.ParseInt(strings.TrimPrefix(it.Stream, "/api/stream/local/"), 10, 64)
		}
		sg, err := a.store.songByID(id)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
			return
		}
		path, err := a.localSongFilePath(sg)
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
		http.ServeContent(w, r, filepath.Base(path), modTime, f)
	case it.Source == "openlist":
		var p string
		if err := a.store.db.QueryRow(`SELECT path FROM cloud_songs WHERE id=?`, it.RefID).Scan(&p); err != nil {
			writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
			return
		}
		a.syncOpenListConfig()
		cleaned, err := confineOpenListPath(a.openListRoot(), p)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
			return
		}
		a.openlist.stream(w, r, cleaned)
	case isOnlineSource(it.Source):
		u, err := resolveSongURLQuality(a.store, it.Source, it.RefID, it.Title, it.Artist, r.URL.Query().Get("quality"))
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		if _, err := validateOutboundURL(u); err != nil {
			writeJSON(w, 502, map[string]string{"error": "LX 音源返回的播放链接无效"})
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, u, nil)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120 Safari/537.36")
		for _, h := range []string{"Range", "If-Range"} {
			if v := r.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
		resp, err := safeHTTPClient(0).Do(req)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			writeJSON(w, 502, map[string]string{"error": fmt.Sprintf("上游 HTTP %d", resp.StatusCode)})
			return
		}
		for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
			if v := resp.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}
		if ct := w.Header().Get("Content-Type"); ct == "" || strings.Contains(ct, "text/html") {
			w.Header().Set("Content-Type", "audio/mpeg")
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, maxProxyBytes))
	default:
		writeJSON(w, 400, map[string]string{"error": "该歌曲来源不支持分享播放"})
	}
}
