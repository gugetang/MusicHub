package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- SSRF ----

func TestIsPublicIP(t *testing.T) {
	blocked := []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.1.1",
		"0.0.0.0", "224.0.0.1", "100.64.0.1", "192.0.2.1", "240.0.0.1", "::1", "::",
		"fe80::1", "fd00::1", "ff02::1", "::ffff:127.0.0.1", "2001:db8::1", "64:ff9b::a00:1"}
	for _, s := range blocked {
		if isPublicIP(netip.MustParseAddr(s)) {
			t.Errorf("%s 应被拒绝", s)
		}
	}
	allowed := []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:4700:4700::1111"}
	for _, s := range allowed {
		if !isPublicIP(netip.MustParseAddr(s)) {
			t.Errorf("%s 应允许", s)
		}
	}
}

func TestValidateOutboundURL(t *testing.T) {
	for _, bad := range []string{"", "ftp://example.com/x", "file:///etc/passwd",
		"http://user:pass@example.com/", "http:///nohost", "javascript:alert(1)"} {
		if _, err := validateOutboundURL(bad); err == nil {
			t.Errorf("%q 应拒绝", bad)
		}
	}
	if _, err := validateOutboundURL("https://example.com/a.mp3"); err != nil {
		t.Errorf("正常 URL 被拒: %v", err)
	}
}

type fakeResolver struct{ ips map[string][]string }

func (f fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	var out []net.IPAddr
	for _, s := range f.ips[host] {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no such host %s", host)
	}
	return out, nil
}

func TestSafeClientBlocksPrivateLiteralAndDNS(t *testing.T) {
	// 私网字面量直接拒绝（不真正拨号）
	if _, err := safeHTTPClient(2 * time.Second).Get("http://127.0.0.1:9/secret"); err == nil ||
		!strings.Contains(err.Error(), "不允许") {
		t.Errorf("loopback 应被拒, err=%v", err)
	}
	// DNS 解析到私网（rebinding 形态）拒绝
	client := newOutboundClient(outboundOptions{
		timeout:  2 * time.Second,
		resolver: fakeResolver{ips: map[string][]string{"evil.example": {"192.168.0.1"}}},
	})
	if _, err := client.Get("http://evil.example/"); err == nil || !strings.Contains(err.Error(), "不允许") {
		t.Errorf("解析到私网应被拒, err=%v", err)
	}
}

func TestSafeClientRedirectToPrivateBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:9/secret", http.StatusFound)
	}))
	defer srv.Close()
	srvAddr := strings.TrimPrefix(srv.URL, "http://")
	// 域名解析为公网 IP，但测试拨号重定向到本地 httptest；重定向到 127.0.0.1
	// 时应在拨号校验阶段被拒，dialTCP 不应被调用到私网地址。
	var mu sync.Mutex
	var dialed []string
	client := newOutboundClient(outboundOptions{
		timeout:  5 * time.Second,
		resolver: fakeResolver{ips: map[string][]string{"public.example": {"93.184.216.34"}}},
		dialTCP: func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, addr)
			mu.Unlock()
			var d net.Dialer
			return d.DialContext(ctx, network, srvAddr)
		},
	})
	_, err := client.Get("http://public.example/start")
	if err == nil || !strings.Contains(err.Error(), "不允许") {
		t.Fatalf("重定向到私网应被拒, err=%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range dialed {
		if strings.HasPrefix(a, "127.") {
			t.Errorf("不应拨号私网地址 %s", a)
		}
	}
}

func TestProxyHandlerRejectsPrivate(t *testing.T) {
	app := testApp(t)
	mux := securityHeaders(newMux(app))
	cookie := adminSessionCookie(t, app)
	for _, u := range []string{"http://127.0.0.1:9528/api/settings", "http://[::1]/", "file:///etc/passwd"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/proxy?url="+u, nil)
		req.AddCookie(cookie)
		mux.ServeHTTP(rec, req)
		if rec.Code == 200 {
			t.Errorf("proxy %s 不应 200", u)
		}
	}
}

func TestReadAllLimited(t *testing.T) {
	if _, err := readAllLimited(strings.NewReader("12345"), 4); err == nil {
		t.Error("超限应报错")
	}
	data, err := readAllLimited(strings.NewReader("1234"), 4)
	if err != nil || string(data) != "1234" {
		t.Errorf("等限应成功: %q %v", data, err)
	}
}

// ---- OpenList root ----

func TestConfineOpenListPath(t *testing.T) {
	cases := []struct {
		root, p, want string
		wantErr       bool
	}{
		{"/", "/anything/../x", "/x", false},
		{"/", "/", "/", false},
		{"/music", "/music", "/music", false},
		{"/music", "/music/a/b.mp3", "/music/a/b.mp3", false},
		{"/music", "/music/../secret", "", true},
		{"/music", "/other", "", true},
		{"/music", "/music2/x", "", true},
		{"/music/", "music/a.mp3", "/music/a.mp3", false},
		{"", "/x", "/x", false},
		{"/music", "", "/music", false},
	}
	for _, c := range cases {
		got, err := confineOpenListPath(c.root, c.p)
		if c.wantErr && err == nil {
			t.Errorf("confine(%q,%q)=%q 应报错", c.root, c.p, got)
		}
		if !c.wantErr && (err != nil || got != c.want) {
			t.Errorf("confine(%q,%q)=%q,%v want %q", c.root, c.p, got, err, c.want)
		}
	}
	// list: 祖先路径映射到 root，其它 root 外拒绝
	if got, err := listPathForRequest("/music/sub", "/"); err != nil || got != "/music/sub" {
		t.Errorf("list / 应映射 root: %q %v", got, err)
	}
	if _, err := listPathForRequest("/music", "/other"); err == nil {
		t.Error("list root 外应拒绝")
	}
}

func TestOpenListUploadConfined(t *testing.T) {
	c := newOpenListClient()
	c.configure("http://127.0.0.1:1", "tok", "/music")
	if err := c.upload("/secret/x.mp3", []byte("x")); err == nil ||
		!strings.Contains(err.Error(), "超出") {
		t.Errorf("upload 到 root 外应先被路径校验拒绝, err=%v", err)
	}
	if _, err := c.rawURL("/music/../../etc/passwd"); err == nil {
		t.Error("stream 路径逃逸应拒绝")
	}
}

// ---- Subsonic ----

func seedSongs(t *testing.T, app *App, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		sg := &Song{Path: fmt.Sprintf("/music/%d.mp3", i), Title: fmt.Sprintf("歌%d", i),
			Artist: fmt.Sprintf("歌手%d", i%3), Album: fmt.Sprintf("专辑%d", i%2), Format: "mp3"}
		if err := app.store.upsertSong(sg, nil, "", 1); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSubsonicAlbumListNegativeOffset(t *testing.T) {
	app := testApp(t)
	seedSongs(t, app, 5)
	sub := &subsonicServer{app: app}
	for _, u := range []string{
		"/rest/getAlbumList2.view?u=admin&p=secret&offset=-100&size=-5&f=json",
		"/rest/getAlbumList2.view?u=admin&p=secret&offset=999999&size=999999&f=json",
		"/rest/getAlbumList2.view?u=admin&p=secret&offset=abc&size=xyz&f=json",
	} {
		rec := httptest.NewRecorder()
		sub.handle(rec, httptest.NewRequest(http.MethodGet, u, nil)) // 不应 panic
		if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
			t.Errorf("%s body=%s", u, rec.Body.String())
		}
	}
}

func TestSubsonicSearch3StarAndPaging(t *testing.T) {
	app := testApp(t)
	seedSongs(t, app, 30)
	sub := &subsonicServer{app: app}
	get := func(u string) map[string]any {
		rec := httptest.NewRecorder()
		sub.handle(rec, httptest.NewRequest(http.MethodGet, u, nil))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v body=%s", u, err, rec.Body.String())
		}
		return out["subsonic-response"].(map[string]any)["searchResult3"].(map[string]any)
	}
	sr := get("/rest/search3.view?u=admin&p=secret&query=*&f=json&songCount=5&songOffset=5")
	if songs, _ := sr["song"].([]any); len(songs) != 5 {
		t.Errorf("query=* songCount=5 应返回 5 首, got %v", sr["song"])
	}
	sr = get("/rest/search3.view?u=admin&p=secret&query=*&f=json&songCount=0&artistCount=2")
	if _, ok := sr["song"]; ok {
		t.Errorf("songCount=0 应无 song, got %v", sr)
	}
	if artists, _ := sr["artist"].([]any); len(artists) != 2 {
		t.Errorf("artistCount=2 应返回 2, got %v", sr["artist"])
	}
	sr = get("/rest/search3.view?u=admin&p=secret&query=*&f=json&songOffset=-10&songCount=99999")
	if songs, _ := sr["song"].([]any); len(songs) != 30 {
		t.Errorf("负 offset/超大 count 钳制后应返回全部 30, got %d", len(songs))
	}
}

// ---- 设置 ----

func postSettings(t *testing.T, app *App, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := securityHeaders(newMux(app))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(adminSessionCookie(t, app))
	mux.ServeHTTP(rec, req)
	return rec
}

func TestSettingsClearNotResurrectedByEnv(t *testing.T) {
	t.Setenv("LX_SOURCE_URL", "https://env.example/script.js")
	t.Setenv("OPENLIST_TOKEN", "envtoken")
	t.Setenv("SUBSONIC_PASSWORD", "envsub")
	app := testApp(t)
	// 未设置时 env 生效
	if got := app.store.getSetting("lx_source_url", envOr("LX_SOURCE_URL", "")); got == "" {
		t.Fatal("未设置时 env 应生效")
	}
	// 明确清空后 env 不复活
	if rec := postSettings(t, app, `{"lx_source_url":"","clear_openlist_token":true,"clear_subsonic_password":true}`); rec.Code != 200 {
		t.Fatalf("settings POST %d %s", rec.Code, rec.Body.String())
	}
	if got := app.store.getSetting("lx_source_url", envOr("LX_SOURCE_URL", "")); got != "" {
		t.Errorf("清空后 lx_source_url 被 env 复活: %q", got)
	}
	if got := app.store.getSetting("openlist_token", envOr("OPENLIST_TOKEN", "")); got != "" {
		t.Errorf("清空后 openlist_token 被 env 复活")
	}
	if got := app.store.getSetting("subsonic_password", envOr("SUBSONIC_PASSWORD", "")); got != "" {
		t.Errorf("清空后 subsonic_password 被 env 复活")
	}
	// 旧版空字符串行 = 未设置，env 仍生效（存量兼容）
	if _, err := app.store.db.Exec(`INSERT INTO settings(key,value) VALUES('resolve_url_template','')
		ON CONFLICT(key) DO UPDATE SET value=''`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESOLVE_URL_TEMPLATE", "https://env.example/{id}")
	if got := app.store.getSetting("resolve_url_template", envOr("RESOLVE_URL_TEMPLATE", "")); got == "" {
		t.Error("旧版空值行应按未设置处理")
	}
}

func TestSettingsOpenListURLChangeClearsToken(t *testing.T) {
	app := testApp(t)
	if rec := postSettings(t, app, `{"openlist_url":"https://old.example.com","openlist_token":"secret1"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	// 同域名保存（尾斜杠差异）不清 Token
	postSettings(t, app, `{"openlist_url":"https://old.example.com/"}`)
	if got := app.store.getSetting("openlist_token", ""); got != "secret1" {
		t.Errorf("同域名不应清 Token, got %q", got)
	}
	// 换域名未带新 Token：清旧 Token 并提示
	rec := postSettings(t, app, `{"openlist_url":"https://new.example.com"}`)
	if !strings.Contains(rec.Body.String(), "openlist_token_cleared") {
		t.Errorf("换域名应提示 Token 已清: %s", rec.Body.String())
	}
	if got := app.store.getSetting("openlist_token", "envtoken"); got != "" {
		t.Errorf("换域名后旧 Token 应被清（含 env 不复活）, got %q", got)
	}
	// 换域名同时带新 Token：保留新 Token
	postSettings(t, app, `{"openlist_url":"https://third.example.com","openlist_token":"secret2"}`)
	if got := app.store.getSetting("openlist_token", ""); got != "secret2" {
		t.Errorf("带新 Token 换域名应保留新 Token, got %q", got)
	}
}

func TestSettingsClearLXScriptAndBadURL(t *testing.T) {
	app := testApp(t)
	postSettings(t, app, `{"lx_source_script":"// script"}`)
	if app.store.getSetting("lx_source_script", "") == "" {
		t.Fatal("脚本应已保存")
	}
	postSettings(t, app, `{"clear_lx_source_script":true}`)
	if app.store.getSetting("lx_source_script", "") != "" {
		t.Error("clear_lx_source_script 应清空")
	}
	if rec := postSettings(t, app, `{"openlist_url":"ftp://example.com"}`); rec.Code != 400 {
		t.Errorf("非法 openlist_url 应 400, got %d", rec.Code)
	}
}

// ---- 本地扫描 ----

func TestScanStaleCleanupAndSymlinkEscape(t *testing.T) {
	app := testApp(t)
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.mp3"), buildTestMP3("A", "甲", "专"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "evil.mp3"), buildTestMP3("E", "乙", "专"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "evil.mp3"), filepath.Join(dir, "link.mp3")); err != nil {
		t.Skipf("symlink 不可用: %v", err)
	}
	n, err := scanMusicDir(app.store, dir)
	if err != nil || n != 1 {
		t.Fatalf("scan n=%d err=%v（指向目录外的软链不应计入）", n, err)
	}
	// 删除文件后重扫清理 stale
	if err := os.Remove(filepath.Join(dir, "a.mp3")); err != nil {
		t.Fatal(err)
	}
	if n, err = scanMusicDir(app.store, dir); err != nil || n != 0 {
		t.Fatalf("rescan n=%d err=%v", n, err)
	}
	if songs, _ := app.store.listSongs(""); len(songs) != 0 {
		t.Errorf("stale 索引未清理: %+v", songs)
	}
	// 目录不存在：报错且不删索引
	if err := os.WriteFile(filepath.Join(dir, "b.mp3"), buildTestMP3("B", "甲", "专"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := scanMusicDir(app.store, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := scanMusicDir(app.store, filepath.Join(dir, "不存在")); err == nil {
		t.Error("目录不存在应报错")
	}
	if songs, _ := app.store.listSongs(""); len(songs) != 1 {
		t.Errorf("扫描失败不应误删索引, songs=%d", len(songs))
	}
}

func TestScanIncrementalSkipUnchanged(t *testing.T) {
	app := testApp(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "a.mp3")
	if err := os.WriteFile(p, buildTestMP3("原名", "甲", "专"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := scanMusicDir(app.store, dir); err != nil {
		t.Fatal(err)
	}
	// 手工改索引标题；文件未变时增量扫描不应覆盖（证明跳过解析）
	if _, err := app.store.db.Exec(`UPDATE songs SET title='手工改名'`); err != nil {
		t.Fatal(err)
	}
	if _, err := scanMusicDir(app.store, dir); err != nil {
		t.Fatal(err)
	}
	songs, _ := app.store.listSongs("")
	if len(songs) != 1 || songs[0].Title != "手工改名" {
		t.Errorf("未变文件应跳过重解析: %+v", songs)
	}
}

func TestLocalStreamRejectsOutsideMusicDir(t *testing.T) {
	app := testApp(t)
	dir := t.TempDir()
	outside := t.TempDir()
	evil := filepath.Join(outside, "evil.mp3")
	if err := os.WriteFile(evil, buildTestMP3("E", "乙", "专"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = app.store.setSetting("music_dir", dir)
	sg := &Song{Path: evil, Title: "E", Format: "mp3"}
	if err := app.store.upsertSong(sg, nil, "", 1); err != nil {
		t.Fatal(err)
	}
	songs, _ := app.store.listSongs("")
	mux := securityHeaders(newMux(app))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/stream/local/%d", songs[0].ID), nil)
	req.AddCookie(adminSessionCookie(t, app))
	mux.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Errorf("music_dir 外文件播放应 404, got %d", rec.Code)
	}
}

// ---- 歌单/收藏 ----

func TestPlaylistOrphanAndDeleteErrors(t *testing.T) {
	app := testApp(t)
	if _, err := app.store.addPlaylistItem(0, 9999, PlaylistItem{Title: "x"}); !errors.Is(err, errNotFound) {
		t.Errorf("往不存在歌单加歌应 errNotFound, got %v", err)
	}
	if err := app.store.deletePlaylist(0, 9999); !errors.Is(err, errNotFound) {
		t.Errorf("删不存在歌单应 errNotFound, got %v", err)
	}
	if err := app.store.removePlaylistItem(0, 1, 9999); !errors.Is(err, errNotFound) {
		t.Errorf("删不存在条目应 errNotFound, got %v", err)
	}
	mux := securityHeaders(newMux(app))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/playlists/9999", nil)
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(adminSessionCookie(t, app))
	mux.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Errorf("HTTP 删不存在歌单应 404, got %d", rec.Code)
	}
}

func TestFavoriteToggleIdentity(t *testing.T) {
	app := testApp(t)
	_ = app.store.initFavorites()
	it := PlaylistItem{Title: "歌", Artist: "甲", Source: "netease", RefID: "123"}
	fav, err := app.store.toggleFavorite(7, it)
	if err != nil || !fav {
		t.Fatalf("首次 toggle fav=%v err=%v", fav, err)
	}
	// 同 source+ref_id、标题不同：仍是同一首，应取消收藏而非新增
	it2 := it
	it2.Title = "歌（改名）"
	fav, err = app.store.toggleFavorite(7, it2)
	if err != nil || fav {
		t.Fatalf("同 ref 改名 toggle 应取消, fav=%v err=%v", fav, err)
	}
	if items, _ := app.store.listFavorites(7); len(items) != 0 {
		t.Errorf("收藏应为空, got %d", len(items))
	}
	// 空 ref_id 兜底：source+title+artist
	noRef := PlaylistItem{Title: "本地歌", Artist: "乙", Source: "local"}
	if fav, _ = app.store.toggleFavorite(7, noRef); !fav {
		t.Fatal("空 ref 首次应收藏")
	}
	if fav, _ = app.store.toggleFavorite(7, noRef); fav {
		t.Fatal("空 ref 再次应取消")
	}
}

// ---- LX ----

func TestLXAESValidation(t *testing.T) {
	script := `
lx.on('request', async ({source, action, info}) => {
  const c = lx.utils.crypto;
  try { c.aesEncrypt('hello', 'aes-128-cbc', 'short', '0123456789abcdef'); return 'bad-key-accepted'; }
  catch (e) { }
  try { c.aesEncrypt('hello', 'aes-128-cbc', '0123456789abcdef', 'short'); return 'bad-iv-accepted'; }
  catch (e) { }
  try { c.aesEncrypt('hello', 'aes-128-xyz', '0123456789abcdef', '0123456789abcdef'); return 'bad-mode-accepted'; }
  catch (e) { }
  const enc = c.aesEncrypt('hello', 'aes-128-ecb', '0123456789abcdef', '').toString('hex');
  return 'https://example.com/' + info.musicInfo.name + '/' + enc;
});
lx.send('inited', {sources: {wy: {}}});`
	u, err := resolveLXScript(script, "netease", "1", "歌名", "歌手")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, "https://example.com/歌名/") {
		t.Errorf("LX 参数传递/AES 结果异常: %s", u)
	}
}

func TestLXRequestNilCallbackAndPrivateBlocked(t *testing.T) {
	script := `
lx.on('request', async () => {
  lx.request('https://example.com/', {}, null);
  return await new Promise((resolve) => {
    lx.request('http://127.0.0.1:9/secret', {}, (err, resp) => {
      resolve(err ? 'https://example.com/blocked' : 'https://example.com/leaked');
    });
  });
});
lx.send('inited', {sources: {wy: {}}});`
	u, err := resolveLXScript(script, "netease", "1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if u != "https://example.com/blocked" {
		t.Errorf("lx.request 到内网应被拒, got %s", u)
	}
}

func TestLXInfiniteLoopRecovery(t *testing.T) {
	oldLoad, oldCall := lxLoadTimeout, lxCallTimeout
	lxLoadTimeout, lxCallTimeout = 500*time.Millisecond, 500*time.Millisecond
	defer func() { lxLoadTimeout, lxCallTimeout = oldLoad, oldCall }()

	// handler 死循环：调用超时并废弃 runner，不永久持锁
	loopScript := `
lx.on('request', () => { while (true) {} });
lx.send('inited', {sources: {wy: {}}});`
	start := time.Now()
	if _, err := resolveLXScript(loopScript, "netease", "1", "", ""); err == nil {
		t.Fatal("死循环脚本应超时报错")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("死循环恢复太慢: %v", time.Since(start))
	}
	// 顶层死循环：加载超时
	if _, err := resolveLXScript(`while (true) {}`, "netease", "1", "", ""); err == nil {
		t.Fatal("顶层死循环应加载超时")
	}
	// 之后正常脚本仍可工作
	good := `
lx.on('request', async () => 'https://example.com/ok.mp3');
lx.send('inited', {sources: {wy: {}}});`
	u, err := resolveLXScript(good, "netease", "1", "", "")
	if err != nil || u != "https://example.com/ok.mp3" {
		t.Fatalf("恢复后正常脚本失败: %q %v", u, err)
	}
}

// ---- HTTP 基础 ----

func TestHealthAndSecurityHeadersAndBodyLimit(t *testing.T) {
	app := testApp(t)
	mux := securityHeaders(newMux(app))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != 200 || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("health %d headers=%v", rec.Code, rec.Header())
	}
	// 超大 body 应被拒（playlists 上限 1MB）
	big := `{"name":"` + strings.Repeat("a", 2<<20) + `"}`
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/playlists", strings.NewReader(big))
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(adminSessionCookie(t, app))
	mux.ServeHTTP(rec, req)
	if rec.Code == 200 {
		t.Error("超大 body 不应成功")
	}
}

func TestCoverMIMEWhitelist(t *testing.T) {
	rec := httptest.NewRecorder()
	serveCover(rec, []byte("<html><script>alert(1)</script>"), "text/html")
	if ct := rec.Header().Get("Content-Type"); strings.Contains(ct, "text/html") {
		t.Errorf("封面不应以 text/html 输出, got %s", ct)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("封面应带 nosniff")
	}
}

func TestStorePerms(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	store, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Errorf("data 目录权限 %o want 700", info.Mode().Perm())
	}
	if info, _ := os.Stat(filepath.Join(dir, "musichub.db")); info.Mode().Perm() != 0o600 {
		t.Errorf("db 文件权限 %o want 600", info.Mode().Perm())
	}
}
