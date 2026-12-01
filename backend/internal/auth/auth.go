package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/forsen/llm_translator/cfg"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	cookieName    = "session"
	stateCookie   = "oauth_state"
	providerCookie = "oauth_provider"
)

// oauthUser is the normalized user info from any OAuth provider.
type oauthUser struct {
	Provider  string // "google", "yandex"
	ID        string
	Email     string
	Name      string
	AvatarURL string
}

type UserService interface {
	FindOrCreateByOAuth(ctx context.Context, provider, providerID, email, name, avatarURL string) (*domain.User, error)
}

type Handler struct {
	providers map[string]*oauth2.Config
	users     UserService
	secret    []byte
	ttl       time.Duration
	baseURL   string
	logger    *slog.Logger
}

var yandexEndpoint = oauth2.Endpoint{
	AuthURL:  "https://oauth.yandex.ru/authorize",
	TokenURL: "https://oauth.yandex.ru/token",
}

func NewHandler(c *cfg.Auth, users UserService, logger *slog.Logger) *Handler {
	ttl := c.SessionTTL
	if ttl == 0 {
		ttl = 30 * 24 * time.Hour
	}

	providers := make(map[string]*oauth2.Config)

	if c.GoogleClientID != "" {
		providers["google"] = &oauth2.Config{
			ClientID:     c.GoogleClientID,
			ClientSecret: c.GoogleClientSecret,
			RedirectURL:  c.BaseURL + "/auth/callback",
			Scopes:       []string{"openid", "email", "profile"},
			Endpoint:     google.Endpoint,
		}
	}

	if c.YandexClientID != "" {
		providers["yandex"] = &oauth2.Config{
			ClientID:     c.YandexClientID,
			ClientSecret: c.YandexClientSecret,
			RedirectURL:  c.BaseURL + "/auth/callback",
			Endpoint:     yandexEndpoint,
		}
	}

	return &Handler{
		providers: providers,
		users:     users,
		secret:    []byte(c.JWTSecret),
		ttl:       ttl,
		baseURL:   c.BaseURL,
		logger:    logger,
	}
}

// Login redirects to the OAuth provider's consent screen.
// Provider name comes from the URL: /auth/{provider}
func (h *Handler) Login(w http.ResponseWriter, r *http.Request, provider string) {
	cfg, ok := h.providers[provider]
	if !ok {
		http.Error(w, "unknown provider", http.StatusNotFound)
		return
	}

	state := randomState()
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookie,
		Value:    state,
		Path:     "/",
		MaxAge:   300,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     providerCookie,
		Value:    provider,
		Path:     "/",
		MaxAge:   300,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	http.Redirect(w, r, cfg.AuthCodeURL(state), http.StatusTemporaryRedirect)
}

// Callback handles the OAuth callback (shared for all providers).
func (h *Handler) Callback(w http.ResponseWriter, r *http.Request) {
	// Which provider?
	provCk, err := r.Cookie(providerCookie)
	if err != nil || provCk.Value == "" {
		http.Error(w, "missing provider cookie", http.StatusBadRequest)
		return
	}
	provider := provCk.Value

	cfg, ok := h.providers[provider]
	if !ok {
		http.Error(w, "unknown provider", http.StatusBadRequest)
		return
	}

	// Verify state.
	stateCk, err := r.Cookie(stateCookie)
	if err != nil || stateCk.Value == "" || stateCk.Value != r.URL.Query().Get("state") {
		http.Error(w, "invalid oauth state", http.StatusBadRequest)
		return
	}
	// Clear cookies.
	for _, name := range []string{stateCookie, providerCookie} {
		http.SetCookie(w, &http.Cookie{Name: name, Path: "/", MaxAge: -1})
	}

	if errMsg := r.URL.Query().Get("error"); errMsg != "" {
		h.logger.Error("oauth error", "provider", provider, "error", errMsg)
		http.Error(w, "Auth failed: "+errMsg, http.StatusBadRequest)
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "missing code", http.StatusBadRequest)
		return
	}

	token, err := cfg.Exchange(r.Context(), code)
	if err != nil {
		h.logger.Error("token exchange", "provider", provider, "error", err)
		http.Error(w, "failed to exchange token", http.StatusInternalServerError)
		return
	}

	info, err := h.fetchUser(r.Context(), provider, cfg, token)
	if err != nil {
		h.logger.Error("fetch user", "provider", provider, "error", err)
		http.Error(w, "failed to fetch user info", http.StatusInternalServerError)
		return
	}

	user, err := h.users.FindOrCreateByOAuth(r.Context(), info.Provider, info.ID, info.Email, info.Name, info.AvatarURL)
	if err != nil {
		h.logger.Error("find or create user", "error", err)
		http.Error(w, "failed to create user", http.StatusInternalServerError)
		return
	}

	h.setSession(w, user.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// Logout clears the session cookie.
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// Middleware extracts the user from the session cookie and injects it into context.
func (h *Handler) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie(cookieName)
		if err != nil || ck.Value == "" {
			next.ServeHTTP(w, r)
			return
		}

		userID, err := h.parseToken(ck.Value)
		if err != nil {
			http.SetCookie(w, &http.Cookie{
				Name: cookieName, Path: "/", MaxAge: -1, HttpOnly: true,
			})
			next.ServeHTTP(w, r)
			return
		}

		ctx := WithUserID(r.Context(), userID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// EnabledProviders returns the list of configured provider names.
func (h *Handler) EnabledProviders() []string {
	var out []string
	for name := range h.providers {
		out = append(out, name)
	}
	return out
}

func (h *Handler) setSession(w http.ResponseWriter, userID uuid.UUID) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": userID.String(),
		"exp": time.Now().Add(h.ttl).Unix(),
	})
	signed, err := token.SignedString(h.secret)
	if err != nil {
		h.logger.Error("sign jwt", "error", err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    signed,
		Path:     "/",
		MaxAge:   int(h.ttl.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *Handler) parseToken(raw string) (uuid.UUID, error) {
	token, err := jwt.Parse(raw, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return h.secret, nil
	})
	if err != nil {
		return uuid.Nil, err
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		return uuid.Nil, fmt.Errorf("invalid token")
	}
	sub, ok := claims["sub"].(string)
	if !ok {
		return uuid.Nil, fmt.Errorf("missing sub claim")
	}
	return uuid.Parse(sub)
}

// --- Fetch user info per provider ---

func (h *Handler) fetchUser(ctx context.Context, provider string, cfg *oauth2.Config, token *oauth2.Token) (*oauthUser, error) {
	switch provider {
	case "google":
		return fetchGoogleUser(ctx, cfg, token)
	case "yandex":
		return fetchYandexUser(ctx, cfg, token)
	default:
		return nil, fmt.Errorf("unsupported provider: %s", provider)
	}
}

func fetchGoogleUser(ctx context.Context, cfg *oauth2.Config, token *oauth2.Token) (*oauthUser, error) {
	body, err := oauthGet(ctx, cfg, token, "https://www.googleapis.com/oauth2/v2/userinfo")
	if err != nil {
		return nil, err
	}
	var info struct {
		ID      string `json:"id"`
		Email   string `json:"email"`
		Name    string `json:"name"`
		Picture string `json:"picture"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("parse google userinfo: %w", err)
	}
	if info.ID == "" {
		return nil, fmt.Errorf("empty google user id")
	}
	return &oauthUser{
		Provider:  "google",
		ID:        info.ID,
		Email:     info.Email,
		Name:      info.Name,
		AvatarURL: info.Picture,
	}, nil
}

func fetchYandexUser(ctx context.Context, cfg *oauth2.Config, token *oauth2.Token) (*oauthUser, error) {
	body, err := oauthGet(ctx, cfg, token, "https://login.yandex.ru/info?format=json")
	if err != nil {
		return nil, err
	}
	var info struct {
		ID           string `json:"id"`
		DefaultEmail string `json:"default_email"`
		DisplayName  string `json:"display_name"`
		RealName     string `json:"real_name"`
		IsAvatarEmpty bool  `json:"is_avatar_empty"`
		DefaultAvatarID string `json:"default_avatar_id"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("parse yandex userinfo: %w", err)
	}
	if info.ID == "" {
		return nil, fmt.Errorf("empty yandex user id")
	}

	name := info.DisplayName
	if name == "" {
		name = info.RealName
	}

	avatarURL := ""
	if !info.IsAvatarEmpty && info.DefaultAvatarID != "" {
		avatarURL = fmt.Sprintf("https://avatars.yandex.net/get-yapic/%s/islands-200", info.DefaultAvatarID)
	}

	return &oauthUser{
		Provider:  "yandex",
		ID:        info.ID,
		Email:     info.DefaultEmail,
		Name:      name,
		AvatarURL: avatarURL,
	}, nil
}

func oauthGet(ctx context.Context, cfg *oauth2.Config, token *oauth2.Token, url string) ([]byte, error) {
	client := cfg.Client(ctx, token)
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned %d: %s", url, resp.StatusCode, body)
	}
	return body, nil
}

// --- Context helpers ---

type ctxKey struct{}

func WithUserID(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

func UserIDFromContext(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(ctxKey{}).(uuid.UUID)
	return id, ok
}

func randomState() string {
	b := make([]byte, 16)
	rand.Read(b)
	return base64.URLEncoding.EncodeToString(b)
}
