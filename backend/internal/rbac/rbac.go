package rbac

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/google/uuid"
)

// Actions.
const (
	ActionRead   = "read"
	ActionWrite  = "write"
	ActionDelete = "delete"
	ActionManage = "manage" // covers read + write + delete
)

// Resource types — keep in sync with group_permissions rows.
const (
	ResOriginal       = "original"
	ResTranslatedBook = "translated_book"
	ResEndpoint       = "endpoint"
	ResJob            = "job"
	ResGlossary       = "glossary"
	ResRole = "role"
)

// ValidActions is the set of allowed action values.
var ValidActions = map[string]bool{
	ActionRead: true, ActionWrite: true, ActionDelete: true, ActionManage: true,
}

// ValidResourceTypes is the set of allowed resource type values.
var ValidResourceTypes = map[string]bool{
	ResOriginal: true, ResTranslatedBook: true, ResEndpoint: true,
	ResJob: true, ResGlossary: true, ResRole: true,
}

// Permission is a single grant entry loaded from group_permissions.
type Permission struct {
	Action       string
	ResourceType string
	ResourceID   *uuid.UUID
}

// Store is the interface the storage layer must implement.
type Store interface {
	RunTx(ctx context.Context, fn func(ctx context.Context) error) error
	LoadUserPermissions(ctx context.Context, userID uuid.UUID) ([]Permission, error)
	Grant(ctx context.Context, groupID uuid.UUID, action, resourceType string, resourceID *uuid.UUID) error
	Revoke(ctx context.Context, groupID uuid.UUID, action, resourceType string, resourceID *uuid.UUID) error
	GetPersonalGroupID(ctx context.Context, userID uuid.UUID) (uuid.UUID, error)
}

type cachedPerms struct {
	perms []Permission
	at    time.Time
}

// Checker provides permission checking with an in-memory cache.
// All access decisions go through Can(). Admins pass because their
// group has a "manage *" permission (seeded via fixtures).
type Checker struct {
	store Store
	cache sync.Map // uuid.UUID → *cachedPerms
	ttl   time.Duration
}

func NewChecker(store Store, ttl time.Duration) *Checker {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &Checker{store: store, ttl: ttl}
}

func (c *Checker) load(ctx context.Context, userID uuid.UUID) *cachedPerms {
	if v, ok := c.cache.Load(userID); ok {
		cp := v.(*cachedPerms)
		if time.Since(cp.at) < c.ttl {
			return cp
		}
	}

	perms, err := c.store.LoadUserPermissions(ctx, userID)
	if err != nil {
		slog.Error("rbac: load permissions", "user", userID, "error", err)
	}

	cp := &cachedPerms{perms: perms, at: time.Now()}
	c.cache.Store(userID, cp)
	return cp
}

// Can is the single entry point for all access decisions.
//
// Checks whether the user in context holds a permission matching
// (action, resourceType, resourceID). Matching rules:
//   - "manage" action covers read/write/delete
//   - "*" resource type covers all resource types
//   - nil ResourceID on a permission = global (covers any resourceID)
//   - nil resourceID argument = only global permissions match
func (c *Checker) Can(ctx context.Context, action, resourceType string, resourceID *uuid.UUID) bool {
	userID, ok := auth.UserIDFromContext(ctx)
	if !ok {
		return false
	}

	cp := c.load(ctx, userID)
	for _, p := range cp.perms {
		if !actionCovers(p.Action, action) {
			continue
		}
		if p.ResourceType != resourceType {
			continue
		}
		// Global grant (resource_id IS NULL) covers any resource.
		if p.ResourceID == nil {
			return true
		}
		// Specific resource match.
		if resourceID != nil && *p.ResourceID == *resourceID {
			return true
		}
	}
	return false
}

// GrantForUser adds permissions to the user's personal group for a resource.
// Runs in a transaction internally.
func (c *Checker) GrantForUser(ctx context.Context, userID uuid.UUID, resourceType string, resourceID uuid.UUID, actions ...string) error {
	err := c.store.RunTx(ctx, func(ctx context.Context) error {
		pgID, err := c.store.GetPersonalGroupID(ctx, userID)
		if err != nil {
			return err
		}
		for _, action := range actions {
			if err := c.store.Grant(ctx, pgID, action, resourceType, &resourceID); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		c.Invalidate(userID)
	}
	return err
}

// RevokeForUser removes permissions from the user's personal group.
// Runs in a transaction internally.
func (c *Checker) RevokeForUser(ctx context.Context, userID uuid.UUID, resourceType string, resourceID *uuid.UUID, actions ...string) error {
	err := c.store.RunTx(ctx, func(ctx context.Context) error {
		pgID, err := c.store.GetPersonalGroupID(ctx, userID)
		if err != nil {
			return err
		}
		for _, action := range actions {
			if err := c.store.Revoke(ctx, pgID, action, resourceType, resourceID); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		c.Invalidate(userID)
	}
	return err
}

// Invalidate removes cached permissions for a user.
func (c *Checker) Invalidate(userID uuid.UUID) {
	c.cache.Delete(userID)
}

// ---------------------------------------------------------------------------
// HTTP middleware
// ---------------------------------------------------------------------------

// RequireAuth rejects unauthenticated requests (401/redirect).
func (c *Checker) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.UserIDFromContext(r.Context()); !ok {
			deny(w, r, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Require returns middleware that checks Can(action, resourceType, nil).
// Use for route groups where a global permission is enough (e.g. "manage endpoint").
func (c *Checker) Require(action, resourceType string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := auth.UserIDFromContext(r.Context()); !ok {
				deny(w, r, http.StatusUnauthorized)
				return
			}
			if !c.Can(r.Context(), action, resourceType, nil) {
				deny(w, r, http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// actionCovers returns true if the granted action covers the requested one.
func actionCovers(granted, requested string) bool {
	if granted == ActionManage {
		return true
	}
	return granted == requested
}

func deny(w http.ResponseWriter, r *http.Request, status int) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		msg := "unauthorized"
		if status == http.StatusForbidden {
			msg = "forbidden"
		}
		http.Error(w, `{"error":"`+msg+`"}`, status)
		return
	}
	if status == http.StatusUnauthorized {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Error(w, "forbidden", http.StatusForbidden)
}
