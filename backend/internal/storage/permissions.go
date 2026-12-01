package storage

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type PermissionRepo struct{ db *DB }

func NewPermissionRepo(db *DB) *PermissionRepo { return &PermissionRepo{db: db} }

// RunTx executes fn in a transaction (reuses existing tx from ctx if present).
func (r *PermissionRepo) RunTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return Tx(ctx, r.db, fn)
}

// LoadUserPermissions returns every permission the user holds through all their groups.
func (r *PermissionRepo) LoadUserPermissions(ctx context.Context, userID uuid.UUID) ([]rbac.Permission, error) {
	rows, err := r.db.Query(ctx, `
		SELECT gp.action, gp.resource_type, gp.resource_id
		FROM group_permissions gp
		JOIN group_members gm ON gm.group_id = gp.group_id
		WHERE gm.user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("load permissions: %w", err)
	}
	defer rows.Close()

	var perms []rbac.Permission
	for rows.Next() {
		var p rbac.Permission
		if err := rows.Scan(&p.Action, &p.ResourceType, &p.ResourceID); err != nil {
			return nil, fmt.Errorf("scan permission: %w", err)
		}
		perms = append(perms, p)
	}
	return perms, rows.Err()
}

// Grant inserts a permission. Idempotent (ON CONFLICT DO NOTHING).
func (r *PermissionRepo) Grant(ctx context.Context, groupID uuid.UUID, action, resourceType string, resourceID *uuid.UUID) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO group_permissions (group_id, action, resource_type, resource_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`,
		groupID, action, resourceType, resourceID)
	return err
}

// Revoke removes a permission.
func (r *PermissionRepo) Revoke(ctx context.Context, groupID uuid.UUID, action, resourceType string, resourceID *uuid.UUID) error {
	if resourceID == nil {
		_, err := r.db.Exec(ctx, `
			DELETE FROM group_permissions
			WHERE group_id = $1 AND action = $2 AND resource_type = $3 AND resource_id IS NULL`,
			groupID, action, resourceType)
		return err
	}
	_, err := r.db.Exec(ctx, `
		DELETE FROM group_permissions
		WHERE group_id = $1 AND action = $2 AND resource_type = $3 AND resource_id = $4`,
		groupID, action, resourceType, resourceID)
	return err
}

// GetPersonalGroupID returns the user's personal group ID.
func (r *PermissionRepo) GetPersonalGroupID(ctx context.Context, userID uuid.UUID) (uuid.UUID, error) {
	var pgID uuid.UUID
	err := r.db.QueryRow(ctx,
		`SELECT personal_group_id FROM users WHERE id = $1`, userID,
	).Scan(&pgID)
	if err == pgx.ErrNoRows {
		return uuid.Nil, fmt.Errorf("user not found: %s", userID)
	}
	return pgID, err
}

// ListUsersPaged returns users with pagination and optional search.
func (r *PermissionRepo) ListUsersPaged(ctx context.Context, search string, limit, offset int) ([]*domain.User, int, error) {
	countQ := QB.
		Select("count(*)").
		From("users")
	listQ := QB.
		Select("u.id", "u.username", "ui.email", "u.avatar_url", "u.personal_group_id", "u.created_at").
		From("users u").
		LeftJoin("user_identities ui ON ui.user_id = u.id").
		OrderBy("u.created_at DESC").
		Limit(uint64(limit)).
		Offset(uint64(offset))

	if search != "" {
		like := "%" + search + "%"
		countQ = countQ.Where("username ILIKE ?", like)
		listQ = listQ.Where("u.username ILIKE ?", like)
	}

	// Count.
	cSQL, cArgs, err := countQ.ToSql()
	if err != nil {
		return nil, 0, fmt.Errorf("build count users: %w", err)
	}
	var total int
	if err := r.db.QueryRow(ctx, cSQL, cArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count users: %w", err)
	}

	// List.
	lSQL, lArgs, err := listQ.ToSql()
	if err != nil {
		return nil, 0, fmt.Errorf("build list users: %w", err)
	}
	rows, err := r.db.Query(ctx, lSQL, lArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()

	var users []*domain.User
	for rows.Next() {
		var u domain.User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.AvatarURL, &u.PersonalGroupID, &u.CreatedAt); err != nil {
			return nil, 0, err
		}
		users = append(users, &u)
	}
	return users, total, rows.Err()
}

// SearchUsers returns up to `limit` users matching the query. Used by the user picker.
func (r *PermissionRepo) SearchUsers(ctx context.Context, query string, limit int) ([]*domain.User, error) {
	q := QB.
		Select("u.id", "u.username", "ui.email", "u.avatar_url", "u.personal_group_id", "u.created_at").
		From("users u").
		LeftJoin("user_identities ui ON ui.user_id = u.id").
		Where("u.username ILIKE ?", "%"+query+"%").
		OrderBy("u.username").
		Limit(uint64(limit))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build search users: %w", err)
	}
	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("search users: %w", err)
	}
	defer rows.Close()

	var users []*domain.User
	for rows.Next() {
		var u domain.User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.AvatarURL, &u.PersonalGroupID, &u.CreatedAt); err != nil {
			return nil, err
		}
		users = append(users, &u)
	}
	return users, rows.Err()
}

// UserPermissionRow is a flat view of a user's permission for display.
type UserPermissionRow struct {
	Action       string     `json:"action"`
	ResourceType string     `json:"resource_type"`
	ResourceID   *uuid.UUID `json:"resource_id,omitempty"`
	GroupName    string     `json:"group_name"`
}

// ListPermissionsForUser returns all permissions a user holds (via all groups), with group name.
func (r *PermissionRepo) ListPermissionsForUser(ctx context.Context, userID uuid.UUID) ([]UserPermissionRow, error) {
	rows, err := r.db.Query(ctx, `
		SELECT gp.action, gp.resource_type, gp.resource_id, g.name
		FROM group_permissions gp
		JOIN group_members gm ON gm.group_id = gp.group_id
		JOIN groups g ON g.id = gp.group_id
		WHERE gm.user_id = $1
		ORDER BY gp.resource_type, gp.action`, userID)
	if err != nil {
		return nil, fmt.Errorf("list permissions for user: %w", err)
	}
	defer rows.Close()

	var out []UserPermissionRow
	for rows.Next() {
		var p UserPermissionRow
		if err := rows.Scan(&p.Action, &p.ResourceType, &p.ResourceID, &p.GroupName); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
