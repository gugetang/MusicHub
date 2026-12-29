package main

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 发现页：网易云排行榜（热歌/新歌/飙升）+ 推荐歌单 + 两级分类（酷狗式排版数据）
type discoverCategory struct {
	Name     string             `json:"name"`
	Children []discoverCategory `json:"children,omitempty"`
}

var discoverCategories = []discoverCategory{
	{Name: "语种", Children: []discoverCategory{{Name: "华语"}, {Name: "粤语"}, {Name: "欧美"}, {Name: "日韩"}, {Name: "国语"}, {Name: "英文"}, {Name: "日语"}, {Name: "韩语"}}},
	{Name: "风格", Children: []discoverCategory{{Name: "流行"}, {Name: "摇滚"}, {Name: "民谣"}, {Name: "电子"}, {Name: "说唱"}, {Name: "爵士"}, {Name: "古风"}, {Name: "轻音乐"}}},
	{Name: "场景", Children: []discoverCategory{{Name: "清晨"}, {Name: "夜晚"}, {Name: "运动"}, {Name: "学习"}, {Name: "驾车"}, {Name: "放松"}, {Name: "工作"}, {Name: "睡前"}}},
	{Name: "情感", Children: []discoverCategory{{Name: "快乐"}, {Name: "伤感"}, {Name: "治愈"}, {Name: "思念"}, {Name: "孤独"}, {Name: "情歌"}, {Name: "励志"}}},
	{Name: "主题", Children: []discoverCategory{{Name: "经典老歌"}, {Name: "影视原声"}, {Name: "儿歌"}, {Name: "戏曲"}, {Name: "DJ舞曲"}, {Name: "广场舞"}, {Name: "80年代"}, {Name: "90年代"}, {Name: "00年代"}}},
}

var discoverChartIDs = map[string]string{
	"hot": "3778678", "热歌榜": "3778678",
	"new": "3779629", "新歌榜": "3779629",
	"rising": "19723756", "飙升榜": "19723756",
	"原创榜": "2884035",
}

func registerDiscoverHandlers(mux *http.ServeMux, app *App) {
	mux.HandleFunc("/api/discover/categories", app.publicLimited("discover", 120, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"categories": discoverCategories})
	}))
	mux.HandleFunc("/api/discover/category", app.publicLimited("discover", 120, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if name == "" {
			writeJSON(w, 400, map[string]string{"error": "缺少分类名"})
			return
		}
		var songs []SearchResult
		var err error
		if id := discoverChartIDs[name]; id != "" {
			songs, err = neteasePlaylist(id)
		} else {
			// 非榜单分类按关键词取歌；未知分类名也按关键词处理，前端可自由扩展
			songs, err = searchNetease(name + " 歌曲")
			if err == nil && len(songs) == 0 {
				songs, err = searchNetease(name)
			}
			for i := range songs {
				songs[i].Type = "song"
				if songs[i].Image == "" {
					songs[i].Image = songs[i].Cover
				}
			}
		}
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		if songs == nil {
			songs = []SearchResult{}
		}
		writeJSON(w, 200, map[string]any{"name": name, "results": songs})
	}))
	mux.HandleFunc("/api/discover", app.publicLimited("discover", 120, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		chart := r.URL.Query().Get("chart")
		id := discoverChartIDs[chart]
		if id == "" {
			id = "3778678"
		}
		songs, err := neteasePlaylist(id)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"results": songs})
	}))
	mux.HandleFunc("/api/discover/playlists", app.publicLimited("discover", 120, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		u := "https://music.163.com/api/personalized/playlist?limit=12"
		var out struct {
			Result []struct {
				ID      int64  `json:"id"`
				Name    string `json:"name"`
				PicURL  string `json:"picUrl"`
				PlayCnt int64  `json:"playCount"`
			} `json:"result"`
		}
		if err := httpGetJSON(u, map[string]string{"Referer": "https://music.163.com/"}, &out); err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		type pl struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Cover   string `json:"cover"`
			PlayCnt int64  `json:"play_count"`
		}
		list := []pl{}
		for _, p := range out.Result {
			list = append(list, pl{ID: strconv.FormatInt(p.ID, 10), Name: p.Name, Cover: p.PicURL, PlayCnt: p.PlayCnt})
		}
		writeJSON(w, 200, map[string]any{"playlists": list})
	}))
	mux.HandleFunc("/api/discover/playlist", app.publicLimited("discover", 120, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		songs, err := neteasePlaylist(r.URL.Query().Get("id"))
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"results": songs})
	}))
}

func neteasePlaylist(id string) ([]SearchResult, error) {
	u := "https://music.163.com/api/v6/playlist/detail?id=" + url.QueryEscape(id) + "&n=100"
	var out struct {
		Playlist struct {
			Tracks []struct {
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
			} `json:"tracks"`
		} `json:"playlist"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://music.163.com/"}, &out); err != nil {
		return nil, err
	}
	res := []SearchResult{}
	for _, s := range out.Playlist.Tracks {
		artist := ""
		if len(s.Artists) > 0 {
			artist = s.Artists[0].Name
		}
		res = append(res, SearchResult{
			ID: strconv.FormatInt(s.ID, 10), Source: "netease", Title: s.Name,
			Artist: artist, Album: s.Album.Name, Duration: s.Duration / 1000,
			Cover: s.Album.PicURL, Image: s.Album.PicURL, Type: "song", MVID: mvidStr(s.MVID),
		})
	}
	return res, nil
}
