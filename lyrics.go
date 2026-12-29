package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 歌词：网易云 / QQ / 酷狗 / 酷我，按平台接口取 LRC
func registerLyricsHandlers(mux *http.ServeMux, app *App) {
	mux.HandleFunc("/api/lyrics", app.publicLimited("lyrics", 120, time.Minute, func(w http.ResponseWriter, r *http.Request) {
		source := r.URL.Query().Get("source")
		id := r.URL.Query().Get("id")
		name := r.URL.Query().Get("name")
		singer := r.URL.Query().Get("singer")
		var lrc string
		var err error
		switch source {
		case "netease":
			lrc, err = neteaseLyrics(id)
		case "qq":
			lrc, err = qqLyrics(id)
		case "kugou":
			lrc, err = kugouLyrics(id, name, singer)
		case "kuwo":
			lrc, err = kuwoLyrics(id)
		default:
			// 本地/OpenList/咪咕：按歌名去网易云搜一首取词
			if name != "" {
				lrc, err = neteaseLyricsBySearch(name, singer)
			} else {
				err = fmt.Errorf("暂无歌词")
			}
		}
		if err != nil || strings.TrimSpace(lrc) == "" {
			writeJSON(w, 200, map[string]string{"lrc": ""})
			return
		}
		writeJSON(w, 200, map[string]string{"lrc": lrc})
	}))
}

func neteaseLyrics(id string) (string, error) {
	u := "https://music.163.com/api/song/lyric?id=" + url.QueryEscape(id) + "&lv=1&kv=1&tv=-1"
	var out struct {
		LRC struct {
			Lyric string `json:"lyric"`
		} `json:"lrc"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://music.163.com/"}, &out); err != nil {
		return "", err
	}
	return out.LRC.Lyric, nil
}

func neteaseLyricsBySearch(name, singer string) (string, error) {
	kw := name
	if singer != "" && singer != "未知歌手" {
		kw += " " + singer
	}
	res, err := searchNetease(kw)
	if err != nil || len(res) == 0 {
		return "", fmt.Errorf("未找到歌词")
	}
	return neteaseLyrics(res[0].ID)
}

func qqLyrics(mid string) (string, error) {
	u := "https://c.y.qq.com/lyric/fcgi-bin/fcg_query_lyric_new.fcg?songmid=" + url.QueryEscape(mid) + "&format=json&nobase64=0"
	var out struct {
		Lyric string `json:"lyric"`
	}
	h := map[string]string{"Referer": "https://y.qq.com/"}
	if err := httpGetJSON(u, h, &out); err != nil {
		return "", err
	}
	if out.Lyric == "" {
		return "", fmt.Errorf("未找到歌词")
	}
	if dec, err := base64.StdEncoding.DecodeString(out.Lyric); err == nil {
		return string(dec), nil
	}
	return out.Lyric, nil
}

func kugouLyrics(hash, name, singer string) (string, error) {
	// 先按 hash 搜歌词候选，再取内容
	u := "https://lyrics.kugou.com/search?ver=1&man=yes&client=pc&hash=" + url.QueryEscape(hash)
	var cand struct {
		Candidates []struct {
			ID        string `json:"id"`
			AccessKey string `json:"accesskey"`
		} `json:"candidates"`
	}
	if err := httpGetJSON(u, nil, &cand); err != nil {
		return "", err
	}
	if len(cand.Candidates) == 0 {
		return "", fmt.Errorf("未找到歌词")
	}
	c := cand.Candidates[0]
	u2 := "https://lyrics.kugou.com/download?ver=1&client=pc&id=" + url.QueryEscape(c.ID) + "&accesskey=" + url.QueryEscape(c.AccessKey) + "&fmt=lrc&charset=utf8"
	var out struct {
		Content string `json:"content"`
	}
	if err := httpGetJSON(u2, nil, &out); err != nil {
		return "", err
	}
	if dec, err := base64.StdEncoding.DecodeString(out.Content); err == nil {
		return string(dec), nil
	}
	return out.Content, nil
}

func kuwoLyrics(id string) (string, error) {
	u := "https://m.kuwo.cn/newh5/singles/songinfoandlrc?musicId=" + url.QueryEscape(id)
	var out struct {
		Data struct {
			LRCLIST []struct {
				LineLyric string `json:"lineLyric"`
				Time      string `json:"time"`
			} `json:"lrclist"`
		} `json:"data"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://m.kuwo.cn/"}, &out); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, l := range out.Data.LRCLIST {
		sec := 0.0
		fmt.Sscanf(l.Time, "%f", &sec)
		m := int(sec) / 60
		s := sec - float64(m*60)
		fmt.Fprintf(&b, "[%02d:%05.2f]%s\n", m, s, l.LineLyric)
	}
	return b.String(), nil
}
