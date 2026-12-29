package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
)

// 云端歌曲：递归扫描 OpenList root 后扁平返回，不暴露文件夹与真实 path。
// ref_id 为随机不透明 ID，真实路径只存服务端 cloud_songs 表。
var (
	cloudMaxSongs = 5000
	cloudMaxDirs  = 2000
	cloudMaxDepth = 12
)

type cloudSong struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Duration int    `json:"duration"`
	Source   string `json:"source"`
	Cover    string `json:"cover"`
	Stream   string `json:"stream"`
	RefID    string `json:"ref_id"`
	Size     int64  `json:"size"`
	Format   string `json:"format"`
	path     string
}

func (a *App) cloudExts() map[string]bool {
	extsVal, extsSet := a.store.lookupSetting("openlist_exts")
	if !extsSet || strings.TrimSpace(extsVal) == "" {
		extsVal = "mp3,flac,m4a,ogg,wav,aac,opus"
	}
	exts := map[string]bool{}
	for _, e := range strings.Split(extsVal, ",") {
		e = strings.TrimSpace(strings.ToLower(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		exts[e] = true
	}
	return exts
}

func parseCloudFileName(name string) (title, artist string) {
	base := strings.TrimSuffix(name, path.Ext(name))
	if left, right, ok := strings.Cut(base, " - "); ok && strings.TrimSpace(left) != "" && strings.TrimSpace(right) != "" {
		return strings.TrimSpace(right), strings.TrimSpace(left)
	}
	return base, ""
}

// collectCloudSongs BFS 递归 root；达到封顶时 truncated=true 且停止继续展开。
func (a *App) collectCloudSongs() (songs []cloudSong, truncated bool, err error) {
	a.syncOpenListConfig()
	root := a.openListRoot()
	exts := a.cloudExts()
	type dirEntry struct {
		path  string
		depth int
	}
	queue := []dirEntry{{root, 0}}
	visited := map[string]bool{root: true}
	dirs := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		dirs++
		if dirs > cloudMaxDirs {
			truncated = true
			break
		}
		items, listErr := a.openlist.list(cur.path)
		if listErr != nil {
			return nil, false, listErr
		}
		for _, it := range items {
			if it.IsDir {
				if cur.depth >= cloudMaxDepth {
					truncated = true
					continue
				}
				if !visited[it.Path] {
					visited[it.Path] = true
					queue = append(queue, dirEntry{it.Path, cur.depth + 1})
				}
				continue
			}
			ext := strings.ToLower(pathExt(it.Name))
			if !exts[ext] {
				continue
			}
			if len(songs) >= cloudMaxSongs {
				truncated = true
				continue
			}
			title, artist := parseCloudFileName(it.Name)
			songs = append(songs, cloudSong{
				Title: title, Artist: artist, Source: "openlist", Cover: "/api/cover/local/0",
				Size: it.Size, Format: strings.TrimPrefix(ext, "."), path: it.Path,
			})
		}
	}
	sort.Slice(songs, func(i, j int) bool {
		if songs[i].Artist != songs[j].Artist {
			return songs[i].Artist < songs[j].Artist
		}
		return songs[i].Title < songs[j].Title
	})
	return songs, truncated, nil
}

func newOpaqueID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// syncCloudSongs 把扫描结果落库并回填不透明 ID；未截断时清理已消失文件。
func (s *Store) syncCloudSongs(songs []cloudSong, truncated bool) ([]cloudSong, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	seen := map[string]bool{}
	for i := range songs {
		seen[songs[i].path] = true
		var id string
		err := tx.QueryRow(`SELECT id FROM cloud_songs WHERE path=?`, songs[i].path).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			id, err = newOpaqueID()
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`INSERT INTO cloud_songs(id,path,title,artist,album,size,format,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
				id, songs[i].path, songs[i].Title, songs[i].Artist, songs[i].Album, songs[i].Size, songs[i].Format, now); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else if _, err := tx.Exec(`UPDATE cloud_songs SET title=?,artist=?,album=?,size=?,format=?,updated_at=? WHERE id=?`,
			songs[i].Title, songs[i].Artist, songs[i].Album, songs[i].Size, songs[i].Format, now, id); err != nil {
			return nil, err
		}
		songs[i].ID = id
		songs[i].RefID = id
		songs[i].Stream = "/api/cloud/stream/" + id
	}
	if !truncated {
		rows, err := tx.Query(`SELECT id,path FROM cloud_songs`)
		if err != nil {
			return nil, err
		}
		var stale []string
		for rows.Next() {
			var id, p string
			if err := rows.Scan(&id, &p); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[p] {
				stale = append(stale, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, id := range stale {
			if _, err := tx.Exec(`DELETE FROM cloud_songs WHERE id=?`, id); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if songs == nil {
		songs = []cloudSong{}
	}
	return songs, nil
}

func registerCloudHandlers(mux *http.ServeMux, app *App) {
	mux.HandleFunc("/api/cloud/songs", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		songs, truncated, err := app.collectCloudSongs()
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		songs, err = app.store.syncCloudSongs(songs, truncated)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"songs": songs, "total": len(songs), "truncated": truncated})
	}))

	mux.HandleFunc("/api/cloud/stream/", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/cloud/stream/"), "/")
		if id == "" || strings.Contains(id, "/") {
			writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
			return
		}
		var p string
		if err := app.store.db.QueryRow(`SELECT path FROM cloud_songs WHERE id=?`, id).Scan(&p); err != nil {
			writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
			return
		}
		app.syncOpenListConfig()
		cleaned, err := confineOpenListPath(app.openListRoot(), p)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "歌曲不存在"})
			return
		}
		app.openlist.stream(w, r, cleaned)
	}))
}
