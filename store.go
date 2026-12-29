package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

var errNotFound = errors.New("not found")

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

type Store struct {
	db     *sql.DB
	scanMu sync.Mutex // 串行化本地扫描（启动后台扫描与手动扫描不并发）
	authMu sync.Mutex // 串行化注册/管理员变更，避免首个管理员与最后管理员竞态
}

func openStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(dataDir, 0o700) // 已有目录也收紧；挂载卷等失败不阻塞启动
	dbPath := filepath.Join(dataDir, "musichub.db")
	// 预创建 0600，避免 sqlite 以默认权限建库（含设置里的密码）
	if f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
		_ = f.Close()
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)")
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
			cover BLOB, cover_mime TEXT, mtime_ns INTEGER DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE IF NOT EXISTS playlists(id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER DEFAULT 0, name TEXT, created_at TEXT DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE IF NOT EXISTS playlist_items(
			id INTEGER PRIMARY KEY AUTOINCREMENT, playlist_id INTEGER,
			title TEXT, artist TEXT, album TEXT, source TEXT, cover TEXT, stream TEXT, ref_id TEXT, mvid TEXT, duration INTEGER DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS favorites(
			id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER DEFAULT 0,
			title TEXT, artist TEXT, album TEXT, source TEXT, cover TEXT, stream TEXT, ref_id TEXT, mvid TEXT, duration INTEGER DEFAULT 0,
			identity TEXT,
			created_at TEXT DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(user_id, identity))`,
		`CREATE TABLE IF NOT EXISTS users(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT NOT NULL COLLATE NOCASE UNIQUE,
			nickname TEXT NOT NULL DEFAULT '',
			password_hash TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'user' CHECK(role IN ('admin','user')),
			disabled INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE IF NOT EXISTS sessions(
			token_hash TEXT PRIMARY KEY,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			created_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at)`,
		`CREATE TABLE IF NOT EXISTS user_settings(
			user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			settings_json TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE IF NOT EXISTS history(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			identity TEXT NOT NULL,
			title TEXT, artist TEXT, album TEXT, source TEXT, cover TEXT, stream TEXT, ref_id TEXT, mvid TEXT, duration INTEGER DEFAULT 0,
			played_at INTEGER NOT NULL,
			UNIQUE(user_id, identity))`,
		`CREATE INDEX IF NOT EXISTS idx_history_user_played ON history(user_id, played_at DESC)`,
		`CREATE TABLE IF NOT EXISTS shares(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			token_hash TEXT NOT NULL UNIQUE,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			kind TEXT NOT NULL CHECK(kind IN ('playlist','song')),
			playlist_id INTEGER DEFAULT 0,
			song_json TEXT DEFAULT '',
			title TEXT DEFAULT '',
			expires_at INTEGER NOT NULL DEFAULT 0,
			revoked INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS idx_shares_user ON shares(user_id)`,
		`CREATE TABLE IF NOT EXISTS cloud_songs(
			id TEXT PRIMARY KEY,
			path TEXT NOT NULL UNIQUE,
			title TEXT, artist TEXT, album TEXT, size INTEGER DEFAULT 0, format TEXT,
			updated_at INTEGER NOT NULL DEFAULT 0)`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			return nil, fmt.Errorf("init db: %w", err)
		}
	}
	// 旧库迁移：补列（已存在则忽略）
	for _, q := range []string{
		`ALTER TABLE songs ADD COLUMN mtime_ns INTEGER DEFAULT 0`,
		`ALTER TABLE favorites ADD COLUMN identity TEXT`,
		`ALTER TABLE playlist_items ADD COLUMN mvid TEXT`,
		`ALTER TABLE playlist_items ADD COLUMN duration INTEGER DEFAULT 0`,
		`ALTER TABLE favorites ADD COLUMN mvid TEXT`,
		`ALTER TABLE favorites ADD COLUMN duration INTEGER DEFAULT 0`,
		`ALTER TABLE playlists ADD COLUMN user_id INTEGER DEFAULT 0`,
		`ALTER TABLE favorites ADD COLUMN user_id INTEGER DEFAULT 0`,
	} {
		if _, err := db.Exec(q); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return nil, fmt.Errorf("migrate db: %w", err)
		}
	}
	if err := s.migrateUserOwnership(); err != nil {
		return nil, err
	}
	if err := s.migrateFavoritesIdentity(); err != nil {
		return nil, err
	}
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Chmod(p, 0o600)
	}
	return s, nil
}

// ---- 设置 ----
//
// 三态语义（区分未设置与已清空，避免清空后被 env 复活）：
//   - 无行          = 未设置，getSetting 返回默认值（env/内置默认，首次部署语义不变）
//   - value IS NULL = 用户明确清空，getSetting 返回 ""，env 不再生效
//   - value = 'x'   = 已设置
//   - value = ”    = 旧版本写入的空值（旧代码保存表单时写入），按未设置处理以兼容存量库
func (s *Store) lookupSetting(key string) (val string, set bool) {
	var v sql.NullString
	if err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		return "", false
	}
	if !v.Valid {
		return "", true // 明确清空
	}
	if v.String == "" {
		return "", false // 旧版空值 = 未设置
	}
	return v.String, true
}

func (s *Store) getSetting(key, def string) string {
	if v, set := s.lookupSetting(key); set {
		return v
	}
	return def
}

// setSetting 写单个设置；value=="" 表示明确清空（写 NULL 墓碑，env 不复活）
func (s *Store) setSetting(key, value string) error {
	return s.setSettings(map[string]string{key: value})
}

// setSettings 多键事务写入；任一失败整体回滚。value=="" 为明确清空。
func (s *Store) setSettings(kv map[string]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range kv {
		var arg any
		if v != "" {
			arg = v
		} // v=="" -> NULL 墓碑
		if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, arg); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) upsertSong(sg *Song, cover []byte, coverMime string, mtimeNs int64) error {
	_, err := s.db.Exec(`INSERT INTO songs(path,title,artist,album,duration,size,format,cover,cover_mime,mtime_ns)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET title=excluded.title,artist=excluded.artist,album=excluded.album,
		duration=excluded.duration,size=excluded.size,format=excluded.format,cover=excluded.cover,cover_mime=excluded.cover_mime,mtime_ns=excluded.mtime_ns`,
		sg.Path, sg.Title, sg.Artist, sg.Album, sg.Duration, sg.Size, sg.Format, cover, coverMime, mtimeNs)
	return err
}

// songIndexState 返回已索引文件的 size/mtime，供增量扫描跳过未变文件
func (s *Store) songIndexState() (map[string][2]int64, error) {
	rows, err := s.db.Query(`SELECT path,size,COALESCE(mtime_ns,0) FROM songs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]int64{}
	for rows.Next() {
		var p string
		var size, mtime int64
		if err := rows.Scan(&p, &size, &mtime); err != nil {
			return nil, err
		}
		out[p] = [2]int64{size, mtime}
	}
	return out, rows.Err()
}

func (s *Store) deleteSongsByPaths(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range paths {
		if _, err := tx.Exec(`DELETE FROM songs WHERE path=?`, p); err != nil {
			return err
		}
	}
	return tx.Commit()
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
	ItemID   int64  `json:"item_id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Source   string `json:"source"`
	Cover    string `json:"cover"`
	Stream   string `json:"stream"`
	RefID    string `json:"ref_id"`
	MVID     string `json:"mvid,omitempty"`
	Duration int    `json:"duration,omitempty"`
}

func (s *Store) listPlaylists(userID int64) ([]Playlist, error) {
	rows, err := s.db.Query(`SELECT p.id,p.name,COUNT(i.id) FROM playlists p LEFT JOIN playlist_items i ON i.playlist_id=p.id WHERE COALESCE(p.user_id,0)=? GROUP BY p.id ORDER BY p.id`, userID)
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

func (s *Store) createPlaylist(userID int64, name string) (int64, error) {
	if strings.TrimSpace(name) == "" {
		name = "未命名歌单"
	}
	res, err := s.db.Exec(`INSERT INTO playlists(user_id,name) VALUES(?,?)`, userID, name)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) deletePlaylist(userID, id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM playlists WHERE id=? AND COALESCE(user_id,0)=?`, id, userID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return errNotFound
	}
	if _, err := tx.Exec(`DELETE FROM playlist_items WHERE playlist_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM playlists WHERE id=? AND COALESCE(user_id,0)=?`, id, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) playlistItems(userID, id int64) (string, []PlaylistItem, error) {
	var name string
	if err := s.db.QueryRow(`SELECT name FROM playlists WHERE id=? AND COALESCE(user_id,0)=?`, id, userID).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, errNotFound
		}
		return "", nil, err
	}
	rows, err := s.db.Query(`SELECT id,title,artist,album,source,cover,stream,ref_id,COALESCE(mvid,''),COALESCE(duration,0) FROM playlist_items WHERE playlist_id=? ORDER BY id`, id)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	out := []PlaylistItem{}
	for rows.Next() {
		var it PlaylistItem
		if err := rows.Scan(&it.ItemID, &it.Title, &it.Artist, &it.Album, &it.Source, &it.Cover, &it.Stream, &it.RefID, &it.MVID, &it.Duration); err != nil {
			return "", nil, err
		}
		out = append(out, it)
	}
	return name, out, rows.Err()
}

func (s *Store) addPlaylistItem(userID, pid int64, it PlaylistItem) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM playlists WHERE id=? AND COALESCE(user_id,0)=?`, pid, userID).Scan(&exists); err != nil {
		return 0, err
	}
	if exists == 0 {
		return 0, errNotFound
	}
	res, err := tx.Exec(`INSERT INTO playlist_items(playlist_id,title,artist,album,source,cover,stream,ref_id,mvid,duration) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		pid, it.Title, it.Artist, it.Album, it.Source, it.Cover, it.Stream, it.RefID, it.MVID, it.Duration)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) removePlaylistItem(userID, pid, itemID int64) error {
	res, err := s.db.Exec(`DELETE FROM playlist_items WHERE playlist_id=? AND id=? AND EXISTS(SELECT 1 FROM playlists WHERE id=? AND COALESCE(user_id,0)=?)`, pid, itemID, pid, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}
