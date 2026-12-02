package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"goto-bangumi/internal/model"
)

const (
	authCookieName  = "token"
	authTokenTTL    = 24 * time.Hour
	authTokenExpire = int(authTokenTTL / time.Second)
	minPasswordLen  = 8
)

type loginResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Expire      int    `json:"expire"`
}

type updatePasswordResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Expire      int    `json:"expire"`
	Message     string `json:"message"`
}

type tokenPayload struct {
	Exp int64 `json:"exp"`
}

// authManager 负责无状态 HMAC-SHA256 Token 签发与校验。
// 签名密钥由进程启动随机密钥与当前密码共同派生，因此修改密码后旧 Token 会自动失效。
type authManager struct {
	bootSecret []byte
	now        func() time.Time
}

func newAuthManager() *authManager {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		panic("failed to generate auth secret: " + err.Error())
	}
	return &authManager{
		bootSecret: secret,
		now:        time.Now,
	}
}

func (a *authManager) signingKey(password string) []byte {
	h := sha256.New()
	h.Write(a.bootSecret)
	h.Write([]byte{0})
	h.Write([]byte(password))
	return h.Sum(nil)
}

func (a *authManager) issueToken(password string) (string, error) {
	payloadBytes, err := json.Marshal(tokenPayload{
		Exp: a.now().Add(authTokenTTL).Unix(),
	})
	if err != nil {
		return "", err
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	mac := hmac.New(sha256.New, a.signingKey(password))
	mac.Write([]byte(encodedPayload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return encodedPayload + "." + sig, nil
}

func (a *authManager) verifyToken(token, password string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return false
	}
	encodedPayload, encodedSig := parts[0], parts[1]

	gotSig, err := base64.RawURLEncoding.DecodeString(encodedSig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, a.signingKey(password))
	mac.Write([]byte(encodedPayload))
	if !hmac.Equal(gotSig, mac.Sum(nil)) {
		return false
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(encodedPayload)
	if err != nil {
		return false
	}
	var payload tokenPayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return false
	}
	return payload.Exp > a.now().Unix()
}

func setAuthCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   authTokenExpire,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearAuthCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func extractToken(r *http.Request) string {
	if c, err := r.Cookie(authCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimPrefix(auth, "Bearer ")
	}
	return ""
}

func (s *Server) currentPassword() (string, error) {
	cfg := s.getConfig()
	if cfg == nil {
		return "", errors.New("config not initialized")
	}
	return cfg.Program.PassWord, nil
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		password, err := s.currentPassword()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Config not initialized", "配置未初始化")
			return
		}
		token := extractToken(r)
		if token == "" || !s.auth.verifyToken(token, password) {
			writeError(w, http.StatusUnauthorized, "Not authenticated", "未登录或登录已过期")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var password string
	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "application/json") {
		var body struct {
			Password string `json:"password"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusNotAcceptable, "Invalid login payload", "登录参数格式错误")
			return
		}
		password = body.Password
	} else {
		if err := r.ParseForm(); err != nil {
			writeError(w, http.StatusNotAcceptable, "Invalid login form", "登录表单格式错误")
			return
		}
		password = r.FormValue("password")
	}

	expected, err := s.currentPassword()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Config not initialized", "配置未初始化")
		return
	}
	if subtle.ConstantTimeCompare([]byte(password), []byte(expected)) != 1 {
		writeError(w, http.StatusUnauthorized, "Incorrect password", "密码错误")
		return
	}

	token, err := s.auth.issueToken(expected)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to issue token", "签发令牌失败")
		return
	}
	setAuthCookie(w, token)
	writeJSON(w, http.StatusOK, loginResponse{
		AccessToken: token,
		TokenType:   "bearer",
		Expire:      authTokenExpire,
	})
}

func (s *Server) handleRefreshToken(w http.ResponseWriter, _ *http.Request) {
	password, err := s.currentPassword()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Config not initialized", "配置未初始化")
		return
	}
	token, err := s.auth.issueToken(password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to issue token", "签发令牌失败")
		return
	}
	setAuthCookie(w, token)
	writeJSON(w, http.StatusOK, loginResponse{
		AccessToken: token,
		TokenType:   "bearer",
		Expire:      authTokenExpire,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, _ *http.Request) {
	clearAuthCookie(w)
	writeSuccess(w, "Logout successfully.", "登出成功。")
}

func (s *Server) handleUpdatePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusNotAcceptable, "Invalid request body", "请求参数格式错误")
		return
	}
	if len(body.Password) < minPasswordLen {
		writeError(w, http.StatusNotAcceptable, "Password must be at least 8 characters long", "密码长度必须至少为 8 个字符")
		return
	}

	if err := s.updateConfig(func(c *model.Config) {
		c.Program.PassWord = body.Password
	}); err != nil {
		writeError(w, http.StatusNotAcceptable, "Failed to save password", "保存密码失败")
		return
	}

	token, err := s.auth.issueToken(body.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to issue token", "签发令牌失败")
		return
	}
	setAuthCookie(w, token)
	writeJSON(w, http.StatusOK, updatePasswordResponse{
		AccessToken: token,
		TokenType:   "bearer",
		Expire:      authTokenExpire,
		Message:     "update success",
	})
}
