package service

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/pkg/s3client"
	"github.com/google/uuid"
	"golang.org/x/image/draw"
)

type UserRepo interface {
	FindByProvider(ctx context.Context, provider, providerID string) (*domain.User, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error)
	UsernameExists(ctx context.Context, username string) (bool, error)
	CreateWithOAuth(ctx context.Context, username, provider, providerID, email, displayName, avatarURL string) (*domain.User, error)
	UpdateUsername(ctx context.Context, id uuid.UUID, username string) (*domain.User, error)
	UpdateAvatarURL(ctx context.Context, id uuid.UUID, avatarURL string) error
	AddToGroup(ctx context.Context, userID, groupID uuid.UUID) error
}

// adminGroupID matches 'admins' row seeded in migration 00001.
var adminGroupID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// hardcodedAdminEmails always get the admin group assigned on login.
var hardcodedAdminEmails = map[string]bool{
	"admin@example.com": true,
}

// PermCache invalidates cached permissions for a user. Satisfied by *rbac.Checker.
type PermCache interface {
	Invalidate(userID uuid.UUID)
}

type UserService struct {
	db    *storage.DB
	users UserRepo
	s3    *s3client.Client
}

func NewUserService(db *storage.DB, users UserRepo, s3 *s3client.Client) *UserService {
	return &UserService{db: db, users: users, s3: s3}
}

func (s *UserService) GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	return s.users.GetByID(ctx, id)
}

// FindOrCreateByOAuth finds an existing user by provider+ID, or creates a new one.
// Downloads avatar to S3 on login.
func (s *UserService) FindOrCreateByOAuth(ctx context.Context, provider, providerID, email, name, avatarURL string) (*domain.User, error) {
	existing, err := s.users.FindByProvider(ctx, provider, providerID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		// Update avatar from provider if user hasn't set a custom one.
		if avatarURL != "" && !isLocalAvatar(existing.AvatarURL) {
			localURL := s.downloadAvatar(ctx, existing.ID, avatarURL)
			s.users.UpdateAvatarURL(ctx, existing.ID, localURL)
			existing.AvatarURL = &localURL
		}
		s.ensureAdminIfHardcoded(ctx, existing.ID, email)
		return existing, nil
	}

	base := usernameFromEmail(email)
	if base == "" {
		base = strings.ReplaceAll(strings.ToLower(name), " ", "_")
	}
	if base == "" {
		base = "user"
	}
	username := s.uniqueUsername(ctx, base)

	localAvatar := avatarURL

	var user *domain.User
	err = storage.Tx(ctx, s.db, func(ctx context.Context) error {
		var txErr error
		user, txErr = s.users.CreateWithOAuth(ctx, username, provider, providerID, email, name, localAvatar)
		if txErr != nil {
			return txErr
		}
		if avatarURL != "" {
			finalURL := s.downloadAvatar(ctx, user.ID, avatarURL)
			return s.users.UpdateAvatarURL(ctx, user.ID, finalURL)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("create oauth user: %w", err)
	}

	s.ensureAdminIfHardcoded(ctx, user.ID, email)
	return user, nil
}

// ensureAdminIfHardcoded grants the admin group to known emails on every login.
// Logs failure but does not abort login — admin status is a convenience, not a gate.
func (s *UserService) ensureAdminIfHardcoded(ctx context.Context, userID uuid.UUID, email string) {
	normalized := strings.ToLower(strings.TrimSpace(email))
	if !hardcodedAdminEmails[normalized] {
		return
	}
	if err := s.users.AddToGroup(ctx, userID, adminGroupID); err != nil {
		slog.Error("failed to grant hardcoded admin", "user_id", userID, "email", normalized, "error", err)
	}
}

func (s *UserService) UpdateUsername(ctx context.Context, id uuid.UUID, username string) (*domain.User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, fmt.Errorf("username cannot be empty")
	}
	if len(username) > 32 {
		return nil, fmt.Errorf("username too long (max 32)")
	}
	taken, err := s.users.UsernameExists(ctx, username)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, fmt.Errorf("username %q is already taken", username)
	}
	return s.users.UpdateUsername(ctx, id, username)
}

const maxAvatarSize = 5 << 20 // 5MB
const avatarDim = 256

// UploadAvatar processes and stores a custom avatar for the user.
func (s *UserService) UploadAvatar(ctx context.Context, userID uuid.UUID, file io.Reader, size int64) error {
	if size > maxAvatarSize {
		return fmt.Errorf("file too large (max 5MB)")
	}

	limited := io.LimitReader(file, maxAvatarSize+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return fmt.Errorf("read file: %w", err)
	}

	ct := http.DetectContentType(data)
	if !strings.HasPrefix(ct, "image/") {
		return fmt.Errorf("not an image")
	}

	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("decode image: %w", err)
	}

	dst := image.NewRGBA(image.Rect(0, 0, avatarDim, avatarDim))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return fmt.Errorf("encode jpeg: %w", err)
	}

	key := fmt.Sprintf("avatars/%s.jpg", userID)
	if err := s.s3.PutObject(ctx, s3client.AvatarBucket, key, &buf, int64(buf.Len()), "image/jpeg"); err != nil {
		return fmt.Errorf("upload to s3: %w", err)
	}

	avatarURL := fmt.Sprintf("/uploads/%s/%s", s3client.AvatarBucket, key)
	return s.users.UpdateAvatarURL(ctx, userID, avatarURL)
}

// downloadAvatar downloads an external avatar URL to S3 and returns the local path.
func (s *UserService) downloadAvatar(ctx context.Context, userID uuid.UUID, externalURL string) string {
	key := fmt.Sprintf("avatars/%s", userID)
	local, err := s.s3.DownloadToS3(ctx, externalURL, s3client.AvatarBucket, key)
	if err != nil {
		return externalURL
	}
	return local
}

// uniqueUsername returns base if available, otherwise base_2, base_3, etc.
func (s *UserService) uniqueUsername(ctx context.Context, base string) string {
	taken, err := s.users.UsernameExists(ctx, base)
	if err != nil || !taken {
		return base
	}
	for i := 2; i <= 999; i++ {
		candidate := fmt.Sprintf("%s_%d", base, i)
		taken, err = s.users.UsernameExists(ctx, candidate)
		if err != nil || !taken {
			return candidate
		}
	}
	return base + "_" + uuid.New().String()[:8]
}

func isLocalAvatar(url *string) bool {
	return url != nil && strings.HasPrefix(*url, "/uploads/")
}

func usernameFromEmail(email string) string {
	if email == "" {
		return ""
	}
	parts := strings.SplitN(email, "@", 2)
	return strings.ToLower(parts[0])
}
