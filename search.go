package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type SearchResult struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Duration int    `json:"dt"`
	Cover    string `json:"cover"`
	Image    string `json:"image,omitempty"`
	Type     string `json:"type,omitempty"`
	MVID     string `json:"mvid,omitempty"`
}

// 固定官方 API（搜索/歌词/MV/发现）host 写死在代码里；仍走安全拨号，
// 官方域名是公网不受影响，但 DNS 被劫持/重定向到内网时会被挡住。
var searchHTTP = safeHTTPClient(8 * time.Second)

func httpGetJSON(urlStr string, headers map[string]string, out any) error {
	req, err := http.NewRequest(http.MethodGet, urlStr, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120 Safari/537.36")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := searchHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// 聚合搜索：五平台并发，失败跳过，按歌名+歌手去重（保留先到平台顺序 netease>qq>kugou>kuwo>migu）
func aggregateSearch(keyword string) []SearchResult {
	type job struct {
		name string
		fn   func(string) ([]SearchResult, error)
	}
	jobs := []job{
		{"netease", searchNetease},
		{"qq", searchQQ},
		{"kugou", searchKugou},
		{"kuwo", searchKuwo},
		{"migu", searchMigu},
	}
	results := make([][]SearchResult, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, j job) {
			defer wg.Done()
			if r, err := j.fn(keyword); err == nil {
				results[i] = r
			}
		}(i, j)
	}
	wg.Wait()
	var all []SearchResult
	for _, r := range results {
		all = append(all, r...)
	}
	out := dedupeResults(all)
	for i := range out {
		out[i].Type = "song"
		if out[i].Image == "" {
			out[i].Image = out[i].Cover
		}
	}
	return out
}

// aggregateMVSearch MV 搜索（与歌曲搜索分开）：网易云 MV 接口，封面图供前端画面展示。
func aggregateMVSearch(keyword string) []SearchResult {
	results, err := searchNeteaseMV(keyword)
	if err != nil || results == nil {
		return []SearchResult{}
	}
	return dedupeResults(results)
}

func searchNeteaseMV(kw string) ([]SearchResult, error) {
	u := "https://music.163.com/api/cloudsearch/pc?s=" + url.QueryEscape(kw) + "&type=1004&offset=0&limit=30"
	var out struct {
		Result struct {
			MVs []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Duration   int    `json:"duration"`
				ArtistName string `json:"artistName"`
				Cover      string `json:"cover"`
				Artists    []struct {
					Name string `json:"name"`
				} `json:"artists"`
			} `json:"mvs"`
		} `json:"result"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://music.163.com/"}, &out); err != nil {
		return nil, err
	}
	res := []SearchResult{}
	for _, mv := range out.Result.MVs {
		artist := mv.ArtistName
		if artist == "" && len(mv.Artists) > 0 {
			artist = mv.Artists[0].Name
		}
		id := strconv.FormatInt(mv.ID, 10)
		res = append(res, SearchResult{
			ID: id, Source: "netease", Title: mv.Name, Artist: artist,
			Duration: mv.Duration / 1000, Cover: mv.Cover, Image: mv.Cover,
			Type: "mv", MVID: id,
		})
	}
	return res, nil
}

func dedupeResults(in []SearchResult) []SearchResult {
	seen := map[string]bool{}
	out := []SearchResult{}
	for _, r := range in {
		key := normalizeKey(r.Title) + "|" + normalizeKey(r.Artist)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}

func normalizeKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "（", "(")
	s = strings.ReplaceAll(s, "）", ")")
	return s
}

func searchNetease(kw string) ([]SearchResult, error) {
	u := "https://music.163.com/api/cloudsearch/pc?s=" + url.QueryEscape(kw) + "&type=1&offset=0&limit=30"
	var out struct {
		Result struct {
			Songs []struct {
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
			} `json:"songs"`
		} `json:"result"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://music.163.com/"}, &out); err != nil {
		return nil, err
	}
	var res []SearchResult
	for _, s := range out.Result.Songs {
		artist := ""
		if len(s.Artists) > 0 {
			artist = s.Artists[0].Name
		}
		res = append(res, SearchResult{
			ID: strconv.FormatInt(s.ID, 10), Source: "netease", Title: s.Name,
			Artist: artist, Album: s.Album.Name, Duration: s.Duration / 1000, Cover: s.Album.PicURL,
			MVID: mvidStr(s.MVID),
		})
	}
	return res, nil
}

func searchQQ(kw string) ([]SearchResult, error) {
	u := "https://c.y.qq.com/soso/fcgi-bin/client_search_cp?format=json&p=1&n=30&w=" + url.QueryEscape(kw)
	var out struct {
		Data struct {
			Song struct {
				List []struct {
					SongMID   string `json:"songmid"`
					SongName  string `json:"songname"`
					Interval  int    `json:"interval"`
					AlbumMID  string `json:"albummid"`
					AlbumName string `json:"albumname"`
					Singer    []struct {
						Name string `json:"name"`
					} `json:"singer"`
				} `json:"list"`
			} `json:"song"`
		} `json:"data"`
	}
	if err := httpGetJSON(u, map[string]string{"Referer": "https://y.qq.com/"}, &out); err != nil {
		return nil, err
	}
	var res []SearchResult
	for _, s := range out.Data.Song.List {
		artist := ""
		if len(s.Singer) > 0 {
			artist = s.Singer[0].Name
		}
		cover := ""
		if s.AlbumMID != "" {
			cover = "https://y.gtimg.cn/music/photo_new/T002R300x300M000" + s.AlbumMID + ".jpg"
		}
		res = append(res, SearchResult{
			ID: s.SongMID, Source: "qq", Title: s.SongName, Artist: artist,
			Album: s.AlbumName, Duration: s.Interval, Cover: cover,
		})
	}
	return res, nil
}

func searchKugou(kw string) ([]SearchResult, error) {
	u := "http://mobilecdn.kugou.com/api/v3/search/song?format=json&keyword=" + url.QueryEscape(kw) + "&page=1&pagesize=30"
	var out struct {
		Data struct {
			Info []struct {
				Hash       string `json:"hash"`
				SongName   string `json:"songname"`
				SingerName string `json:"singername"`
				AlbumName  string `json:"album_name"`
				Duration   int    `json:"duration"`
				ImgURL     string `json:"imgurl"`
			} `json:"info"`
		} `json:"data"`
	}
	if err := httpGetJSON(u, nil, &out); err != nil {
		return nil, err
	}
	var res []SearchResult
	for _, s := range out.Data.Info {
		cover := strings.ReplaceAll(s.ImgURL, "{size}", "240")
		res = append(res, SearchResult{
			ID: s.Hash, Source: "kugou", Title: stripHTML(s.SongName), Artist: stripHTML(s.SingerName),
			Album: s.AlbumName, Duration: s.Duration, Cover: cover,
		})
	}
	return res, nil
}

func searchKuwo(kw string) ([]SearchResult, error) {
	u := "https://search.kuwo.cn/r.s?all=" + url.QueryEscape(kw) + "&ft=music&itemset=web_2013&client=kt&pn=0&rn=30&rformat=json&encoding=utf8"
	var out struct {
		AbsList []struct {
			MusicRID string `json:"MUSICRID"`
			SongName string `json:"SONGNAME"`
			Artist   string `json:"ARTIST"`
			Album    string `json:"ALBUM"`
			Duration string `json:"DURATION"`
			Pic      string `json:"web_albumpic_short"`
		} `json:"abslist"`
	}
	// 酷我返回单引号伪 JSON，需替换后解析
	resp, err := searchHTTP.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	data = bytes.ReplaceAll(data, []byte("'"), []byte(`"`))
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	var res []SearchResult
	for _, s := range out.AbsList {
		dur, _ := strconv.Atoi(s.Duration)
		cover := ""
		if s.Pic != "" {
			cover = "https://img1.kuwo.cn/star/albumcover/" + s.Pic
		}
		res = append(res, SearchResult{
			ID: strings.TrimPrefix(s.MusicRID, "MUSIC_"), Source: "kuwo", Title: s.SongName,
			Artist: s.Artist, Album: s.Album, Duration: dur, Cover: cover,
		})
	}
	return res, nil
}

func searchMigu(kw string) ([]SearchResult, error) {
	u := "https://pd.musicapp.migu.cn/MIGUM2.0/v1.0/content/search_all.do?text=" + url.QueryEscape(kw) + "&pageNo=1&pageSize=30&searchSwitch=%7B%22song%22%3A1%7D"
	var out struct {
		SongResultData struct {
			Result []struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Singers []struct {
					Name string `json:"name"`
				} `json:"singers"`
				Albums []struct {
					Name string `json:"name"`
				} `json:"albums"`
				ImgItems []struct {
					Img string `json:"img"`
				} `json:"imgItems"`
			} `json:"result"`
		} `json:"songResultData"`
	}
	headers := map[string]string{"channel": "0146951", "Referer": "https://music.migu.cn/"}
	if err := httpGetJSON(u, headers, &out); err != nil {
		return nil, err
	}
	var res []SearchResult
	for _, s := range out.SongResultData.Result {
		artist, album, cover := "", "", ""
		if len(s.Singers) > 0 {
			artist = s.Singers[0].Name
		}
		if len(s.Albums) > 0 {
			album = s.Albums[0].Name
		}
		if len(s.ImgItems) > 0 {
			cover = s.ImgItems[0].Img
		}
		res = append(res, SearchResult{
			ID: s.ID, Source: "migu", Title: s.Name, Artist: artist, Album: album, Cover: cover,
		})
	}
	return res, nil
}

func stripHTML(s string) string {
	var b strings.Builder
	inTag := false
	for _, c := range s {
		switch {
		case c == '<':
			inTag = true
		case c == '>':
			inTag = false
		case !inTag:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// resolvePlayURL 用用户配置的解析接口模板解析播放链接
// 模板含 {source} {id} 占位；接口应返回 JSON {url:"..."} 或纯文本 URL
func resolvePlayURL(template, source, id string) (string, error) {
	return resolvePlayURLQuality(template, source, id, "")
}

func resolvePlayURLQuality(template, source, id, quality string) (string, error) {
	if template == "" {
		return "", fmt.Errorf("未配置解析源，请在设置里填写解析接口 URL 模板")
	}
	u := strings.ReplaceAll(template, "{source}", url.PathEscape(source))
	u = strings.ReplaceAll(u, "{id}", url.PathEscape(id))
	u = strings.ReplaceAll(u, "{quality}", url.PathEscape(normalizeQuality(quality)))
	// 模板是用户配置的任意 URL：走安全 client，模板本身与返回的播放 URL 都校验
	if _, err := validateOutboundURL(u); err != nil {
		return "", fmt.Errorf("解析接口 URL 无效: %v", err)
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "MusicHub/1.0")
	resp, err := safeHTTPClient(10 * time.Second).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("解析源 HTTP %d", resp.StatusCode)
	}
	data, err := readAllLimited(resp.Body, 1<<20)
	if err != nil {
		return "", err
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &out); err == nil && out.URL != "" {
		if _, err := validateOutboundURL(out.URL); err != nil {
			return "", fmt.Errorf("解析源返回的播放链接无效: %v", err)
		}
		return out.URL, nil
	}
	text := strings.TrimSpace(string(data))
	if _, err := validateOutboundURL(text); err == nil {
		return text, nil
	}
	return "", fmt.Errorf("解析源未返回播放链接")
}

func mvidStr(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}
