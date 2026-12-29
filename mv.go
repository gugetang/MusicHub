package main

import (
	"fmt"
	"net/http"
	"net/url"
)

// MV 播放地址：网易云 mv/url，QQ 需 vid（搜索结果带 mv 字段时）
func registerMVHandlers(mux *http.ServeMux, app *App) {
	mux.HandleFunc("/api/mv", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		source := r.URL.Query().Get("source")
		mvid := r.URL.Query().Get("mvid")
		if mvid == "" {
			writeJSON(w, 400, map[string]string{"error": "缺少 mvid"})
			return
		}
		var u string
		var err error
		switch source {
		case "netease":
			u, err = neteaseMVURL(mvid)
		default:
			err = fmt.Errorf("该平台暂不支持 MV")
		}
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"url": u})
	}))
}

func neteaseMVURL(mvid string) (string, error) {
	u := "https://music.163.com/api/mv/detail?id=" + url.QueryEscape(mvid) + "&type=mp4"
	var out struct {
		Data struct {
			Brs map[string]string `json:"brs"`
		} `json:"data"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://music.163.com/"}, &out); err != nil {
		return "", err
	}
	best := ""
	for _, br := range []string{"1080", "720", "480", "240"} {
		if v := out.Data.Brs[br]; v != "" {
			best = v
			break
		}
	}
	if best == "" {
		return "", fmt.Errorf("未找到 MV 地址")
	}
	if _, err := validateOutboundURL(best); err != nil {
		return "", fmt.Errorf("MV 地址无效")
	}
	return best, nil
}
