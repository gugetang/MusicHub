package main

// 歌单导入：粘贴网易云/QQ 音乐歌单链接或 ID，抓公开歌单曲目导入为当前用户新歌单。
// 安全：只允许固定官方 host（短链逐跳校验），出站走 safeHTTPClient（SSRF 防护），
// 接口限速 + 超时 + 曲目上限；失败明确报错，绝不假报成功。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const importMaxSongs = 1000

var importAllowedHosts = map[string]bool{
	"music.163.com": true, "163cn.tv": true,
	"y.qq.com": true, "i.y.qq.com": true, "c.y.qq.com": true,
}

var (
	reNeteaseID = regexp.MustCompile(`(?:playlist[/\?#].*?[?&]id=|/playlist/|playlist\?id=)(\d+)`)
	reQQDissID  = regexp.MustCompile(`(?:disstid=|/playlist/|playlist\?id=|/playsquare/)(\d+)`)
	rePureID    = regexp.MustCompile(`^\d+$`)
)

// parseImportInput 解析用户输入：返回平台 netease/qq 与歌单 ID。
// platformHint 为前端所选平台（auto/netease/qq），纯数字 ID 必须靠它区分。
func parseImportInput(input, platformHint string) (platform, id string, err error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", "", fmt.Errorf("请粘贴歌单链接或 ID")
	}
	hint := strings.ToLower(strings.TrimSpace(platformHint))
	if rePureID.MatchString(input) {
		if hint == "netease" || hint == "qq" {
			return hint, input, nil
		}
		return "", "", fmt.Errorf("纯数字 ID 无法区分平台，请选择网易云或 QQ 音乐")
	}
	// 从分享文案里抠 URL
	if i := strings.Index(input, "http"); i > 0 {
		input = input[i:]
	}
	input = strings.Fields(input)[0]
	u, perr := url.Parse(input)
	if perr != nil || u.Hostname() == "" {
		return "", "", fmt.Errorf("链接格式不正确")
	}
	host := strings.ToLower(u.Hostname())
	if !importAllowedHosts[host] {
		return "", "", fmt.Errorf("只支持网易云 / QQ 音乐歌单链接")
	}
	full := input
	if u.Fragment != "" {
		full += "#" + u.Fragment
	}
	switch host {
	case "music.163.com", "163cn.tv":
		if m := reNeteaseID.FindStringSubmatch(full); m != nil {
			return "netease", m[1], nil
		}
		if strings.Contains(full, "playlist") {
			if qid := u.Query().Get("id"); rePureID.MatchString(qid) {
				return "netease", qid, nil
			}
		}
		// 短链无 ID：跟随重定向（逐跳 host 白名单）再解析
		if host == "163cn.tv" {
			final, rerr := resolveImportRedirect(input)
			if rerr != nil {
				return "", "", rerr
			}
			return parseImportInput(final, "netease")
		}
		return "", "", fmt.Errorf("链接里没找到网易云歌单 ID")
	default: // QQ
		if m := reQQDissID.FindStringSubmatch(full); m != nil {
			return "qq", m[1], nil
		}
		for _, k := range []string{"disstid", "id"} {
			if k == "id" && !strings.Contains(full, "playlist") && !strings.Contains(full, "taoge") {
				continue
			}
			if qid := u.Query().Get(k); rePureID.MatchString(qid) {
				return "qq", qid, nil
			}
		}
		return "", "", fmt.Errorf("链接里没找到 QQ 歌单 ID")
	}
}

// resolveImportRedirect 跟随短链重定向，每一跳都校验 host 白名单
func resolveImportRedirect(start string) (string, error) {
	client := safeHTTPClient(10 * time.Second)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	cur := start
	for i := 0; i < 5; i++ {
		u, err := url.Parse(cur)
		if err != nil || !importAllowedHosts[strings.ToLower(u.Hostname())] {
			return "", fmt.Errorf("短链跳转到不支持的域名")
		}
		req, err := http.NewRequest(http.MethodGet, cur, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0")
		resp, err := client.Do(req)
		if err != nil {
			return "", fmt.Errorf("短链解析失败: %v", err)
		}
		loc := resp.Header.Get("Location")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if loc == "" {
			return cur, nil
		}
		next, err := u.Parse(loc)
		if err != nil {
			return "", fmt.Errorf("短链跳转地址无效")
		}
		cur = next.String()
	}
	return "", fmt.Errorf("短链重定向次数过多")
}

type importedPlaylist struct {
	Name  string
	Items []PlaylistItem
}

// fetchNeteaseImport 网易云公开歌单：detail 拿名称+曲目，trackIds 多于 tracks 时补拉 song/detail
func fetchNeteaseImport(id string) (*importedPlaylist, error) {
	u := "https://music.163.com/api/v6/playlist/detail?id=" + url.QueryEscape(id) + "&n=1000"
	var out struct {
		Code     int `json:"code"`
		Playlist struct {
			Name     string `json:"name"`
			TrackIDs []struct {
				ID int64 `json:"id"`
			} `json:"trackIds"`
			Tracks []neteaseTrack `json:"tracks"`
		} `json:"playlist"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://music.163.com/"}, &out); err != nil {
		return nil, fmt.Errorf("网易云歌单获取失败: %v", err)
	}
	if out.Playlist.Name == "" && len(out.Playlist.Tracks) == 0 && len(out.Playlist.TrackIDs) == 0 {
		return nil, fmt.Errorf("未获取到歌单（不存在、未公开或 ID 错误）")
	}
	tracks := out.Playlist.Tracks
	if len(out.Playlist.TrackIDs) > len(tracks) {
		have := map[int64]bool{}
		for _, t := range tracks {
			have[t.ID] = true
		}
		var missing []string
		for _, tid := range out.Playlist.TrackIDs {
			if !have[tid.ID] && len(tracks)+len(missing) < importMaxSongs {
				missing = append(missing, strconv.FormatInt(tid.ID, 10))
			}
		}
		for i := 0; i < len(missing); i += 200 {
			end := i + 200
			if end > len(missing) {
				end = len(missing)
			}
			du := "https://music.163.com/api/song/detail/?ids=[" + strings.Join(missing[i:end], ",") + "]"
			var dout struct {
				Songs []neteaseTrack `json:"songs"`
			}
			if err := httpGetJSON(du, map[string]string{"Referer": "https://music.163.com/"}, &dout); err != nil {
				return nil, fmt.Errorf("网易云曲目补拉失败: %v", err)
			}
			tracks = append(tracks, dout.Songs...)
		}
	}
	items := make([]PlaylistItem, 0, len(tracks))
	for _, t := range tracks {
		if len(items) >= importMaxSongs {
			break
		}
		items = append(items, t.toPlaylistItem())
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("歌单里没有可导入的歌曲")
	}
	name := out.Playlist.Name
	if name == "" {
		name = "网易云歌单 " + id
	}
	return &importedPlaylist{Name: name, Items: items}, nil
}

type neteaseTrack struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Duration int    `json:"dt"`
	MVID     int64  `json:"mv"`
	Artists  []struct {
		Name string `json:"name"`
	} `json:"ar"`
	Album struct {
		Name   string `json:"name"`
		PicURL string `json:"picUrl"`
	} `json:"al"`
}

func (t neteaseTrack) toPlaylistItem() PlaylistItem {
	artist := ""
	if len(t.Artists) > 0 {
		artist = t.Artists[0].Name
	}
	return PlaylistItem{
		Title: t.Name, Artist: artist, Album: t.Album.Name, Source: "netease",
		Cover: t.Album.PicURL, RefID: strconv.FormatInt(t.ID, 10),
		MVID: mvidStr(t.MVID), Duration: t.Duration / 1000,
	}
}

// fetchQQImport QQ 音乐公开歌单
func fetchQQImport(id string) (*importedPlaylist, error) {
	u := "https://c.y.qq.com/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg?type=1&json=1&utf8=1&onlysong=0&disstid=" +
		url.QueryEscape(id) + "&format=json&g_tk=5381&loginUin=0&hostUin=0&inCharset=utf8&outCharset=utf-8&notice=0&platform=yqq.json&needNewCode=0"
	var out struct {
		Code   int `json:"code"`
		CDList []struct {
			DissName string `json:"dissname"`
			SongList []struct {
				SongMID   string `json:"songmid"`
				SongName  string `json:"songname"`
				Interval  int    `json:"interval"`
				AlbumMID  string `json:"albummid"`
				AlbumName string `json:"albumname"`
				Singer    []struct {
					Name string `json:"name"`
				} `json:"singer"`
			} `json:"songlist"`
		} `json:"cdlist"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://y.qq.com/"}, &out); err != nil {
		return nil, fmt.Errorf("QQ 歌单获取失败: %v", err)
	}
	if len(out.CDList) == 0 || len(out.CDList[0].SongList) == 0 {
		return nil, fmt.Errorf("未获取到歌单（不存在、未公开或 ID 错误）")
	}
	cd := out.CDList[0]
	items := make([]PlaylistItem, 0, len(cd.SongList))
	for _, s := range cd.SongList {
		if len(items) >= importMaxSongs {
			break
		}
		artist := ""
		if len(s.Singer) > 0 {
			artist = s.Singer[0].Name
		}
		cover := ""
		if s.AlbumMID != "" {
			cover = "https://y.gtimg.cn/music/photo_new/T002R300x300M000" + s.AlbumMID + ".jpg"
		}
		items = append(items, PlaylistItem{
			Title: s.SongName, Artist: artist, Album: s.AlbumName, Source: "qq",
			Cover: cover, RefID: s.SongMID, Duration: s.Interval,
		})
	}
	name := cd.DissName
	if name == "" {
		name = "QQ 歌单 " + id
	}
	return &importedPlaylist{Name: name, Items: items}, nil
}

// importPlaylistTx 建歌单 + 批量条目，一个事务
func (s *Store) importPlaylistTx(userID int64, name string, items []PlaylistItem) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO playlists(user_id,name) VALUES(?,?)`, userID, name)
	if err != nil {
		return 0, err
	}
	pid, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	stmt, err := tx.Prepare(`INSERT INTO playlist_items(playlist_id,title,artist,album,source,cover,stream,ref_id,mvid,duration) VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, it := range items {
		if _, err := stmt.Exec(pid, it.Title, it.Artist, it.Album, it.Source, it.Cover, "", it.RefID, it.MVID, it.Duration); err != nil {
			return 0, err
		}
	}
	return pid, tx.Commit()
}

// 可替换的抓取函数（测试注入）
var (
	fetchNeteaseImportFn = fetchNeteaseImport
	fetchQQImportFn      = fetchQQImport
)

func registerImportHandlers(mux *http.ServeMux, app *App) {
	mux.HandleFunc("/api/playlists/import", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "POST only"})
			return
		}
		u := currentUser(r)
		if !app.limiter().allow(fmt.Sprintf("import|%d|%s", u.ID, clientIP(r)), 10, 10*time.Minute) {
			writeJSON(w, 429, map[string]string{"error": "导入过于频繁，请稍后再试"})
			return
		}
		var body struct {
			URL      string `json:"url"`
			Input    string `json:"input"`
			Platform string `json:"platform"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		input := body.URL
		if input == "" {
			input = body.Input
		}
		platform, id, err := parseImportInput(input, body.Platform)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		var pl *importedPlaylist
		if platform == "netease" {
			pl, err = fetchNeteaseImportFn(id)
		} else {
			pl, err = fetchQQImportFn(id)
		}
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		pid, err := app.store.importPlaylistTx(u.ID, pl.Name, pl.Items)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"id": pid, "name": pl.Name, "count": len(pl.Items), "platform": platform})
	}))
}
