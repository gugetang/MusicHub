package main

import (
	"encoding/json"
	"net/http"
)

// 收藏：独立表，按 source+ref_id+title 去重，点爱心切换
func (s *Store) initFavorites() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS favorites(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT, artist TEXT, album TEXT, source TEXT, cover TEXT, stream TEXT, ref_id TEXT,
		created_at TEXT DEFAULT CURRENT_TIMESTAMP,
		UNIQUE(source, ref_id, title))`)
	return err
}

func (s *Store) listFavorites() ([]PlaylistItem, error) {
	rows, err := s.db.Query(`SELECT id,title,artist,album,source,cover,stream,ref_id FROM favorites ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlaylistItem{}
	for rows.Next() {
		var it PlaylistItem
		if err := rows.Scan(&it.ItemID, &it.Title, &it.Artist, &it.Album, &it.Source, &it.Cover, &it.Stream, &it.RefID); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// toggleFavorite 已收藏则取消，未收藏则加入；返回是否收藏
func (s *Store) toggleFavorite(it PlaylistItem) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM favorites WHERE source=? AND ref_id=? AND title=?`, it.Source, it.RefID, it.Title)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return false, nil
	}
	_, err = s.db.Exec(`INSERT OR IGNORE INTO favorites(title,artist,album,source,cover,stream,ref_id) VALUES(?,?,?,?,?,?,?)`,
		it.Title, it.Artist, it.Album, it.Source, it.Cover, it.Stream, it.RefID)
	return err == nil, err
}

func registerFavoriteHandlers(mux *http.ServeMux, store *Store) {
	_ = store.initFavorites()
	mux.HandleFunc("/api/favorites", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			items, err := store.listFavorites()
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
			fav, err := store.toggleFavorite(it)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]bool{"favorite": fav})
			return
		}
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	})
}
