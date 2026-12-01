package storage

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type UserRepo struct{ db *DB }

func NewUserRepo(db *DB) *UserRepo { return &UserRepo{db: db} }

// FindByProvider finds a user by their OAuth provider identity.
func (r *UserRepo) FindByProvider(ctx context.Context, provider, providerID string) (*domain.User, error) {
	q := QB.
		Select("u.id", "u.username", "ui.email", "u.avatar_url", "u.personal_group_id", "u.created_at").
		From("users u").
		Join("user_identities ui ON ui.user_id = u.id").
		Where("ui.provider = ?", provider).
		Where("ui.provider_user_id = ?", providerID)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build find by provider: %w", err)
	}

	var u domain.User
	err = r.db.QueryRow(ctx, sql, args...).
		Scan(&u.ID, &u.Username, &u.Email, &u.AvatarURL, &u.PersonalGroupID, &u.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find by provider: %w", err)
	}
	return &u, nil
}

// GetByID returns a user by ID.
func (r *UserRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	q := QB.
		Select("u.id", "u.username", "ui.email", "u.avatar_url", "u.personal_group_id", "u.created_at").
		From("users u").
		LeftJoin("user_identities ui ON ui.user_id = u.id").
		Where("u.id = ?", id).
		Limit(1)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get user: %w", err)
	}

	var u domain.User
	err = r.db.QueryRow(ctx, sql, args...).
		Scan(&u.ID, &u.Username, &u.Email, &u.AvatarURL, &u.PersonalGroupID, &u.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}
	return &u, nil
}

// UsernameExists checks if a username is already taken (case-insensitive).
func (r *UserRepo) UsernameExists(ctx context.Context, username string) (bool, error) {
	var exists bool
	err := r.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE lower(trim(username)) = lower(trim($1)))`,
		username,
	).Scan(&exists)
	return exists, err
}

// CreateWithOAuth creates a user + personal group + provider identity in one go.
// Expects to be called within a transaction.
func (r *UserRepo) CreateWithOAuth(ctx context.Context, username, provider, providerID, email, displayName, avatarURL string) (*domain.User, error) {
	// Create personal group.
	var groupID [16]byte
	err := r.db.QueryRow(ctx,
		`INSERT INTO groups (name) VALUES ($1) RETURNING id`,
		username,
	).Scan(&groupID)
	if err != nil {
		return nil, fmt.Errorf("create personal group: %w", err)
	}

	// Create user.
	var u domain.User
	err = r.db.QueryRow(ctx,
		`INSERT INTO users (username, avatar_url, personal_group_id)
		 VALUES ($1, $2, $3)
		 RETURNING id, username, avatar_url, personal_group_id, created_at`,
		username, nilIfEmpty(avatarURL), groupID,
	).Scan(&u.ID, &u.Username, &u.AvatarURL, &u.PersonalGroupID, &u.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("create user: %w", err)
	}
	u.Email = nilIfEmpty(email)

	// Add user to personal group.
	_, err = r.db.Exec(ctx,
		`INSERT INTO group_members (group_id, user_id) VALUES ($1, $2)`,
		groupID, u.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("add to personal group: %w", err)
	}

	// Create provider identity.
	_, err = r.db.Exec(ctx,
		`INSERT INTO user_identities (user_id, provider, provider_user_id, email, display_name)
		 VALUES ($1, $2, $3, $4, $5)`,
		u.ID, provider, providerID, nilIfEmpty(email), nilIfEmpty(displayName),
	)
	if err != nil {
		return nil, fmt.Errorf("create google identity: %w", err)
	}

	return &u, nil
}

// AddToGroup adds a user to a group. No-op if already a member.
func (r *UserRepo) AddToGroup(ctx context.Context, userID, groupID uuid.UUID) error {
	_, err := r.db.Exec(ctx,
		`INSERT INTO group_members (group_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		groupID, userID,
	)
	if err != nil {
		return fmt.Errorf("add to group: %w", err)
	}
	return nil
}

// UpdateAvatarURL sets the user's avatar URL.
func (r *UserRepo) UpdateAvatarURL(ctx context.Context, id uuid.UUID, avatarURL string) error {
	q := QB.
		Update("users").
		Set("avatar_url", avatarURL).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build update avatar: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	return err
}

// UpdateUsername changes the user's username.
func (r *UserRepo) UpdateUsername(ctx context.Context, id uuid.UUID, username string) (*domain.User, error) {
	q := QB.
		Update("users").
		Set("username", username).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build update username: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("update username: %w", err)
	}
	return r.GetByID(ctx, id)
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
