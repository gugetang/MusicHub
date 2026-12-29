package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

// 收藏：独立表，身份键 identity = source+ref_id；ref_id 为空时用
// source+title+artist 兜底（旧版用 source+ref_id+title，改标题会重复收藏）。
func favoriteIdentity(it PlaylistItem) string {
	if strings.TrimSpace(it.RefID) != "" {
		return it.Source + "\x00ref\x00" + it.RefID
	}
	return it.Source + "\x00meta\x00" + it.Title + "\x00" + it.Artist
}

// migrateUserOwnership 归一化旧数据所有者并重建带旧全局唯一约束的 favorites。
// 旧 NULL/0 表示尚未认领，首个管理员注册时在同一事务中归其所有。
func (s *Store) migrateUserOwnership() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE playlists SET user_id=0 WHERE user_id IS NULL`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE favorites SET user_id=0 WHERE user_id IS NULL`); err != nil {
		return err
	}
	var schema string
	if err := tx.QueryRow(`SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='table' AND name='favorites'`).Scan(&schema); err != nil {
		return err
	}
	normalized := strings.ReplaceAll(strings.ToLower(schema), " ", "")
	if strings.Contains(normalized, "unique(source,ref_id,title)") {
		stmts := []string{
			`DROP INDEX IF EXISTS idx_favorites_identity`,
			`CREATE TABLE favorites_new(
				id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER DEFAULT 0,
				title TEXT, artist TEXT, album TEXT, source TEXT, cover TEXT, stream TEXT, ref_id TEXT, mvid TEXT, duration INTEGER DEFAULT 0,
				identity TEXT, created_at TEXT DEFAULT CURRENT_TIMESTAMP,
				UNIQUE(user_id, identity))`,
			`INSERT INTO favorites_new(id,user_id,title,artist,album,source,cover,stream,ref_id,mvid,duration,identity,created_at)
			 SELECT id,COALESCE(user_id,0),title,artist,album,source,cover,stream,ref_id,mvid,duration,identity,created_at FROM favorites`,
			`DROP TABLE favorites`,
			`ALTER TABLE favorites_new RENAME TO favorites`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_playlists_user ON playlists(user_id)`); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateFavoritesIdentity 回填 identity、按 user_id+identity 去重（保留最早一条）、建唯一索引
func (s *Store) migrateFavoritesIdentity() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_favorites_identity`); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT id,title,artist,source,COALESCE(ref_id,''),COALESCE(identity,'') FROM favorites`)
	if err != nil {
		return err
	}
	type row struct {
		id       int64
		identity string
	}
	var updates []row
	for rows.Next() {
		var id int64
		var title, artist, source, refID, identity string
		if err := rows.Scan(&id, &title, &artist, &source, &refID, &identity); err != nil {
			rows.Close()
			return err
		}
		want := favoriteIdentity(PlaylistItem{Title: title, Artist: artist, Source: source, RefID: refID})
		if identity != want {
			updates = append(updates, row{id, want})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, u := range updates {
		if _, err := tx.Exec(`UPDATE favorites SET identity=? WHERE id=?`, u.identity, u.id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM favorites WHERE id NOT IN (SELECT MIN(id) FROM favorites GROUP BY COALESCE(user_id,0), identity)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_favorites_user_identity ON favorites(user_id, identity)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) initFavorites() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS favorites(
		id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER DEFAULT 0,
		title TEXT, artist TEXT, album TEXT, source TEXT, cover TEXT, stream TEXT, ref_id TEXT, mvid TEXT, duration INTEGER DEFAULT 0,
		identity TEXT,
		created_at TEXT DEFAULT CURRENT_TIMESTAMP,
		UNIQUE(user_id, identity))`)
	if err != nil {
		return err
	}
	return s.migrateFavoritesIdentity()
}

func (s *Store) listFavorites(userID int64) ([]PlaylistItem, error) {
	rows, err := s.db.Query(`SELECT id,title,artist,album,source,cover,stream,ref_id,COALESCE(mvid,''),COALESCE(duration,0) FROM favorites WHERE COALESCE(user_id,0)=? ORDER BY id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlaylistItem{}
	for rows.Next() {
		var it PlaylistItem
		if err := rows.Scan(&it.ItemID, &it.Title, &it.Artist, &it.Album, &it.Source, &it.Cover, &it.Stream, &it.RefID, &it.MVID, &it.Duration); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// toggleFavorite 已收藏则取消，未收藏则加入；事务内完成，返回是否收藏
func (s *Store) toggleFavorite(userID int64, it PlaylistItem) (bool, error) {
	identity := favoriteIdentity(it)
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM favorites WHERE COALESCE(user_id,0)=? AND identity=?`, userID, identity)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return false, tx.Commit()
	}
	if _, err := tx.Exec(`INSERT INTO favorites(user_id,title,artist,album,source,cover,stream,ref_id,mvid,duration,identity) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		userID, it.Title, it.Artist, it.Album, it.Source, it.Cover, it.Stream, it.RefID, it.MVID, it.Duration, identity); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func registerFavoriteHandlers(mux *http.ServeMux, app *App) {
	store := app.store
	_ = store.initFavorites()
	mux.HandleFunc("/api/favorites", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		user := currentUser(r)
		if r.Method == http.MethodGet {
			items, err := store.listFavorites(user.ID)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"items": items})
			return
		}
		if r.Method == http.MethodPost {
			var it PlaylistItem
			if err := json.NewDecoder(r.Body).Decode(&it); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
			fav, err := store.toggleFavorite(user.ID, it)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]bool{"favorite": fav})
			return
		}
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}))
}
