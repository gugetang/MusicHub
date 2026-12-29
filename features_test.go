package main

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseImportInput(t *testing.T) {
	cases := []struct {
		input, hint, platform, id string
		wantErr                   bool
	}{
		{"https://music.163.com/playlist?id=123456", "auto", "netease", "123456", false},
		{"https://music.163.com/#/playlist?id=789", "auto", "netease", "789", false},
		{"分享歌单 https://music.163.com/playlist?id=42 快来听", "auto", "netease", "42", false},
		{"https://y.qq.com/n/ryqq/playlist/98765", "auto", "qq", "98765", false},
		{"https://i.y.qq.com/n2/m/share/details/taoge.html?disstid=555", "auto", "qq", "555", false},
		{"123456", "netease", "netease", "123456", false},
		{"123456", "qq", "qq", "123456", false},
		{"123456", "auto", "", "", true},
		{"", "auto", "", "", true},
		{"https://example.com/playlist?id=1", "auto", "", "", true},
		{"https://music.163.com/song?id=1", "auto", "", "", true},
		{"not a link", "auto", "", "", true},
	}
	for _, c := range cases {
		platform, id, err := parseImportInput(c.input, c.hint)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseImportInput(%q,%q) 应报错, got %s/%s", c.input, c.hint, platform, id)
			}
			continue
		}
		if err != nil || platform != c.platform || id != c.id {
			t.Errorf("parseImportInput(%q,%q)=%s/%s err=%v want %s/%s", c.input, c.hint, platform, id, err, c.platform, c.id)
		}
	}
}

func TestImportPlaylistHandler(t *testing.T) {
	app := testApp(t)
	handler := securityHeaders(newMux(app))
	_, cookie := registerViaHTTP(t, handler, "imp@example.com", "imppass12345")

	oldN, oldQ := fetchNeteaseImportFn, fetchQQImportFn
	defer func() { fetchNeteaseImportFn, fetchQQImportFn = oldN, oldQ }()
	fetchNeteaseImportFn = func(id string) (*importedPlaylist, error) {
		return &importedPlaylist{Name: "导入的歌单", Items: []PlaylistItem{
			{Title: "歌一", Artist: "歌手", Source: "netease", RefID: "1"},
			{Title: "歌二", Artist: "歌手", Source: "netease", RefID: "2"},
		}}, nil
	}
	// 未登录拒绝
	rec := authReq(t, handler, http.MethodPost, "/api/playlists/import", `{"input":"https://music.163.com/playlist?id=9"}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("游客导入应 401, got %d", rec.Code)
	}
	// 坏链接明确报错
	rec = authReq(t, handler, http.MethodPost, "/api/playlists/import", `{"input":"https://example.com/x"}`, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("坏链接应 400, got %d %s", rec.Code, rec.Body.String())
	}
	rec = authReq(t, handler, http.MethodPost, "/api/playlists/import", `{"input":"https://music.163.com/playlist?id=9","platform":"auto"}`, cookie)
	if rec.Code != 200 {
		t.Fatalf("导入失败 %d %s", rec.Code, rec.Body.String())
	}
	d := decodeMap(t, rec)
	if d["name"] != "导入的歌单" || d["count"].(float64) != 2 {
		t.Fatalf("导入结果异常 %v", d)
	}
	// 歌单真实落库
	rec = authReq(t, handler, http.MethodGet, "/api/playlists", "", cookie)
	if !strings.Contains(rec.Body.String(), "导入的歌单") {
		t.Fatalf("导入歌单未落库: %s", rec.Body.String())
	}
}

func TestShareBoundaries(t *testing.T) {
	app := testApp(t)
	handler := securityHeaders(newMux(app))
	_, alice := registerViaHTTP(t, handler, "share-a@example.com", "sharepass123")
	_, bob := registerViaHTTP(t, handler, "share-b@example.com", "sharepass123")

	// Alice 建歌单
	rec := authReq(t, handler, http.MethodPost, "/api/playlists", `{"name":"分享歌单"}`, alice)
	pid := int64(decodeMap(t, rec)["id"].(float64))
	rec = authReq(t, handler, http.MethodPost, "/api/playlists/"+itoa(pid)+"/items",
		`{"title":"本地歌","artist":"歌手","source":"local","ref_id":"999999"}`, alice)
	if rec.Code != 200 {
		t.Fatalf("加歌失败 %d %s", rec.Code, rec.Body.String())
	}
	// Bob 不能分享 Alice 的歌单
	rec = authReq(t, handler, http.MethodPost, "/api/shares",
		`{"kind":"playlist","playlist_id":`+itoa(pid)+`}`, bob)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("分享他人歌单应 404, got %d", rec.Code)
	}
	// Alice 分享
	rec = authReq(t, handler, http.MethodPost, "/api/shares",
		`{"kind":"playlist","playlist_id":`+itoa(pid)+`,"expires_days":7}`, alice)
	if rec.Code != 200 {
		t.Fatalf("创建分享失败 %d %s", rec.Code, rec.Body.String())
	}
	d := decodeMap(t, rec)
	token := d["token"].(string)
	shareID := int64(d["id"].(float64))
	if len(token) < 20 {
		t.Fatalf("token 太短")
	}
	// DB 只存哈希
	var stored string
	if err := app.store.db.QueryRow(`SELECT token_hash FROM shares WHERE id=?`, shareID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == token || stored != shareTokenHash(token) {
		t.Fatalf("DB 应只存 token 哈希")
	}
	// 游客可读分享内容，不暴露 stream
	rec = authReq(t, handler, http.MethodGet, "/api/share/"+token, "", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "本地歌") {
		t.Fatalf("游客读分享失败 %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "/api/stream/local/") {
		t.Fatalf("分享内容不应暴露内部 stream 地址")
	}
	// 越界 index 404，坏 token 404
	rec = authReq(t, handler, http.MethodGet, "/api/share/"+token+"/stream?index=5", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("越界 stream 应 404, got %d", rec.Code)
	}
	rec = authReq(t, handler, http.MethodGet, "/api/share/notarealtoken123456789", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("坏 token 应 404, got %d", rec.Code)
	}
	// Bob 不能撤销 Alice 的分享
	rec = authReq(t, handler, http.MethodDelete, "/api/shares/"+itoa(shareID), "", bob)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("撤销他人分享应 404, got %d", rec.Code)
	}
	// Alice 撤销后游客失效
	rec = authReq(t, handler, http.MethodDelete, "/api/shares/"+itoa(shareID), "", alice)
	if rec.Code != 200 {
		t.Fatalf("撤销失败 %d", rec.Code)
	}
	rec = authReq(t, handler, http.MethodGet, "/api/share/"+token, "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("撤销后应 404, got %d", rec.Code)
	}
	// 过期分享失效
	rec = authReq(t, handler, http.MethodPost, "/api/shares",
		`{"kind":"song","song":{"title":"单曲","artist":"歌手","source":"netease","ref_id":"1"},"expires_days":1}`, alice)
	token2 := decodeMap(t, rec)["token"].(string)
	if _, err := app.store.db.Exec(`UPDATE shares SET expires_at=? WHERE token_hash=?`,
		time.Now().Add(-time.Hour).Unix(), shareTokenHash(token2)); err != nil {
		t.Fatal(err)
	}
	rec = authReq(t, handler, http.MethodGet, "/api/share/"+token2, "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("过期分享应 404, got %d", rec.Code)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func TestQualityMapping(t *testing.T) {
	if normalizeQuality("lossless") != "lossless" || normalizeQuality("STANDARD") != "standard" ||
		normalizeQuality("bogus") != "high" || normalizeQuality("") != "high" {
		t.Fatalf("normalizeQuality 异常")
	}
	if got := qualityChain("lossless"); len(got) != 3 || got[0] != "lossless" || got[2] != "standard" {
		t.Fatalf("无损降档链异常 %v", got)
	}
	if got := qualityChain("standard"); len(got) != 1 || got[0] != "standard" {
		t.Fatalf("标准降档链异常 %v", got)
	}
	if lxQualityType("standard") != "128k" || lxQualityType("high") != "320k" || lxQualityType("lossless") != "flac" {
		t.Fatalf("lxQualityType 映射异常")
	}
}
