package main

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	sessionCookieName = "musichub_session"
	sessionTTL        = 30 * 24 * time.Hour
	roleAdmin         = "admin"
	roleUser          = "user"
)

// passwordIterations 是 PBKDF2-HMAC-SHA256 迭代数（OWASP 当前建议量级）。
// 变量形式仅为测试可调低；哈希串内保存实际迭代数，校验不依赖此值。
var passwordIterations = 600_000

type User struct {
	ID           int64  `json:"id"`
	Email        string `json:"email"`
	Username     string `json:"username"` // 与 Email 相同（username 列存邮箱），保留兼容旧前端
	Nickname     string `json:"nickname"`
	Role         string `json:"role"`
	Disabled     bool   `json:"disabled"`
	CreatedAt    string `json:"created_at"`
	passwordHash string
}

type userContextKey struct{}

func currentUser(r *http.Request) *User {
	u, _ := r.Context().Value(userContextKey{}).(*User)
	return u
}

// ---- 密码哈希：PBKDF2-HMAC-SHA256，随机盐，格式 pbkdf2-sha256$iter$salt$dk ----

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, passwordIterations, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", passwordIterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk)), nil
}

func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 || iter > 5_000_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) < 16 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyPasswordHash 让不存在用户也走一遍同等成本校验，减小邮箱枚举时序差。
var dummyPasswordHash = sync.OnceValue(func() string {
	salt := []byte("musichub-dummy!!")
	dk, _ := pbkdf2.Key(sha256.New, "not-a-real-password", salt, passwordIterations, 32)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", passwordIterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk))
})

// ---- 限速：固定窗口，key=桶+IP(+邮箱)。只用 RemoteAddr，不信任 X-Forwarded-For。----

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*rateWindow
}

type rateWindow struct {
	start time.Time
	count int
}

func newRateLimiter() *rateLimiter { return &rateLimiter{buckets: map[string]*rateWindow{}} }

func (l *rateLimiter) allow(key string, limit int, window time.Duration) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) > 10000 { // 防内存无限增长：顺手清过期桶
		for k, b := range l.buckets {
			if now.Sub(b.start) >= window {
				delete(l.buckets, k)
			}
		}
	}
	b := l.buckets[key]
	if b == nil || now.Sub(b.start) >= window {
		l.buckets[key] = &rateWindow{start: now, count: 1}
		return true
	}
	b.count++
	return b.count <= limit
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *App) limiter() *rateLimiter {
	a.limitMu.Lock()
	defer a.limitMu.Unlock()
	if a.rateLimit == nil {
		a.rateLimit = newRateLimiter()
	}
	return a.rateLimit
}

func (a *App) rateLimited(w http.ResponseWriter, r *http.Request, bucket string, limit int, window time.Duration) bool {
	if a.limiter().allow(bucket+"|"+clientIP(r), limit, window) {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(window.Seconds())))
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "请求过于频繁，请稍后再试"})
	return true
}

// publicLimited 公开接口限速包装
func (a *App) publicLimited(bucket string, limit int, window time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.rateLimited(w, r, bucket, limit, window) {
			return
		}
		next(w, r)
	}
}

// ---- CSRF：/api 写接口要求 Origin 或 Referer 与 Host 同源 ----

func sameOriginHeader(r *http.Request, raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func checkCSRF(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return true // Subsonic 客户端不带 Origin，其鉴权在接口内
	}
	origin := r.Header.Get("Origin")
	referer := r.Header.Get("Referer")
	if origin == "" && referer == "" {
		return false
	}
	if origin != "" && !sameOriginHeader(r, origin) {
		return false
	}
	if referer != "" && !sameOriginHeader(r, referer) {
		return false
	}
	return true
}

// authMiddleware 解析 session cookie 注入当前用户，并做 CSRF 校验。
// 禁用用户立即失效：查到 disabled 直接视为未登录并删 session。
func (a *App) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkCSRF(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "跨站请求已被拒绝"})
			return
		}
		if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
			if u := a.store.userBySession(c.Value); u != nil {
				r = r.WithContext(context.WithValue(r.Context(), userContextKey{}, u))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) requireUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r) == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "请先登录"})
			return
		}
		next(w, r)
	}
}

func (a *App) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := currentUser(r)
		if u == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "请先登录"})
			return
		}
		if u.Role != roleAdmin {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "需要管理员权限"})
			return
		}
		next(w, r)
	}
}

// ---- Store 用户/session ----

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var disabled int
	if err := row.Scan(&u.ID, &u.Username, &u.Nickname, &u.passwordHash, &u.Role, &disabled, &u.CreatedAt); err != nil {
		return nil, err
	}
	u.Disabled = disabled != 0
	u.Email = u.Username // username 列存邮箱（小写）
	return &u, nil
}

const userColumns = `id,username,nickname,password_hash,role,disabled,created_at`

// userByEmail 按邮箱查用户（trim + 小写后匹配，列本身 COLLATE NOCASE UNIQUE）。
func (s *Store) userByEmail(email string) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	return scanUser(s.db.QueryRow(`SELECT `+userColumns+` FROM users WHERE username=? COLLATE NOCASE`, email))
}

func (s *Store) userByID(id int64) (*User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userColumns+` FROM users WHERE id=?`, id))
}

func (s *Store) userCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// registrationOpenSetting 管理员开关（默认开）；首个用户不受开关限制。
func (s *Store) registrationOpenSetting() bool {
	v, set := s.lookupSetting("registration_open")
	if !set {
		return true
	}
	return v != "0" && !strings.EqualFold(v, "false")
}

func sessionTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Store) createSession(userID int64) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := time.Now()
	// 顺手清理过期 session，避免表无限增长
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at<?`, now.Unix())
	_, err := s.db.Exec(`INSERT INTO sessions(token_hash,user_id,created_at,expires_at) VALUES(?,?,?,?)`,
		sessionTokenHash(token), userID, now.Unix(), now.Add(sessionTTL).Unix())
	if err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) userBySession(token string) *User {
	hash := sessionTokenHash(token)
	var expires int64
	u, err := scanUser(s.db.QueryRow(`SELECT u.id,u.username,u.nickname,u.password_hash,u.role,u.disabled,u.created_at
		FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=?`, hash))
	if err != nil {
		return nil
	}
	if err := s.db.QueryRow(`SELECT expires_at FROM sessions WHERE token_hash=?`, hash).Scan(&expires); err != nil {
		return nil
	}
	if time.Now().Unix() > expires || u.Disabled {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, hash)
		return nil
	}
	return u
}

func (s *Store) deleteSession(token string) {
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, sessionTokenHash(token))
}

func (s *Store) deleteUserSessions(userID int64) {
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE user_id=?`, userID)
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		Expires:  time.Now().Add(sessionTTL),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	})
}

var errInvalidEmail = errors.New("邮箱格式不正确")

// normalizeEmail trim + 转小写并校验邮箱格式，返回规范化邮箱。
func normalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if len(email) < 3 || len(email) > 254 || strings.ContainsAny(email, " \t\r\n") {
		return "", errInvalidEmail
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return "", errInvalidEmail
	}
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" || len(local) > 64 || strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return "", errInvalidEmail
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return "", errInvalidEmail
	}
	for _, l := range labels {
		if l == "" || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return "", errInvalidEmail
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return "", errInvalidEmail
			}
		}
	}
	return email, nil
}

func validatePassword(password string) error {
	if len(password) < 8 || len(password) > 128 {
		return errors.New("密码需为 8-128 个字符")
	}
	return nil
}

var (
	errRegistrationClosed = errors.New("注册已关闭")
	errEmailTaken         = errors.New("邮箱已被注册")
)

// registerUser 注册：邮箱规范化后存入 username 列；首个用户为 admin 并认领旧 NULL/0 歌单与收藏；之后为 user。
func (s *Store) registerUser(email, nickname, password string) (*User, error) {
	email, err := normalizeEmail(email)
	if err != nil {
		return nil, err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	s.authMu.Lock()
	defer s.authMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return nil, err
	}
	first := count == 0
	if !first {
		var v sql.NullString
		open := true
		if err := tx.QueryRow(`SELECT value FROM settings WHERE key='registration_open'`).Scan(&v); err == nil && v.Valid && v.String != "" {
			open = v.String != "0" && !strings.EqualFold(v.String, "false")
		}
		if !open {
			return nil, errRegistrationClosed
		}
	}
	role := roleUser
	if first {
		role = roleAdmin
	}
	if nickname == "" {
		nickname, _, _ = strings.Cut(email, "@") // 默认昵称取邮箱 @ 前部分
	}
	res, err := tx.Exec(`INSERT INTO users(username,nickname,password_hash,role) VALUES(?,?,?,?)`,
		email, nickname, hash, role)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, errEmailTaken
		}
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if first {
		// 旧单用户数据归首个管理员
		if _, err := tx.Exec(`UPDATE playlists SET user_id=? WHERE user_id IS NULL OR user_id=0`, id); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`UPDATE favorites SET user_id=? WHERE user_id IS NULL OR user_id=0`, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.userByID(id)
}

// ---- HTTP 处理 ----

func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求格式无效"})
		return false
	}
	return true
}

func (a *App) authRateLimited(w http.ResponseWriter, r *http.Request, bucket, email string) bool {
	// IP+邮箱与纯 IP 双桶，防单账号爆破与批量注册
	if !a.limiter().allow(bucket+"|"+clientIP(r)+"|"+strings.ToLower(strings.TrimSpace(email)), 10, 10*time.Minute) ||
		!a.limiter().allow(bucket+"-ip|"+clientIP(r), 100, 10*time.Minute) {
		w.Header().Set("Retry-After", "600")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "尝试过于频繁，请稍后再试"})
		return true
	}
	return false
}

func (a *App) issueSession(w http.ResponseWriter, r *http.Request, u *User) bool {
	token, err := a.store.createSession(u.ID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return false
	}
	setSessionCookie(w, r, token)
	return true
}

func registerAuthHandlers(mux *http.ServeMux, app *App) {
	store := app.store

	mux.HandleFunc("/api/auth/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		count, err := store.userCount()
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		first := count == 0
		var user any
		if u := currentUser(r); u != nil {
			user = u
		}
		writeJSON(w, 200, map[string]any{
			"user":              user,
			"registration_open": first || store.registrationOpenSetting(),
			"first_user":        first,
		})
	})

	mux.HandleFunc("/api/auth/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		var body struct {
			Email    string `json:"email"`
			Username string `json:"username"` // 兼容旧前端，等同 email
			Nickname string `json:"nickname"`
			Password string `json:"password"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		if body.Email == "" {
			body.Email = body.Username
		}
		email, emailErr := normalizeEmail(body.Email)
		body.Nickname = strings.TrimSpace(body.Nickname)
		if app.authRateLimited(w, r, "register", body.Email) {
			return
		}
		if emailErr != nil {
			writeJSON(w, 400, map[string]string{"error": emailErr.Error()})
			return
		}
		if utf8.RuneCountInString(body.Nickname) > 64 {
			writeJSON(w, 400, map[string]string{"error": "昵称过长"})
			return
		}
		if err := validatePassword(body.Password); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		u, err := store.registerUser(email, body.Nickname, body.Password)
		if errors.Is(err, errRegistrationClosed) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
			return
		}
		if errors.Is(err, errEmailTaken) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		if !app.issueSession(w, r, u) {
			return
		}
		writeJSON(w, 200, map[string]any{"user": u})
	})

	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		var body struct {
			Email    string `json:"email"`
			Username string `json:"username"` // 兼容旧前端，等同 email
			Password string `json:"password"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		if body.Email == "" {
			body.Email = body.Username
		}
		if app.authRateLimited(w, r, "login", body.Email) {
			return
		}
		u, err := store.userByEmail(body.Email)
		if err != nil {
			verifyPassword(body.Password, dummyPasswordHash()) // 等成本，防枚举
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "邮箱或密码错误"})
			return
		}
		if !verifyPassword(body.Password, u.passwordHash) || u.Disabled {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "邮箱或密码错误"})
			return
		}
		if !app.issueSession(w, r, u) {
			return
		}
		writeJSON(w, 200, map[string]any{"user": u})
	})

	mux.HandleFunc("/api/auth/logout", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		if c, err := r.Cookie(sessionCookieName); err == nil {
			store.deleteSession(c.Value)
		}
		clearSessionCookie(w, r)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("/api/auth/password", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		var body struct {
			CurrentPassword string `json:"current_password"`
			OldPassword     string `json:"old_password"`
			NewPassword     string `json:"new_password"`
			Password        string `json:"password"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		current := body.CurrentPassword
		if current == "" {
			current = body.OldPassword
		}
		next := body.NewPassword
		if next == "" {
			next = body.Password
		}
		u := currentUser(r)
		if !verifyPassword(current, u.passwordHash) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "当前密码错误"})
			return
		}
		if err := validatePassword(next); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		hash, err := hashPassword(next)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		if _, err := store.db.Exec(`UPDATE users SET password_hash=? WHERE id=?`, hash, u.ID); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		store.deleteUserSessions(u.ID) // 改密吊销全部 session（含当前）
		clearSessionCookie(w, r)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("/api/auth/profile", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		var body struct {
			Nickname *string `json:"nickname"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		u := currentUser(r)
		if body.Nickname != nil {
			nickname := strings.TrimSpace(*body.Nickname)
			if nickname == "" || utf8.RuneCountInString(nickname) > 64 {
				writeJSON(w, 400, map[string]string{"error": "昵称需为 1-64 个字符"})
				return
			}
			if _, err := store.db.Exec(`UPDATE users SET nickname=? WHERE id=?`, nickname, u.ID); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			u.Nickname = nickname
		}
		writeJSON(w, 200, map[string]any{"user": u})
	}))

	registerMeHandlers(mux, app)
	registerAdminHandlers(mux, app)
}

// ---- 个人设置 / 历史 ----

func registerMeHandlers(mux *http.ServeMux, app *App) {
	store := app.store
	mux.HandleFunc("/api/me/settings", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		u := currentUser(r)
		switch r.Method {
		case http.MethodGet:
			var raw string
			err := store.db.QueryRow(`SELECT settings_json FROM user_settings WHERE user_id=?`, u.ID).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				raw = "{}"
			} else if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			settings := map[string]any{}
			_ = json.Unmarshal([]byte(raw), &settings)
			writeJSON(w, 200, map[string]any{"settings": settings})
		case http.MethodPut:
			var body map[string]any
			if !decodeJSONBody(w, r, &body) {
				return
			}
			settings := body
			if inner, ok := body["settings"].(map[string]any); ok && len(body) == 1 {
				settings = inner
			}
			if len(settings) > 100 {
				writeJSON(w, 400, map[string]string{"error": "设置项过多"})
				return
			}
			for k := range settings {
				if len(k) == 0 || len(k) > 128 {
					writeJSON(w, 400, map[string]string{"error": "设置键无效"})
					return
				}
			}
			raw, err := json.Marshal(settings)
			if err != nil {
				writeJSON(w, 400, map[string]string{"error": "设置格式无效"})
				return
			}
			if _, err := store.db.Exec(`INSERT INTO user_settings(user_id,settings_json,updated_at) VALUES(?,?,CURRENT_TIMESTAMP)
				ON CONFLICT(user_id) DO UPDATE SET settings_json=excluded.settings_json,updated_at=CURRENT_TIMESTAMP`, u.ID, string(raw)); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "settings": settings})
		default:
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		}
	}))

	historyHandler := app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		u := currentUser(r)
		switch r.Method {
		case http.MethodGet:
			rows, err := store.db.Query(`SELECT id,title,artist,album,source,cover,stream,ref_id,COALESCE(mvid,''),COALESCE(duration,0),played_at
				FROM history WHERE user_id=? ORDER BY played_at DESC, id DESC LIMIT 200`, u.ID)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			defer rows.Close()
			type historyItem struct {
				PlaylistItem
				PlayedAt int64 `json:"played_at"`
			}
			items := []historyItem{}
			for rows.Next() {
				var it historyItem
				if err := rows.Scan(&it.ItemID, &it.Title, &it.Artist, &it.Album, &it.Source, &it.Cover, &it.Stream, &it.RefID, &it.MVID, &it.Duration, &it.PlayedAt); err != nil {
					writeJSON(w, 500, map[string]string{"error": err.Error()})
					return
				}
				items = append(items, it)
			}
			writeJSON(w, 200, map[string]any{"items": items})
		case http.MethodPost:
			var body struct {
				PlaylistItem
				Item *PlaylistItem `json:"item"`
			}
			if !decodeJSONBody(w, r, &body) {
				return
			}
			it := body.PlaylistItem
			if body.Item != nil {
				it = *body.Item
			}
			if strings.TrimSpace(it.Title) == "" && strings.TrimSpace(it.RefID) == "" {
				writeJSON(w, 400, map[string]string{"error": "缺少歌曲信息"})
				return
			}
			identity := favoriteIdentity(it)
			now := time.Now().Unix()
			if _, err := store.db.Exec(`INSERT INTO history(user_id,identity,title,artist,album,source,cover,stream,ref_id,mvid,duration,played_at)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
				ON CONFLICT(user_id,identity) DO UPDATE SET title=excluded.title,artist=excluded.artist,album=excluded.album,
				source=excluded.source,cover=excluded.cover,stream=excluded.stream,ref_id=excluded.ref_id,mvid=excluded.mvid,
				duration=excluded.duration,played_at=excluded.played_at`,
				u.ID, identity, it.Title, it.Artist, it.Album, it.Source, it.Cover, it.Stream, it.RefID, it.MVID, it.Duration, now); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			// 每用户保留最近 200 条
			_, _ = store.db.Exec(`DELETE FROM history WHERE user_id=? AND id NOT IN
				(SELECT id FROM history WHERE user_id=? ORDER BY played_at DESC, id DESC LIMIT 200)`, u.ID, u.ID)
			writeJSON(w, 200, map[string]bool{"ok": true})
		case http.MethodDelete:
			// /api/me/history/{id} 删单条；?identity= 按身份删；无参数清空
			if idStr := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/me/history"), "/"); idStr != "" {
				id, err := strconv.ParseInt(idStr, 10, 64)
				if err != nil {
					writeJSON(w, 400, map[string]string{"error": "bad history id"})
					return
				}
				res, err := store.db.Exec(`DELETE FROM history WHERE user_id=? AND id=?`, u.ID, id)
				if err != nil {
					writeJSON(w, 500, map[string]string{"error": err.Error()})
					return
				}
				if n, _ := res.RowsAffected(); n == 0 {
					writeJSON(w, 404, map[string]string{"error": "历史记录不存在"})
					return
				}
			} else if identity := r.URL.Query().Get("identity"); identity != "" {
				if _, err := store.db.Exec(`DELETE FROM history WHERE user_id=? AND identity=?`, u.ID, identity); err != nil {
					writeJSON(w, 500, map[string]string{"error": err.Error()})
					return
				}
			} else if _, err := store.db.Exec(`DELETE FROM history WHERE user_id=?`, u.ID); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
		default:
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		}
	})
	mux.HandleFunc("/api/me/history", historyHandler)
	mux.HandleFunc("/api/me/history/", historyHandler)
}

// ---- 管理员 ----

func registerAdminHandlers(mux *http.ServeMux, app *App) {
	store := app.store
	mux.HandleFunc("/api/admin/users", app.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		rows, err := store.db.Query(`SELECT ` + userColumns + ` FROM users ORDER BY id`)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		defer rows.Close()
		users := []*User{}
		for rows.Next() {
			u, err := scanUser(rows)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			users = append(users, u)
		}
		writeJSON(w, 200, map[string]any{"users": users})
	}))

	mux.HandleFunc("/api/admin/users/", app.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		id, err := strconv.ParseInt(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/users/"), "/"), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, 400, map[string]string{"error": "bad user id"})
			return
		}
		var body struct {
			Role     *string `json:"role"`
			Disabled *bool   `json:"disabled"`
			Nickname *string `json:"nickname"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		actor := currentUser(r)
		store.authMu.Lock()
		defer store.authMu.Unlock()
		target, err := store.userByID(id)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 404, map[string]string{"error": "用户不存在"})
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		newRole := target.Role
		if body.Role != nil {
			if *body.Role != roleAdmin && *body.Role != roleUser {
				writeJSON(w, 400, map[string]string{"error": "role 只能为 admin 或 user"})
				return
			}
			newRole = *body.Role
		}
		newDisabled := target.Disabled
		if body.Disabled != nil {
			newDisabled = *body.Disabled
		}
		if actor.ID == target.ID && (newDisabled || newRole != roleAdmin) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "不能禁用或降级自己"})
			return
		}
		// 防最后管理员被禁用/降级（actor 之外也兜底，如并发变更）
		if target.Role == roleAdmin && !target.Disabled && (newDisabled || newRole != roleAdmin) {
			var admins int
			if err := store.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin' AND disabled=0`).Scan(&admins); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			if admins <= 1 {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "不能禁用或降级最后一位管理员"})
				return
			}
		}
		nickname := target.Nickname
		if body.Nickname != nil {
			nickname = strings.TrimSpace(*body.Nickname)
			if nickname == "" || utf8.RuneCountInString(nickname) > 64 {
				writeJSON(w, 400, map[string]string{"error": "昵称需为 1-64 个字符"})
				return
			}
		}
		disabledInt := 0
		if newDisabled {
			disabledInt = 1
		}
		if _, err := store.db.Exec(`UPDATE users SET role=?,disabled=?,nickname=? WHERE id=?`,
			newRole, disabledInt, nickname, id); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		if newDisabled {
			store.deleteUserSessions(id) // 禁用立即失效
		}
		updated, err := store.userByID(id)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"user": updated})
	}))

	mux.HandleFunc("/api/admin/registration", app.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, map[string]bool{"registration_open": store.registrationOpenSetting()})
		case http.MethodPut:
			var body struct {
				RegistrationOpen *bool `json:"registration_open"`
				Open             *bool `json:"open"`
			}
			if !decodeJSONBody(w, r, &body) {
				return
			}
			open := body.RegistrationOpen
			if open == nil {
				open = body.Open
			}
			if open == nil {
				writeJSON(w, 400, map[string]string{"error": "缺少 registration_open"})
				return
			}
			value := "0"
			if *open {
				value = "1"
			}
			if err := store.setSetting("registration_open", value); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]bool{"registration_open": *open})
		default:
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		}
	}))
}
