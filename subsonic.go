package main

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Subsonic 接口：/rest/*.view，支持 u/p（明文或 enc:hex）与 t/s（md5(password+salt)）
type subsonicServer struct {
	app *App
}

func constTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// authUser Subsonic 鉴权，返回歌单所有者 user_id。
// 优先注册用户：u+p（明文或 enc:hex）用 PBKDF2 哈希校验；注册密码不存明文，
// 故 t/s（md5(password+salt)）无法校验注册用户，只兼容旧配置账号。
// 旧配置账号视为旧数据/管理员：映射到首个管理员（无管理员时为旧数据 0）。
func (s *subsonicServer) authUser(r *http.Request) (int64, bool) {
	q := r.URL.Query()
	username := q.Get("u")
	if username == "" {
		return 0, false
	}
	if u, err := s.app.store.userByEmail(username); err == nil { // u 为注册邮箱（大小写不敏感）
		// 注册用户存在时不再回退旧配置，避免同名旧密码绕过
		p := q.Get("p")
		if p == "" || u.Disabled {
			return 0, false
		}
		if strings.HasPrefix(p, "enc:") {
			b, err := hex.DecodeString(p[4:])
			if err != nil {
				return 0, false
			}
			p = string(b)
		}
		if verifyPassword(p, u.passwordHash) {
			return u.ID, true
		}
		return 0, false
	}
	// 旧配置兼容：未设置时回退 env/默认；用户明确清空（墓碑）后 env 不复活
	user := s.app.store.getSetting("subsonic_username", envOr("SUBSONIC_USERNAME", "admin"))
	pass := s.app.store.getSetting("subsonic_password", envOr("SUBSONIC_PASSWORD", ""))
	if user == "" || pass == "" {
		return 0, false
	}
	if !constTimeEqual(username, user) {
		return 0, false
	}
	ok := false
	if p := q.Get("p"); p != "" {
		if strings.HasPrefix(p, "enc:") {
			b, err := hex.DecodeString(p[4:])
			ok = err == nil && constTimeEqual(string(b), pass)
		} else {
			ok = constTimeEqual(p, pass)
		}
	} else if t, salt := q.Get("t"), q.Get("s"); t != "" && salt != "" {
		sum := md5.Sum([]byte(pass + salt))
		ok = constTimeEqual(hex.EncodeToString(sum[:]), strings.ToLower(t))
	}
	if !ok {
		return 0, false
	}
	var adminID int64
	if err := s.app.store.db.QueryRow(`SELECT id FROM users WHERE role='admin' ORDER BY id LIMIT 1`).Scan(&adminID); err == nil {
		return adminID, true
	}
	return 0, true
}

func (s *subsonicServer) authOK(r *http.Request) bool {
	_, ok := s.authUser(r)
	return ok
}

// clampPageParam 解析分页参数并钳制到 [min,max]；缺失/非法用 def
func clampPageParam(r *http.Request, name string, def, min, max int) int {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// paginate 按 offset/count 切片，offset/count 已钳制时仍防越界与溢出
func paginate[T any](items []T, offset, count int) []T {
	if offset < 0 {
		offset = 0
	}
	if count < 0 {
		count = 0
	}
	if offset >= len(items) {
		return []T{}
	}
	end := offset + count
	if end < offset || end > len(items) {
		end = len(items)
	}
	return items[offset:end]
}

type subsonicResponse struct {
	XMLName       xml.Name         `xml:"subsonic-response" json:"-"`
	Status        string           `xml:"status,attr" json:"status"`
	Version       string           `xml:"version,attr" json:"version"`
	Type          string           `xml:"type,attr" json:"type"`
	ServerVersion string           `xml:"serverVersion,attr" json:"serverVersion"`
	OpenSubsonic  bool             `xml:"openSubsonic,attr" json:"openSubsonic"`
	License       *subLicense      `xml:"license,omitempty" json:"license,omitempty"`
	Error         *subError        `xml:"error,omitempty" json:"error,omitempty"`
	MusicFolders  *subMusicFolders `xml:"musicFolders,omitempty" json:"musicFolders,omitempty"`
	Indexes       *subIndexes      `xml:"indexes,omitempty" json:"indexes,omitempty"`
	Artists       *subArtists      `xml:"artists,omitempty" json:"artists,omitempty"`
	Artist        *subArtist       `xml:"artist,omitempty" json:"artist,omitempty"`
	Album         *subAlbum        `xml:"album,omitempty" json:"album,omitempty"`
	AlbumList2    *subAlbumList2   `xml:"albumList2,omitempty" json:"albumList2,omitempty"`
	Song          *subSong         `xml:"song,omitempty" json:"song,omitempty"`
	SearchResult3 *subSearch3      `xml:"searchResult3,omitempty" json:"searchResult3,omitempty"`
	Playlists     *subPlaylists    `xml:"playlists,omitempty" json:"playlists,omitempty"`
	Playlist      *subPlaylist     `xml:"playlist,omitempty" json:"playlist,omitempty"`
}

type subLicense struct {
	Valid bool `xml:"valid,attr" json:"valid"`
}
type subError struct {
	Code    int    `xml:"code,attr" json:"code"`
	Message string `xml:"message,attr" json:"message"`
}
type subMusicFolders struct {
	Folders []subMusicFolder `xml:"musicFolder" json:"musicFolder"`
}
type subMusicFolder struct {
	ID   int    `xml:"id,attr" json:"id"`
	Name string `xml:"name,attr" json:"name"`
}
type subIndexes struct {
	LastModified int64      `xml:"lastModified,attr" json:"lastModified"`
	Index        []subIndex `xml:"index" json:"index"`
}
type subIndex struct {
	Name    string      `xml:"name,attr" json:"name"`
	Artists []subArtist `xml:"artist" json:"artist"`
}
type subArtists struct {
	Index []subIndex `xml:"index" json:"index"`
}
type subArtist struct {
	ID         string     `xml:"id,attr" json:"id"`
	Name       string     `xml:"name,attr" json:"name"`
	AlbumCount int        `xml:"albumCount,attr,omitempty" json:"albumCount,omitempty"`
	Album      []subAlbum `xml:"album,omitempty" json:"album,omitempty"`
}
type subAlbum struct {
	ID        string    `xml:"id,attr" json:"id"`
	Name      string    `xml:"name,attr" json:"name"`
	Artist    string    `xml:"artist,attr" json:"artist"`
	ArtistID  string    `xml:"artistId,attr" json:"artistId"`
	SongCount int       `xml:"songCount,attr" json:"songCount"`
	Duration  int       `xml:"duration,attr" json:"duration"`
	CoverArt  string    `xml:"coverArt,attr,omitempty" json:"coverArt,omitempty"`
	Song      []subSong `xml:"song,omitempty" json:"song,omitempty"`
}
type subAlbumList2 struct {
	Album []subAlbum `xml:"album" json:"album"`
}
type subSong struct {
	ID          string `xml:"id,attr" json:"id"`
	Parent      string `xml:"parent,attr" json:"parent"`
	Title       string `xml:"title,attr" json:"title"`
	Album       string `xml:"album,attr" json:"album"`
	Artist      string `xml:"artist,attr" json:"artist"`
	AlbumID     string `xml:"albumId,attr" json:"albumId"`
	ArtistID    string `xml:"artistId,attr" json:"artistId"`
	Duration    int    `xml:"duration,attr" json:"duration"`
	Size        int64  `xml:"size,attr" json:"size"`
	Suffix      string `xml:"suffix,attr" json:"suffix"`
	ContentType string `xml:"contentType,attr" json:"contentType"`
	CoverArt    string `xml:"coverArt,attr" json:"coverArt"`
	IsDir       bool   `xml:"isDir,attr" json:"isDir"`
	Type        string `xml:"type,attr" json:"type"`
}
type subSearch3 struct {
	Artist []subArtist `xml:"artist,omitempty" json:"artist,omitempty"`
	Album  []subAlbum  `xml:"album,omitempty" json:"album,omitempty"`
	Song   []subSong   `xml:"song,omitempty" json:"song,omitempty"`
}
type subPlaylists struct {
	Playlist []subPlaylist `xml:"playlist" json:"playlist"`
}
type subPlaylist struct {
	ID        string    `xml:"id,attr" json:"id"`
	Name      string    `xml:"name,attr" json:"name"`
	SongCount int       `xml:"songCount,attr" json:"songCount"`
	Entry     []subSong `xml:"entry,omitempty" json:"entry,omitempty"`
}

func artistID(name string) string { return "ar-" + strconv.FormatInt(int64(hashStr(name)), 36) }
func albumID(artist, album string) string {
	return "al-" + strconv.FormatInt(int64(hashStr(artist+"|"+album)), 36)
}
func hashStr(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

func toSubSong(sg Song) subSong {
	return subSong{
		ID: strconv.FormatInt(sg.ID, 10), Parent: albumID(sg.Artist, sg.Album),
		Title: sg.Title, Album: sg.Album, Artist: sg.Artist,
		AlbumID: albumID(sg.Artist, sg.Album), ArtistID: artistID(sg.Artist),
		Duration: sg.Duration, Size: sg.Size, Suffix: sg.Format,
		ContentType: contentTypeFor("." + sg.Format),
		CoverArt:    strconv.FormatInt(sg.ID, 10), Type: "music",
	}
}

func (s *subsonicServer) respond(w http.ResponseWriter, r *http.Request, resp *subsonicResponse) {
	resp.Version = "1.16.1"
	resp.Type = "MusicHub"
	resp.ServerVersion = "1.0.0"
	resp.OpenSubsonic = true
	if resp.Status == "" {
		resp.Status = "ok"
	}
	if r.URL.Query().Get("f") == "json" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": resp})
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write([]byte(xml.Header))
	enc := xml.NewEncoder(w)
	_ = enc.Encode(resp)
}

func (s *subsonicServer) fail(w http.ResponseWriter, r *http.Request, code int, msg string) {
	s.respond(w, r, &subsonicResponse{Status: "failed", Error: &subError{Code: code, Message: msg}})
}

func (s *subsonicServer) handle(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/rest/"), ".view")
	if s.app.rateLimited(w, r, "subsonic", 600, time.Minute) {
		return
	}
	ownerID, ok := s.authUser(r)
	if !ok {
		s.fail(w, r, 40, "Wrong email or password")
		return
	}
	songs, err := s.app.store.listSongs("")
	if err != nil {
		s.fail(w, r, 0, "Internal error")
		return
	}
	switch method {
	case "ping":
		s.respond(w, r, &subsonicResponse{})
	case "getLicense":
		s.respond(w, r, &subsonicResponse{License: &subLicense{Valid: true}})
	case "getMusicFolders":
		s.respond(w, r, &subsonicResponse{MusicFolders: &subMusicFolders{Folders: []subMusicFolder{{ID: 1, Name: "Music"}}}})
	case "getIndexes", "getArtists":
		idx := buildArtistIndex(songs)
		if method == "getIndexes" {
			s.respond(w, r, &subsonicResponse{Indexes: &subIndexes{Index: idx}})
		} else {
			s.respond(w, r, &subsonicResponse{Artists: &subArtists{Index: idx}})
		}
	case "getArtist":
		id := r.URL.Query().Get("id")
		albums := albumsOf(songs, func(sg Song) bool { return artistID(sg.Artist) == id })
		name := ""
		for _, sg := range songs {
			if artistID(sg.Artist) == id {
				name = sg.Artist
				break
			}
		}
		if name == "" {
			s.fail(w, r, 70, "Artist not found")
			return
		}
		s.respond(w, r, &subsonicResponse{Artist: &subArtist{ID: id, Name: name, AlbumCount: len(albums), Album: albums}})
	case "getAlbum":
		id := r.URL.Query().Get("id")
		var albumSongs []subSong
		var alb subAlbum
		found := false
		for _, sg := range songs {
			if albumID(sg.Artist, sg.Album) == id {
				if !found {
					alb = subAlbum{ID: id, Name: sg.Album, Artist: sg.Artist, ArtistID: artistID(sg.Artist), CoverArt: strconv.FormatInt(sg.ID, 10)}
					found = true
				}
				albumSongs = append(albumSongs, toSubSong(sg))
				alb.Duration += sg.Duration
			}
		}
		if !found {
			s.fail(w, r, 70, "Album not found")
			return
		}
		alb.SongCount = len(albumSongs)
		alb.Song = albumSongs
		s.respond(w, r, &subsonicResponse{Album: &alb})
	case "getAlbumList2":
		size := clampPageParam(r, "size", 50, 1, 500)
		offset := clampPageParam(r, "offset", 0, 0, 1<<30)
		albums := albumsOf(songs, nil)
		s.respond(w, r, &subsonicResponse{AlbumList2: &subAlbumList2{Album: paginate(albums, offset, size)}})
	case "getSong":
		id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		sg, err := s.app.store.songByID(id)
		if err != nil {
			s.fail(w, r, 70, "Song not found")
			return
		}
		ss := toSubSong(*sg)
		s.respond(w, r, &subsonicResponse{Song: &ss})
	case "search3":
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("query")))
		var sr subSearch3
		artistSeen := map[string]bool{}
		albumSeen := map[string]bool{}
		for _, sg := range songs {
			// query=*（及空）匹配全部，Subsonic 客户端常用 * 拉全量
			if q == "" || q == "*" || strings.Contains(strings.ToLower(sg.Title+" "+sg.Artist+" "+sg.Album), q) {
				sr.Song = append(sr.Song, toSubSong(sg))
				if !artistSeen[sg.Artist] {
					artistSeen[sg.Artist] = true
					sr.Artist = append(sr.Artist, subArtist{ID: artistID(sg.Artist), Name: sg.Artist})
				}
				aid := albumID(sg.Artist, sg.Album)
				if !albumSeen[aid] {
					albumSeen[aid] = true
					sr.Album = append(sr.Album, subAlbum{ID: aid, Name: sg.Album, Artist: sg.Artist, ArtistID: artistID(sg.Artist), CoverArt: strconv.FormatInt(sg.ID, 10)})
				}
			}
		}
		// 尊重 artist/album/song 的 count/offset（默认各 20，钳制 0..500）
		sr.Artist = paginate(sr.Artist, clampPageParam(r, "artistOffset", 0, 0, 1<<30), clampPageParam(r, "artistCount", 20, 0, 500))
		sr.Album = paginate(sr.Album, clampPageParam(r, "albumOffset", 0, 0, 1<<30), clampPageParam(r, "albumCount", 20, 0, 500))
		sr.Song = paginate(sr.Song, clampPageParam(r, "songOffset", 0, 0, 1<<30), clampPageParam(r, "songCount", 20, 0, 500))
		s.respond(w, r, &subsonicResponse{SearchResult3: &sr})
	case "stream", "download":
		id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		sg, err := s.app.store.songByID(id)
		if err != nil {
			s.fail(w, r, 70, "Song not found")
			return
		}
		path, err := s.app.localSongFilePath(sg)
		if err != nil {
			s.fail(w, r, 70, "File not found")
			return
		}
		f, err := os.Open(path)
		if err != nil {
			s.fail(w, r, 70, "File not found")
			return
		}
		defer f.Close()
		modTime := time.Time{}
		if info, err := f.Stat(); err == nil {
			modTime = info.ModTime()
		}
		w.Header().Set("Content-Type", contentTypeFor("."+sg.Format))
		http.ServeContent(w, r, sg.Title+"."+sg.Format, modTime, f)
	case "getCoverArt":
		id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		cover, mime := s.app.store.songCover(id)
		serveCover(w, cover, mime)
	case "getPlaylists":
		pls, _ := s.app.store.listPlaylists(ownerID)
		out := []subPlaylist{}
		for _, p := range pls {
			out = append(out, subPlaylist{ID: strconv.FormatInt(p.ID, 10), Name: p.Name, SongCount: p.Count})
		}
		s.respond(w, r, &subsonicResponse{Playlists: &subPlaylists{Playlist: out}})
	case "getPlaylist":
		id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		name, items, err := s.app.store.playlistItems(ownerID, id)
		if err != nil {
			s.fail(w, r, 70, "Playlist not found")
			return
		}
		pl := subPlaylist{ID: strconv.FormatInt(id, 10), Name: name, SongCount: len(items)}
		for _, it := range items {
			pl.Entry = append(pl.Entry, subSong{ID: it.RefID, Title: it.Title, Artist: it.Artist, Album: it.Album, Type: "music"})
		}
		s.respond(w, r, &subsonicResponse{Playlist: &pl})
	default:
		s.fail(w, r, 0, fmt.Sprintf("Method %s not implemented", method))
	}
}

func buildArtistIndex(songs []Song) []subIndex {
	byArtist := map[string]int{} // artist -> album count approx via set
	albumSet := map[string]map[string]bool{}
	for _, sg := range songs {
		if albumSet[sg.Artist] == nil {
			albumSet[sg.Artist] = map[string]bool{}
		}
		albumSet[sg.Artist][sg.Album] = true
	}
	for a := range albumSet {
		byArtist[a] = len(albumSet[a])
	}
	groups := map[string][]subArtist{}
	for name, cnt := range byArtist {
		key := "#"
		if name != "" {
			r := []rune(strings.ToUpper(name))[0]
			if r >= 'A' && r <= 'Z' {
				key = string(r)
			}
		}
		groups[key] = append(groups[key], subArtist{ID: artistID(name), Name: name, AlbumCount: cnt})
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []subIndex{}
	for _, k := range keys {
		arts := groups[k]
		sort.Slice(arts, func(i, j int) bool { return arts[i].Name < arts[j].Name })
		out = append(out, subIndex{Name: k, Artists: arts})
	}
	return out
}

func albumsOf(songs []Song, filter func(Song) bool) []subAlbum {
	seen := map[string]*subAlbum{}
	order := []string{}
	for _, sg := range songs {
		if filter != nil && !filter(sg) {
			continue
		}
		id := albumID(sg.Artist, sg.Album)
		if _, ok := seen[id]; !ok {
			seen[id] = &subAlbum{ID: id, Name: sg.Album, Artist: sg.Artist, ArtistID: artistID(sg.Artist), CoverArt: strconv.FormatInt(sg.ID, 10)}
			order = append(order, id)
		}
		seen[id].SongCount++
		seen[id].Duration += sg.Duration
	}
	out := []subAlbum{}
	for _, id := range order {
		out = append(out, *seen[id])
	}
	return out
}

func placeholderCover() []byte {
	return []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="300" height="300"><rect width="300" height="300" fill="#fa2d48"/><text x="150" y="165" font-size="90" text-anchor="middle" fill="#fff">♪</text></svg>`)
}
