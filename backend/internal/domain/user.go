package domain

import (
	"time"

	"github.com/google/uuid"
)

type User struct {
	ID              uuid.UUID `json:"id"`
	Username        string    `json:"username"`
	Email           *string   `json:"email,omitempty"`
	AvatarURL       *string   `json:"avatar_url,omitempty"`
	PersonalGroupID uuid.UUID `json:"personal_group_id"`
	CreatedAt       time.Time `json:"created_at"`
}
