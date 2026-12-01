package service

import (
	"context"

	"github.com/google/uuid"
)

// cachedUserRepo decorates UserRepo so that any method mutating group
// membership or permissions also invalidates the RBAC cache for the user.
// Callers use the decorated repo just like the plain one — no need to
// remember to invalidate.
//
// When adding a new UserRepo method that changes group membership or
// permissions, add an override here that invalidates after success.
type cachedUserRepo struct {
	UserRepo
	perms PermCache
}

// NewCachedUserRepo wraps a UserRepo with cache-invalidation on group mutations.
func NewCachedUserRepo(repo UserRepo, perms PermCache) UserRepo {
	return &cachedUserRepo{UserRepo: repo, perms: perms}
}

func (r *cachedUserRepo) AddToGroup(ctx context.Context, userID, groupID uuid.UUID) error {
	if err := r.UserRepo.AddToGroup(ctx, userID, groupID); err != nil {
		return err
	}
	r.perms.Invalidate(userID)
	return nil
}
