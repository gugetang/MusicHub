package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

type Song struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Duration int    `json:"duration"`
	Source   string `json:"source"`
	Path     string `json:"-"`
	Cover    string `json:"cover"`
	Stream   string `json:"stream"`
	Size     int64  `json:"size"`
	Format   string `json:"format"`
}

type Store struct{ db *sql.DB }

func openStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "musichub.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS songs(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			path TEXT UNIQUE, title TEXT, artist TEXT, album TEXT,
			duration INTEGER DEFAULT 0, size INTEGER DEFAULT 0, format TEXT,
			cover BLOB, cover_mime TEXT)`,
		`CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE IF NOT EXISTS playlists(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, created_at TEXT DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE IF NOT EXISTS playlist_items(
			id INTEGER PRIMARY KEY AUTOINCREMENT, playlist_id INTEGER,
			title TEXT, artist TEXT, album TEXT, source TEXT, cover TEXT, stream TEXT, ref_id TEXT)`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			return nil, fmt.Errorf("init db: %w", err)
		}
	}
	return s, nil
}

func (s *Store) getSetting(key, def string) string {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil || v == "" {
		return def
	}
	return v
}

func (s *Store) setSetting(key, value string) {
	_, _ = s.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
}

func (s *Store) upsertSong(sg *Song, cover []byte, coverMime string) error {
	_, err := s.db.Exec(`INSERT INTO songs(path,title,artist,album,duration,size,format,cover,cover_mime)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET title=excluded.title,artist=excluded.artist,album=excluded.album,
		duration=excluded.duration,size=excluded.size,format=excluded.format,cover=excluded.cover,cover_mime=excluded.cover_mime`,
		sg.Path, sg.Title, sg.Artist, sg.Album, sg.Duration, sg.Size, sg.Format, cover, coverMime)
	return err
}

func (s *Store) listSongs(q string) ([]Song, error) {
	rows, err := s.db.Query(`SELECT id,path,title,artist,album,duration,size,format FROM songs
		WHERE (?='' OR title LIKE '%'||?||'%' OR artist LIKE '%'||?||'%' OR album LIKE '%'||?||'%')
		ORDER BY artist, album, title`, q, q, q, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Song
	for rows.Next() {
		var sg Song
		if err := rows.Scan(&sg.ID, &sg.Path, &sg.Title, &sg.Artist, &sg.Album, &sg.Duration, &sg.Size, &sg.Format); err != nil {
			return nil, err
		}
		sg.Source = "local"
		sg.Cover = fmt.Sprintf("/api/cover/local/%d", sg.ID)
		sg.Stream = fmt.Sprintf("/api/stream/local/%d", sg.ID)
		out = append(out, sg)
	}
	if out == nil {
		out = []Song{}
	}
	return out, rows.Err()
}

func (s *Store) songByID(id int64) (*Song, error) {
	var sg Song
	err := s.db.QueryRow(`SELECT id,path,title,artist,album,duration,size,format FROM songs WHERE id=?`, id).
		Scan(&sg.ID, &sg.Path, &sg.Title, &sg.Artist, &sg.Album, &sg.Duration, &sg.Size, &sg.Format)
	if err != nil {
		return nil, err
	}
	sg.Source = "local"
	sg.Cover = fmt.Sprintf("/api/cover/local/%d", sg.ID)
	sg.Stream = fmt.Sprintf("/api/stream/local/%d", sg.ID)
	return &sg, nil
}

func (s *Store) songCover(id int64) ([]byte, string) {
	var cover []byte
	var mime sql.NullString
	if err := s.db.QueryRow(`SELECT cover,cover_mime FROM songs WHERE id=?`, id).Scan(&cover, &mime); err != nil {
		return nil, ""
	}
	return cover, mime.String
}

type Album struct {
	Name   string `json:"name"`
	Artist string `json:"artist"`
	Count  int    `json:"count"`
	Cover  string `json:"cover"`
}

func (s *Store) listAlbums() ([]Album, error) {
	rows, err := s.db.Query(`SELECT album, artist, COUNT(*), MIN(id) FROM songs GROUP BY album, artist ORDER BY artist, album`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Album{}
	for rows.Next() {
		var a Album
		var minID int64
		if err := rows.Scan(&a.Name, &a.Artist, &a.Count, &minID); err != nil {
			return nil, err
		}
		if a.Name == "" {
			a.Name = "未知专辑"
		}
		a.Cover = fmt.Sprintf("/api/cover/local/%d", minID)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---- playlists ----

type Playlist struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type PlaylistItem struct {
	ItemID int64  `json:"item_id"`
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Album  string `json:"album"`
	Source string `json:"source"`
	Cover  string `json:"cover"`
	Stream string `json:"stream"`
	RefID  string `json:"ref_id"`
}

func (s *Store) listPlaylists() ([]Playlist, error) {
	rows, err := s.db.Query(`SELECT p.id,p.name,COUNT(i.id) FROM playlists p LEFT JOIN playlist_items i ON i.playlist_id=p.id GROUP BY p.id ORDER BY p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Playlist{}
	for rows.Next() {
		var p Playlist
		if err := rows.Scan(&p.ID, &p.Name, &p.Count); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) createPlaylist(name string) (int64, error) {
	if strings.TrimSpace(name) == "" {
		name = "未命名歌单"
	}
	res, err := s.db.Exec(`INSERT INTO playlists(name) VALUES(?)`, name)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) deletePlaylist(id int64) error {
	if _, err := s.db.Exec(`DELETE FROM playlist_items WHERE playlist_id=?`, id); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM playlists WHERE id=?`, id)
	return err
}

func (s *Store) playlistItems(id int64) (string, []PlaylistItem, error) {
	var name string
	if err := s.db.QueryRow(`SELECT name FROM playlists WHERE id=?`, id).Scan(&name); err != nil {
		return "", nil, err
	}
	rows, err := s.db.Query(`SELECT id,title,artist,album,source,cover,stream,ref_id FROM playlist_items WHERE playlist_id=? ORDER BY id`, id)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	out := []PlaylistItem{}
	for rows.Next() {
		var it PlaylistItem
		if err := rows.Scan(&it.ItemID, &it.Title, &it.Artist, &it.Album, &it.Source, &it.Cover, &it.Stream, &it.RefID); err != nil {
			return "", nil, err
		}
		out = append(out, it)
	}
	return name, out, rows.Err()
}

func (s *Store) addPlaylistItem(pid int64, it PlaylistItem) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO playlist_items(playlist_id,title,artist,album,source,cover,stream,ref_id) VALUES(?,?,?,?,?,?,?,?)`,
		pid, it.Title, it.Artist, it.Album, it.Source, it.Cover, it.Stream, it.RefID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) removePlaylistItem(pid, itemID int64) error {
	_, err := s.db.Exec(`DELETE FROM playlist_items WHERE playlist_id=? AND id=?`, pid, itemID)
	return err
}
