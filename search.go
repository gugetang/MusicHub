package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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

// 聚合搜索：五平台并发，失败跳过；结果按平台轮流交错混排（各源都看得见，
// 不再网易云整段排最前），交错过程中按歌名+歌手去重（先出现者保留）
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
	out := dedupeResults(interleaveResults(results))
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

// interleaveResults 各平台结果轮流取一条交错合并，平台内顺序不变
func interleaveResults(lists [][]SearchResult) []SearchResult {
	max := 0
	for _, l := range lists {
		if len(l) > max {
			max = len(l)
		}
	}
	out := []SearchResult{}
	for i := 0; i < max; i++ {
		for _, l := range lists {
			if i < len(l) {
				out = append(out, l[i])
			}
		}
	}
	return out
}

func dedupeResults(in []SearchResult) []SearchResult {
	seen := map[string]bool{}
	out := []SearchResult{}
	for _, r := range in {
		// 只在同一源内去重：跨源同名歌保留，源切换时每源条数才真实
		key := r.Source + "|" + normalizeKey(r.Title) + "|" + normalizeKey(r.Artist)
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

// searchQQ QQ 音乐搜索：旧 client_search_cp 已回 500 空体；musicu 无签名
// 间歇触发风控 code=2001 回空列表。改带 zzcSign 签名的 musics.fcg
// （comm ct=19/cv=1859/platform=h5，ct=24 回空；不能带浏览器 UA），
// u 主机失败/为空再试 u6，最后无签名 musicu 兜底（2026-12-30 实测）。
func searchQQ(kw string) ([]SearchResult, error) {
	payload, _ := json.Marshal(map[string]any{
		"comm": map[string]any{"ct": 19, "cv": 1859, "uin": 0, "format": "json", "platform": "h5"},
		"req_1": map[string]any{
			"method": "DoSearchForQQMusicDesktop",
			"module": "music.search.SearchCgiService",
			"param":  map[string]any{"num_per_page": 30, "page_num": 1, "query": kw, "search_type": 0, "grp": 1},
		},
	})
	urls := []string{
		"https://u.y.qq.com/cgi-bin/musics.fcg?sign=" + zzcSign(string(payload)),
		"https://u6.y.qq.com/cgi-bin/musics.fcg?sign=" + zzcSign(string(payload)),
		"https://u.y.qq.com/cgi-bin/musicu.fcg",
	}
	var lastErr error
	for _, u := range urls {
		res, err := qqSearchOnce(u, payload)
		if err == nil && len(res) > 0 {
			return res, nil
		}
		if err != nil {
			lastErr = err
		}
	}
	return nil, lastErr
}

func qqSearchOnce(u string, payload []byte) ([]SearchResult, error) {
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Referer", "https://y.qq.com/")
	req.Header.Set("Content-Type", "application/json")
	resp, err := searchHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseQQSearch(data)
}

// zzcSign QQ 网关签名：SHA1 大写 hex 按固定索引抽字符 + 异或段 Base64 去符号
func zzcSign(text string) string {
	h := sha1.Sum([]byte(text))
	hexStr := strings.ToUpper(hex.EncodeToString(h[:]))
	part1, part2 := "", ""
	for _, i := range []int{23, 14, 6, 36, 16, 40, 7, 19} {
		if i < len(hexStr) {
			part1 += string(hexStr[i])
		}
	}
	for _, i := range []int{16, 1, 32, 12, 19, 27, 8, 5} {
		if i < len(hexStr) {
			part2 += string(hexStr[i])
		}
	}
	scramble := []byte{89, 39, 179, 150, 218, 82, 58, 252, 177, 52, 186, 123, 120, 64, 242, 133, 143, 161, 121, 179}
	part3 := make([]byte, len(scramble))
	for i, v := range scramble {
		n, _ := strconv.ParseInt(hexStr[i*2:i*2+2], 16, 0)
		part3[i] = v ^ byte(n)
	}
	b64 := base64.StdEncoding.EncodeToString(part3)
	b64 = strings.NewReplacer("/", "", "+", "", "=", "").Replace(b64)
	return strings.ToLower("zzc" + part1 + b64 + part2)
}

func parseQQSearch(data []byte) ([]SearchResult, error) {
	var out struct {
		Req1 struct {
			Data struct {
				Body struct {
					Song struct {
						List []struct {
							MID      string `json:"mid"`
							Name     string `json:"name"`
							Interval int    `json:"interval"`
							Singer   []struct {
								Name string `json:"name"`
							} `json:"singer"`
							Album struct {
								MID  string `json:"mid"`
								Name string `json:"name"`
							} `json:"album"`
							MV struct {
								VID string `json:"vid"`
							} `json:"mv"`
						} `json:"list"`
					} `json:"song"`
				} `json:"body"`
			} `json:"data"`
		} `json:"req_1"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	var res []SearchResult
	for _, s := range out.Req1.Data.Body.Song.List {
		if s.MID == "" {
			continue
		}
		names := make([]string, 0, len(s.Singer))
		for _, sg := range s.Singer {
			names = append(names, sg.Name)
		}
		cover := ""
		if s.Album.MID != "" {
			cover = "https://y.gtimg.cn/music/photo_new/T002R300x300M000" + s.Album.MID + ".jpg"
		}
		res = append(res, SearchResult{
			ID: s.MID, Source: "qq", Title: s.Name, Artist: strings.Join(names, "、"),
			Album: s.Album.Name, Duration: s.Interval, Cover: cover, MVID: s.MV.VID,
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

// searchMigu 咪咕搜索：旧 MIGUM2.0 search_all.do 海外出口只回空 success，
// 改 PC 端 app.u.nf.migu.cn 接口（https TLS 超时、http 可用，2026-12-30 实测）；
// ID 用 copyrightId（LX mg 源 songmid 即 copyrightId）。
func searchMigu(kw string) ([]SearchResult, error) {
	u := "http://app.u.nf.migu.cn/pc/resource/song/item/search/v1.0?text=" + url.QueryEscape(kw) + "&pageNo=1&pageSize=30"
	headers := map[string]string{
		"appid": "h5", "channel": "014X031", "subchannel": "014X031",
		"platform": "H5", "ua": "Android_migu", "version": "6.8.8",
		"Referer": "https://music.migu.cn/",
	}
	var list []struct {
		CopyrightID string `json:"copyrightId"`
		SongName    string `json:"songName"`
		Album       string `json:"album"`
		Duration    int    `json:"duration"`
		Img2        string `json:"img2"`
		Img3        string `json:"img3"`
		SingerList  []struct {
			Name string `json:"name"`
		} `json:"singerList"`
	}
	if err := httpGetJSON(u, headers, &list); err != nil {
		return nil, err
	}
	var res []SearchResult
	for _, s := range list {
		if s.CopyrightID == "" {
			continue
		}
		names := make([]string, 0, len(s.SingerList))
		for _, sg := range s.SingerList {
			names = append(names, sg.Name)
		}
		cover := s.Img3
		if cover == "" {
			cover = s.Img2
		}
		if strings.HasPrefix(cover, "/") {
			cover = "https://d.musicapp.migu.cn" + cover
		}
		res = append(res, SearchResult{
			ID: s.CopyrightID, Source: "migu", Title: s.SongName,
			Artist: strings.Join(names, "、"), Album: s.Album, Duration: s.Duration, Cover: cover,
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

func mvidStr(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}
