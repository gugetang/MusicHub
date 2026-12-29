package main

import (
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testApp(t *testing.T) *App {
	t.Helper()
	store, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.setSetting("subsonic_username", "admin")
	store.setSetting("subsonic_password", "secret")
	passwordIterations = 1000 // 测试加速；生产默认 600000，哈希串保存实际迭代数
	return &App{store: store, openlist: newOpenListClient()}
}

// adminSessionCookie 注册首个管理员（已存在则复用）并返回 session cookie，供需登录的旧测试用
func adminSessionCookie(t *testing.T, app *App) *http.Cookie {
	t.Helper()
	u, err := app.store.userByEmail("admin@example.com")
	if err != nil {
		u, err = app.store.registerUser("admin@example.com", "管理员", "adminpass123")
		if err != nil {
			t.Fatal(err)
		}
	}
	token, err := app.store.createSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookieName, Value: token}
}

func TestSubsonicAuth(t *testing.T) {
	app := testApp(t)
	sub := &subsonicServer{app: app}
	cases := []struct {
		url  string
		want bool
	}{
		{"/rest/ping.view?u=admin&p=secret", true},
		{"/rest/ping.view?u=admin&p=wrong", false},
		{"/rest/ping.view?u=admin&p=enc:" + hex.EncodeToString([]byte("secret")), true},
		{"/rest/ping.view?u=other&p=secret", false},
	}
	sum := md5.Sum([]byte("secret" + "salt123"))
	cases = append(cases, struct {
		url  string
		want bool
	}{"/rest/ping.view?u=admin&t=" + hex.EncodeToString(sum[:]) + "&s=salt123", true})
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.url, nil)
		if got := sub.authOK(req); got != c.want {
			t.Errorf("%s auth=%v want %v", c.url, got, c.want)
		}
	}
}

func TestSubsonicPingResponse(t *testing.T) {
	app := testApp(t)
	sub := &subsonicServer{app: app}
	for _, tc := range []struct{ url, want string }{
		{"/rest/ping.view?u=admin&p=secret", `<subsonic-response status="ok"`},
		{"/rest/ping.view?u=admin&p=secret&f=json", `"status":"ok"`},
		{"/rest/ping.view?u=admin&p=bad", `status="failed"`},
		{"/rest/getLicense.view?u=admin&p=secret", `valid="true"`},
	} {
		rec := httptest.NewRecorder()
		sub.handle(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s body=%s want contains %s", tc.url, rec.Body.String(), tc.want)
		}
	}
}

func TestLocalScanAndPlaylist(t *testing.T) {
	app := testApp(t)
	dir := t.TempDir()
	// 最小 mp3：ID3v2 头 + 帧数据占位（扫描只看扩展名与标签）
	mp3 := buildTestMP3("测试歌", "测试歌手", "测试专辑")
	if err := os.WriteFile(filepath.Join(dir, "a.mp3"), mp3, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := scanMusicDir(app.store, dir)
	if err != nil || n != 1 {
		t.Fatalf("scan n=%d err=%v", n, err)
	}
	songs, err := app.store.listSongs("测试")
	if err != nil || len(songs) != 1 {
		t.Fatalf("listSongs len=%d err=%v", len(songs), err)
	}
	if songs[0].Title != "测试歌" || songs[0].Artist != "测试歌手" || songs[0].Album != "测试专辑" {
		t.Errorf("tags wrong: %+v", songs[0])
	}
	// 歌单 CRUD
	pid, err := app.store.createPlaylist(0, "我的最爱")
	if err != nil {
		t.Fatal(err)
	}
	itemID, err := app.store.addPlaylistItem(0, pid, PlaylistItem{Title: "测试歌", Artist: "测试歌手", Source: "local", Stream: songs[0].Stream})
	if err != nil {
		t.Fatal(err)
	}
	name, items, err := app.store.playlistItems(0, pid)
	if err != nil || name != "我的最爱" || len(items) != 1 {
		t.Fatalf("playlist name=%s items=%d err=%v", name, len(items), err)
	}
	if err := app.store.removePlaylistItem(0, pid, itemID); err != nil {
		t.Fatal(err)
	}
	_, items, _ = app.store.playlistItems(0, pid)
	if len(items) != 0 {
		t.Errorf("after remove items=%d", len(items))
	}
	if err := app.store.deletePlaylist(0, pid); err != nil {
		t.Fatal(err)
	}
	pls, _ := app.store.listPlaylists(0)
	if len(pls) != 0 {
		t.Errorf("after delete playlists=%d", len(pls))
	}
}

func TestDedupeResults(t *testing.T) {
	in := []SearchResult{
		{ID: "1", Source: "netease", Title: "晴天", Artist: "周杰伦"},
		{ID: "2", Source: "qq", Title: "晴天 ", Artist: "周杰伦"},
		{ID: "3", Source: "kugou", Title: "晴天", Artist: "别人"},
		{ID: "4", Source: "kuwo", Title: "夜曲", Artist: "周杰伦"},
	}
	out := dedupeResults(in)
	// 只同源去重：跨源同名歌保留（源切换条数真实），4 条全留
	if len(out) != 4 {
		t.Fatalf("dedupe len=%d want 4: %+v", len(out), out)
	}
	if out[0].Source != "netease" {
		t.Errorf("first kept source=%s", out[0].Source)
	}
}

func TestResolveNoLXSource(t *testing.T) {
	t.Setenv("LX_SOURCE_URL", "")
	app := testApp(t)
	if _, err := resolveSongURL(app.store, "netease", "1", "歌", "歌手"); err == nil ||
		!strings.Contains(err.Error(), "未配置 LX 音源") {
		t.Errorf("未配 LX 应报未配置 LX 音源, got %v", err)
	}
}

// buildTestMP3 造带 ID3v2.3 标签的最小文件
func buildTestMP3(title, artist, album string) []byte {
	frame := func(id, text string) []byte {
		body := append([]byte{3}, []byte(text)...) // UTF-8
		hdr := []byte(id)
		size := len(body)
		hdr = append(hdr, byte(size>>24), byte(size>>16), byte(size>>8), byte(size), 0, 0)
		return append(hdr, body...)
	}
	frames := append(frame("TIT2", title), frame("TPE1", artist)...)
	frames = append(frames, frame("TALB", album)...)
	size := len(frames)
	head := []byte{'I', 'D', '3', 3, 0, 0, byte(size >> 21 & 0x7f), byte(size >> 14 & 0x7f), byte(size >> 7 & 0x7f), byte(size & 0x7f)}
	return append(append(head, frames...), make([]byte, 1024)...)
}
