package main

import (
	"net/http"
	"strconv"
)

// 发现页：网易云排行榜（热歌/新歌/飙升）+ 推荐歌单
func registerDiscoverHandlers(mux *http.ServeMux) {
	mux.HandleFunc("/api/discover", func(w http.ResponseWriter, r *http.Request) {
		chart := r.URL.Query().Get("chart")
		id := map[string]string{
			"hot":    "3778678",  // 热歌榜
			"new":    "3779629",  // 新歌榜
			"rising": "19723756", // 飙升榜
		}[chart]
		if id == "" {
			id = "3778678"
		}
		songs, err := neteasePlaylist(id)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"results": songs})
	})
	mux.HandleFunc("/api/discover/playlists", func(w http.ResponseWriter, r *http.Request) {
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
	})
	mux.HandleFunc("/api/discover/playlist", func(w http.ResponseWriter, r *http.Request) {
		songs, err := neteasePlaylist(r.URL.Query().Get("id"))
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"results": songs})
	})
}

func neteasePlaylist(id string) ([]SearchResult, error) {
	u := "https://music.163.com/api/v6/playlist/detail?id=" + id + "&n=100"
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
			Cover: s.Album.PicURL, MVID: mvidStr(s.MVID),
		})
	}
	return res, nil
}
