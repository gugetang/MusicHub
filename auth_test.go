package main

import (
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func authReq(t *testing.T, handler http.Handler, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return authReqOrigin(t, handler, method, path, body, cookie, "http://example.com")
}

func authReqOrigin(t *testing.T, handler http.Handler, method, path, body string, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func sessionCookieFrom(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName && c.Value != "" {
			return c
		}
	}
	t.Fatalf("响应无 session cookie: %d %s", rec.Code, rec.Body.String())
	return nil
}

func registerViaHTTP(t *testing.T, handler http.Handler, email, password string) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	rec := authReq(t, handler, http.MethodPost, "/api/auth/register",
		fmt.Sprintf(`{"email":%q,"password":%q}`, email, password), nil)
	if rec.Code != 200 {
		t.Fatalf("register %s: %d %s", email, rec.Code, rec.Body.String())
	}
	return rec, sessionCookieFrom(t, rec)
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("JSON 解析失败 %v: %s", err, rec.Body.String())
	}
	return out
}

func TestFirstAdminRegistrationSwitchAndMe(t *testing.T) {
	app := testApp(t)
	handler := securityHeaders(newMux(app))

	rec := authReq(t, handler, http.MethodGet, "/api/auth/me", "", nil)
	me := decodeMap(t, rec)
	if me["user"] != nil || me["first_user"] != true || me["registration_open"] != true {
		t.Fatalf("游客 me 异常: %v", me)
	}
	rec, adminCookie := registerViaHTTP(t, handler, "alice@example.com", "alicepass123")
	if !adminCookie.HttpOnly || adminCookie.SameSite != http.SameSiteLaxMode || adminCookie.MaxAge != int(sessionTTL.Seconds()) {
		t.Errorf("cookie 属性异常: %+v", adminCookie)
	}
	user := decodeMap(t, rec)["user"].(map[string]any)
	if user["role"] != "admin" || user["email"] != "alice@example.com" || user["nickname"] != "alice" || user["disabled"] != false {
		t.Fatalf("首个用户应为 admin: %v", user)
	}
	_, bobCookie := registerViaHTTP(t, handler, "bob@example.com", "bobpass12345")
	rec = authReq(t, handler, http.MethodGet, "/api/auth/me", "", bobCookie)
	if got := decodeMap(t, rec)["user"].(map[string]any)["role"]; got != "user" {
		t.Fatalf("第二个用户 role=%v want user", got)
	}
	// 管理员关闭注册后新用户被拒，me 同步反映；重开后可注册
	rec = authReq(t, handler, http.MethodPut, "/api/admin/registration", `{"registration_open":false}`, adminCookie)
	if rec.Code != 200 {
		t.Fatalf("关闭注册: %d %s", rec.Code, rec.Body.String())
	}
	rec = authReq(t, handler, http.MethodPost, "/api/auth/register", `{"email":"carol@example.com","password":"carolpass123"}`, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("注册关闭时应 403, got %d %s", rec.Code, rec.Body.String())
	}
	rec = authReq(t, handler, http.MethodGet, "/api/auth/me", "", nil)
	me = decodeMap(t, rec)
	if me["registration_open"] != false || me["first_user"] != false {
		t.Fatalf("关闭后 me 异常: %v", me)
	}
	// 普通用户不能改注册开关
	rec = authReq(t, handler, http.MethodPut, "/api/admin/registration", `{"registration_open":true}`, bobCookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("普通用户改注册开关应 403, got %d", rec.Code)
	}
	authReq(t, handler, http.MethodPut, "/api/admin/registration", `{"registration_open":true}`, adminCookie)
	registerViaHTTP(t, handler, "carol@example.com", "carolpass123")
	// 重复邮箱冲突（大小写不敏感）
	rec = authReq(t, handler, http.MethodPost, "/api/auth/register", `{"email":"ALICE@EXAMPLE.COM","password":"alicepass123"}`, nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "邮箱已被注册") {
		t.Fatalf("重复邮箱（大小写不敏感）应 409 邮箱已被注册, got %d %s", rec.Code, rec.Body.String())
	}
	// 非邮箱格式拒绝
	for _, bad := range []string{"alice", "alice@", "@example.com", "alice@example", "a b@example.com", "alice@@example.com"} {
		rec = authReq(t, handler, http.MethodPost, "/api/auth/register",
			fmt.Sprintf(`{"email":%q,"password":"alicepass123"}`, bad), nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "邮箱格式不正确") {
			t.Fatalf("非法邮箱 %q 应 400 邮箱格式不正确, got %d %s", bad, rec.Code, rec.Body.String())
		}
	}
	// 登录邮箱大小写/空格不敏感，错误文案为邮箱相关
	rec = authReq(t, handler, http.MethodPost, "/api/auth/login", `{"email":" Alice@Example.COM ","password":"alicepass123"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("邮箱大小写不敏感登录应 200, got %d %s", rec.Code, rec.Body.String())
	}
	rec = authReq(t, handler, http.MethodPost, "/api/auth/login", `{"email":"alice@example.com","password":"wrongpass123"}`, nil)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "邮箱或密码错误") {
		t.Fatalf("错误密码应 401 邮箱或密码错误, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSessionHashLogoutAndPasswordChangeRevokes(t *testing.T) {
	app := testApp(t)
	handler := securityHeaders(newMux(app))
	_, cookie := registerViaHTTP(t, handler, "alice@example.com", "alicepass123")

	var tokenHash, passwordHash string
	if err := app.store.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&tokenHash); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(cookie.Value))
	if tokenHash == cookie.Value || tokenHash != hex.EncodeToString(sum[:]) {
		t.Errorf("session 只应存 SHA256: %q", tokenHash)
	}
	if err := app.store.db.QueryRow(`SELECT password_hash FROM users WHERE username='alice@example.com'`).Scan(&passwordHash); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(passwordHash, "alicepass123") || !strings.HasPrefix(passwordHash, "pbkdf2-sha256$") {
		t.Errorf("密码哈希异常: %q", passwordHash)
	}
	// 退出后 cookie 立即失效
	authReq(t, handler, http.MethodPost, "/api/auth/logout", `{}`, cookie)
	rec := authReq(t, handler, http.MethodGet, "/api/auth/me", "", cookie)
	if decodeMap(t, rec)["user"] != nil {
		t.Error("退出后 session 应失效")
	}
	// 错误密码 401，正确密码登录
	rec = authReq(t, handler, http.MethodPost, "/api/auth/login", `{"email":"alice@example.com","password":"wrongpass123"}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("错误密码应 401, got %d", rec.Code)
	}
	rec = authReq(t, handler, http.MethodPost, "/api/auth/login", `{"email":"alice@example.com","password":"alicepass123"}`, nil)
	cookie = sessionCookieFrom(t, rec)
	// 改密吊销全部 session（含当前），旧密码失效、新密码可登录
	rec = authReq(t, handler, http.MethodPost, "/api/auth/password",
		`{"current_password":"alicepass123","new_password":"newalicepass456"}`, cookie)
	if rec.Code != 200 {
		t.Fatalf("改密: %d %s", rec.Code, rec.Body.String())
	}
	rec = authReq(t, handler, http.MethodGet, "/api/auth/me", "", cookie)
	if decodeMap(t, rec)["user"] != nil {
		t.Error("改密后旧 session 应被吊销")
	}
	rec = authReq(t, handler, http.MethodPost, "/api/auth/login", `{"email":"alice@example.com","password":"alicepass123"}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Error("改密后旧密码应失效")
	}
	rec = authReq(t, handler, http.MethodPost, "/api/auth/login", `{"email":"alice@example.com","password":"newalicepass456"}`, nil)
	if rec.Code != 200 {
		t.Errorf("新密码应可登录: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAdminDisableImmediateAndSelfGuards(t *testing.T) {
	app := testApp(t)
	handler := securityHeaders(newMux(app))
	_, adminCookie := registerViaHTTP(t, handler, "alice@example.com", "alicepass123")
	_, bobCookie := registerViaHTTP(t, handler, "bob@example.com", "bobpass12345")
	alice, _ := app.store.userByEmail("alice@example.com")
	bob, _ := app.store.userByEmail("bob@example.com")

	// 不能禁用/降级自己
	for _, body := range []string{`{"disabled":true}`, `{"role":"user"}`} {
		rec := authReq(t, handler, http.MethodPatch, fmt.Sprintf("/api/admin/users/%d", alice.ID), body, adminCookie)
		if rec.Code != http.StatusForbidden {
			t.Errorf("自禁用/降级 %s 应 403, got %d", body, rec.Code)
		}
	}
	// 普通用户不能访问管理员接口
	rec := authReq(t, handler, http.MethodGet, "/api/admin/users", "", bobCookie)
	if rec.Code != http.StatusForbidden {
		t.Errorf("普通用户列用户应 403, got %d", rec.Code)
	}
	// 禁用 bob：现有 session 立即失效且不能登录
	rec = authReq(t, handler, http.MethodPatch, fmt.Sprintf("/api/admin/users/%d", bob.ID), `{"disabled":true}`, adminCookie)
	if rec.Code != 200 {
		t.Fatalf("禁用 bob: %d %s", rec.Code, rec.Body.String())
	}
	rec = authReq(t, handler, http.MethodGet, "/api/auth/me", "", bobCookie)
	if decodeMap(t, rec)["user"] != nil {
		t.Error("禁用后 session 应立即失效")
	}
	rec = authReq(t, handler, http.MethodPost, "/api/auth/login", `{"email":"bob@example.com","password":"bobpass12345"}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Error("禁用用户不应能登录")
	}
	// 启用并升管理员，再降回
	authReq(t, handler, http.MethodPatch, fmt.Sprintf("/api/admin/users/%d", bob.ID), `{"disabled":false,"role":"admin"}`, adminCookie)
	rec = authReq(t, handler, http.MethodPost, "/api/auth/login", `{"email":"bob@example.com","password":"bobpass12345"}`, nil)
	if rec.Code != 200 {
		t.Fatalf("启用后应可登录: %d", rec.Code)
	}
	authReq(t, handler, http.MethodPatch, fmt.Sprintf("/api/admin/users/%d", bob.ID), `{"role":"user"}`, adminCookie)
	if u, _ := app.store.userByID(bob.ID); u.Role != "user" {
		t.Errorf("降级后 role=%s", u.Role)
	}
}

func TestUserIsolationPlaylistsFavoritesSettingsHistory(t *testing.T) {
	app := testApp(t)
	handler := securityHeaders(newMux(app))
	_, aliceCookie := registerViaHTTP(t, handler, "alice@example.com", "alicepass123")
	_, bobCookie := registerViaHTTP(t, handler, "bob@example.com", "bobpass12345")

	rec := authReq(t, handler, http.MethodPost, "/api/playlists", `{"name":"alice歌单"}`, aliceCookie)
	playlistID := int64(decodeMap(t, rec)["id"].(float64))
	authReq(t, handler, http.MethodPost, fmt.Sprintf("/api/playlists/%d/items", playlistID),
		`{"title":"晴天","artist":"周杰伦","source":"netease","ref_id":"1"}`, aliceCookie)

	rec = authReq(t, handler, http.MethodGet, "/api/playlists", "", bobCookie)
	if pls := decodeMap(t, rec)["playlists"].([]any); len(pls) != 0 {
		t.Errorf("bob 不应看到 alice 歌单: %v", pls)
	}
	rec = authReq(t, handler, http.MethodGet, fmt.Sprintf("/api/playlists/%d", playlistID), "", bobCookie)
	if rec.Code != 404 {
		t.Errorf("bob 读 alice 歌单应 404, got %d", rec.Code)
	}
	rec = authReq(t, handler, http.MethodDelete, fmt.Sprintf("/api/playlists/%d", playlistID), "", bobCookie)
	if rec.Code != 404 {
		t.Errorf("bob 删 alice 歌单应 404, got %d", rec.Code)
	}

	// 同一首歌两人可各自收藏（user_id+identity 唯一）
	song := `{"title":"晴天","artist":"周杰伦","source":"netease","ref_id":"1"}`
	for _, c := range []*http.Cookie{aliceCookie, bobCookie} {
		rec = authReq(t, handler, http.MethodPost, "/api/favorites", song, c)
		if decodeMap(t, rec)["favorite"] != true {
			t.Fatalf("收藏应成功: %s", rec.Body.String())
		}
	}
	authReq(t, handler, http.MethodPost, "/api/favorites", song, aliceCookie) // alice 取消
	rec = authReq(t, handler, http.MethodGet, "/api/favorites", "", bobCookie)
	if items := decodeMap(t, rec)["items"].([]any); len(items) != 1 {
		t.Errorf("alice 取消收藏不应影响 bob: %v", items)
	}

	// 个人设置隔离
	authReq(t, handler, http.MethodPut, "/api/me/settings", `{"settings":{"theme":"dark","volume":0.5}}`, aliceCookie)
	rec = authReq(t, handler, http.MethodGet, "/api/me/settings", "", bobCookie)
	if settings := decodeMap(t, rec)["settings"].(map[string]any); len(settings) != 0 {
		t.Errorf("bob 设置不应含 alice 的: %v", settings)
	}
	rec = authReq(t, handler, http.MethodGet, "/api/me/settings", "", aliceCookie)
	if decodeMap(t, rec)["settings"].(map[string]any)["theme"] != "dark" {
		t.Errorf("alice 设置丢失: %s", rec.Body.String())
	}

	// 历史隔离与清空只清自己
	authReq(t, handler, http.MethodPost, "/api/me/history", song, aliceCookie)
	authReq(t, handler, http.MethodPost, "/api/me/history", `{"title":"江南","artist":"林俊杰","source":"netease","ref_id":"2"}`, bobCookie)
	authReq(t, handler, http.MethodDelete, "/api/me/history", "", aliceCookie)
	rec = authReq(t, handler, http.MethodGet, "/api/me/history", "", aliceCookie)
	if items := decodeMap(t, rec)["items"].([]any); len(items) != 0 {
		t.Errorf("alice 历史应已清空: %v", items)
	}
	rec = authReq(t, handler, http.MethodGet, "/api/me/history", "", bobCookie)
	if items := decodeMap(t, rec)["items"].([]any); len(items) != 1 {
		t.Errorf("bob 历史不应被 alice 清空影响: %v", items)
	}
}

func TestGuestUserAdminBoundariesAndCSRF(t *testing.T) {
	app := testApp(t)
	handler := securityHeaders(newMux(app))
	_, adminCookie := registerViaHTTP(t, handler, "alice@example.com", "alicepass123")
	_, bobCookie := registerViaHTTP(t, handler, "bob@example.com", "bobpass12345")

	guest401 := []struct{ method, path, body string }{
		{http.MethodGet, "/api/songs", ""},
		{http.MethodGet, "/api/albums", ""},
		{http.MethodGet, "/api/resolve?source=netease&id=1", ""},
		{http.MethodGet, "/api/mv?source=netease&mvid=1", ""},
		{http.MethodGet, "/api/proxy?url=https://example.com/a.mp3", ""},
		{http.MethodGet, "/api/download?source=netease&id=1", ""},
		{http.MethodGet, "/api/playlists", ""},
		{http.MethodGet, "/api/favorites", ""},
		{http.MethodGet, "/api/me/settings", ""},
		{http.MethodGet, "/api/me/history", ""},
		{http.MethodGet, "/api/cloud/songs", ""},
		{http.MethodGet, "/api/settings", ""},
		{http.MethodPost, "/api/scan", `{}`},
		{http.MethodPost, "/api/upload-cloud", `{}`},
	}
	for _, tc := range guest401 {
		rec := authReq(t, handler, tc.method, tc.path, tc.body, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("游客 %s %s 应 401, got %d", tc.method, tc.path, rec.Code)
		}
	}
	// 公开接口：健康、搜索（歌曲/MV 分开）、发现分类、封面
	for _, path := range []string{"/api/health", "/api/search?q=&type=song", "/api/search?q=&type=mv",
		"/api/discover/categories", "/api/cover/local/9999"} {
		rec := authReq(t, handler, http.MethodGet, path, "", nil)
		if rec.Code != 200 {
			t.Errorf("公开 %s 应 200, got %d %s", path, rec.Code, rec.Body.String())
		}
	}
	rec := authReq(t, handler, http.MethodGet, "/api/search?q=x&type=bad", "", nil)
	if rec.Code != 400 {
		t.Errorf("非法 search type 应 400, got %d", rec.Code)
	}
	// 分类两级树
	rec = authReq(t, handler, http.MethodGet, "/api/discover/categories", "", nil)
	cats := decodeMap(t, rec)["categories"].([]any)
	if len(cats) == 0 || len(cats[0].(map[string]any)["children"].([]any)) == 0 {
		t.Errorf("发现分类应为两级树: %s", rec.Body.String())
	}
	// 普通用户不能碰管理员接口，管理员可以
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/settings", ""},
		{http.MethodPost, "/api/settings", `{}`},
		{http.MethodPost, "/api/scan", `{}`},
		{http.MethodPost, "/api/upload-cloud", `{}`},
		{http.MethodGet, "/api/openlist/list", ""},
		{http.MethodGet, "/api/admin/users", ""},
	} {
		rec := authReq(t, handler, tc.method, tc.path, tc.body, bobCookie)
		if rec.Code != http.StatusForbidden {
			t.Errorf("普通用户 %s %s 应 403, got %d", tc.method, tc.path, rec.Code)
		}
	}
	rec = authReq(t, handler, http.MethodGet, "/api/settings", "", adminCookie)
	if rec.Code != 200 {
		t.Errorf("管理员读设置应 200, got %d", rec.Code)
	}
	// CSRF：跨站 Origin / 无 Origin 的写请求被拒，同源放行
	rec = authReqOrigin(t, handler, http.MethodPost, "/api/favorites",
		`{"title":"x","source":"netease","ref_id":"9"}`, bobCookie, "https://evil.example")
	if rec.Code != http.StatusForbidden {
		t.Errorf("跨站写应 403, got %d", rec.Code)
	}
	rec = authReqOrigin(t, handler, http.MethodPost, "/api/auth/login",
		`{"email":"bob@example.com","password":"bobpass12345"}`, nil, "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("无 Origin/Referer 写应 403, got %d", rec.Code)
	}
	rec = authReq(t, handler, http.MethodPost, "/api/favorites",
		`{"title":"x","source":"netease","ref_id":"9"}`, bobCookie)
	if rec.Code != 200 {
		t.Errorf("同源写应放行, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestLoginRateLimit(t *testing.T) {
	app := testApp(t)
	handler := securityHeaders(newMux(app))
	registerViaHTTP(t, handler, "alice@example.com", "alicepass123")
	var rec *httptest.ResponseRecorder
	for i := 0; i < 11; i++ {
		rec = authReq(t, handler, http.MethodPost, "/api/auth/login",
			`{"email":"alice@example.com","password":"wrongpass123"}`, nil)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("连续登录失败应限速 429, got %d", rec.Code)
	}
}

func TestLegacyMigrationClaimedByFirstAdmin(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "musichub.db"))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE songs(id INTEGER PRIMARY KEY AUTOINCREMENT,path TEXT UNIQUE,title TEXT,artist TEXT,album TEXT,duration INTEGER DEFAULT 0,size INTEGER DEFAULT 0,format TEXT,cover BLOB,cover_mime TEXT)`,
		`CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT)`,
		`CREATE TABLE playlists(id INTEGER PRIMARY KEY AUTOINCREMENT,name TEXT,created_at TEXT DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE playlist_items(id INTEGER PRIMARY KEY AUTOINCREMENT,playlist_id INTEGER,title TEXT,artist TEXT,album TEXT,source TEXT,cover TEXT,stream TEXT,ref_id TEXT)`,
		`CREATE TABLE favorites(id INTEGER PRIMARY KEY AUTOINCREMENT,title TEXT,artist TEXT,album TEXT,source TEXT,cover TEXT,stream TEXT,ref_id TEXT,created_at TEXT DEFAULT CURRENT_TIMESTAMP,UNIQUE(source,ref_id,title))`,
		`INSERT INTO playlists(id,name) VALUES(1,'旧歌单')`,
		`INSERT INTO playlist_items(playlist_id,title,artist,source,ref_id) VALUES(1,'晴天','周杰伦','netease','1')`,
		`INSERT INTO favorites(title,artist,source,ref_id) VALUES('晴天','周杰伦','netease','1')`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	store, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	passwordIterations = 1000
	app := &App{store: store, openlist: newOpenListClient()}
	handler := securityHeaders(newMux(app))
	registerViaHTTP(t, handler, "alice@example.com", "alicepass123")
	alice, _ := store.userByEmail("alice@example.com")
	var playlistOwner, favoriteOwner int64
	if err := store.db.QueryRow(`SELECT user_id FROM playlists WHERE id=1`).Scan(&playlistOwner); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT user_id FROM favorites`).Scan(&favoriteOwner); err != nil {
		t.Fatal(err)
	}
	if playlistOwner != alice.ID || favoriteOwner != alice.ID {
		t.Errorf("旧数据应归首个管理员: playlist=%d favorite=%d alice=%d", playlistOwner, favoriteOwner, alice.ID)
	}
	registerViaHTTP(t, handler, "bob@example.com", "bobpass12345")
	bob, _ := store.userByEmail("bob@example.com")
	if pls, _ := store.listPlaylists(bob.ID); len(pls) != 0 {
		t.Errorf("bob 不应看到旧歌单: %v", pls)
	}
	// 旧全局唯一约束已移除：bob 可收藏同一首
	fav, err := store.toggleFavorite(bob.ID, PlaylistItem{Title: "晴天", Artist: "周杰伦", Source: "netease", RefID: "1"})
	if err != nil || !fav {
		t.Errorf("bob 收藏同歌应成功 fav=%v err=%v", fav, err)
	}
}

func TestCloudSongsFlatNoPathAndStream(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/fs/list":
			if r.Header.Get("Authorization") != "tok" {
				fmt.Fprint(w, `{"code":401,"message":"unauthorized"}`)
				return
			}
			var body struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body.Path {
			case "/music":
				fmt.Fprint(w, `{"code":200,"data":{"content":[
					{"name":"专辑A","size":0,"is_dir":true},
					{"name":"根目录歌.mp3","size":10,"is_dir":false},
					{"name":"说明.txt","size":1,"is_dir":false}]}}`)
			case "/music/专辑A":
				fmt.Fprint(w, `{"code":200,"data":{"content":[
					{"name":"周杰伦 - 晴天.flac","size":20,"is_dir":false},
					{"name":"子","size":0,"is_dir":true}]}}`)
			case "/music/专辑A/子":
				fmt.Fprint(w, `{"code":200,"data":{"content":[
					{"name":"林俊杰 - 江南.mp3","size":30,"is_dir":false}]}}`)
			default:
				fmt.Fprint(w, `{"code":200,"data":{"content":[]}}`)
			}
		case "/api/fs/get":
			fmt.Fprintf(w, `{"code":200,"data":{"raw_url":%q}}`, srv.URL+"/raw")
		case "/raw":
			w.Header().Set("Content-Type", "audio/mpeg")
			fmt.Fprint(w, "audio-bytes")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app := testApp(t)
	_ = app.store.setSettings(map[string]string{
		"openlist_url": srv.URL, "openlist_token": "tok",
		"openlist_root": "/music",
	})
	handler := securityHeaders(newMux(app))
	_, adminCookie := registerViaHTTP(t, handler, "alice@example.com", "alicepass123")
	_, bobCookie := registerViaHTTP(t, handler, "bob@example.com", "bobpass12345")

	rec := authReq(t, handler, http.MethodGet, "/api/cloud/songs", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("游客云端歌曲应 401, got %d", rec.Code)
	}
	rec = authReq(t, handler, http.MethodGet, "/api/cloud/songs", "", bobCookie)
	if rec.Code != 200 {
		t.Fatalf("云端歌曲: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leaked := range []string{"/music", "专辑A", `"path"`} {
		if strings.Contains(body, leaked) {
			t.Errorf("云端列表不应暴露 %q: %s", leaked, body)
		}
	}
	songs := decodeMap(t, rec)["songs"].([]any)
	if len(songs) != 3 {
		t.Fatalf("递归扁平应 3 首（过滤 txt）: %s", body)
	}
	first := songs[0].(map[string]any)
	if first["source"] != "openlist" || first["ref_id"] == "" ||
		!strings.HasPrefix(first["stream"].(string), "/api/cloud/stream/") {
		t.Errorf("云端歌曲字段异常: %v", first)
	}
	// 登录用户可播，游客不可
	rec = authReq(t, handler, http.MethodGet, first["stream"].(string), "", bobCookie)
	if rec.Code != 200 || rec.Body.String() != "audio-bytes" {
		t.Errorf("云端 stream 应返回音频: %d %q", rec.Code, rec.Body.String())
	}
	rec = authReq(t, handler, http.MethodGet, first["stream"].(string), "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("游客云端 stream 应 401, got %d", rec.Code)
	}
	// 原始目录列表仅管理员
	rec = authReq(t, handler, http.MethodGet, "/api/openlist/list", "", bobCookie)
	if rec.Code != http.StatusForbidden {
		t.Errorf("普通用户 openlist/list 应 403, got %d", rec.Code)
	}
	rec = authReq(t, handler, http.MethodGet, "/api/openlist/list", "", adminCookie)
	if rec.Code != 200 {
		t.Errorf("管理员 openlist/list 应 200, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSubsonicRegisteredUserAndLegacyCompat(t *testing.T) {
	app := testApp(t) // 旧配置 admin/secret
	handler := securityHeaders(newMux(app))
	registerViaHTTP(t, handler, "alice@example.com", "alicepass123")
	registerViaHTTP(t, handler, "bob@example.com", "bobpass12345")
	alice, _ := app.store.userByEmail("alice@example.com")
	bob, _ := app.store.userByEmail("bob@example.com")
	if _, err := app.store.createPlaylist(alice.ID, "alice歌单"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.createPlaylist(bob.ID, "bob歌单"); err != nil {
		t.Fatal(err)
	}
	sub := &subsonicServer{app: app}
	getPlaylists := func(query string) string {
		rec := httptest.NewRecorder()
		sub.handle(rec, httptest.NewRequest(http.MethodGet, "/rest/getPlaylists.view?f=json&"+query, nil))
		return rec.Body.String()
	}
	// 注册用户 u+p 只看自己的歌单
	body := getPlaylists("u=bob@example.com&p=bobpass12345")
	if !strings.Contains(body, "bob歌单") || strings.Contains(body, "alice歌单") {
		t.Errorf("bob Subsonic 歌单隔离异常: %s", body)
	}
	// 注册用户不支持 t/s（不存明文密码，无法算 md5(password+salt)）
	sum := md5.Sum([]byte("bobpass12345" + "salt123"))
	body = getPlaylists("u=BOB@EXAMPLE.COM&t=" + hex.EncodeToString(sum[:]) + "&s=salt123")
	if !strings.Contains(body, `"status":"failed"`) {
		t.Errorf("注册用户 t/s 应失败: %s", body)
	}
	// 旧配置 u+p 与 t/s 仍兼容，视为管理员数据
	body = getPlaylists("u=admin&p=secret")
	if !strings.Contains(body, "alice歌单") || strings.Contains(body, "bob歌单") {
		t.Errorf("旧配置应看管理员歌单: %s", body)
	}
	sum = md5.Sum([]byte("secret" + "salt123"))
	body = getPlaylists("u=admin&t=" + hex.EncodeToString(sum[:]) + "&s=salt123")
	if !strings.Contains(body, "alice歌单") {
		t.Errorf("旧配置 t/s 应兼容: %s", body)
	}
	// 禁用注册用户后 Subsonic 同样失效
	if _, err := app.store.db.Exec(`UPDATE users SET disabled=1 WHERE id=?`, bob.ID); err != nil {
		t.Fatal(err)
	}
	body = getPlaylists("u=bob@example.com&p=bobpass12345")
	if !strings.Contains(body, `"status":"failed"`) {
		t.Errorf("禁用用户 Subsonic 应失败: %s", body)
	}
}
