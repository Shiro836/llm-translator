package events

// Topics — coarse-grained channels for Watermill pub/sub.
const (
	TopicJobs      = "jobs"
	TopicOriginals = "originals"
)

// Event types.
const (
	JobStatusChanged = "job.status_changed"
	JobProgress      = "job.progress"

	CoverDownloaded = "original.cover_updated"
	ChapterFetched  = "original.chapter_fetched"
)

// Event is the envelope published through the bus.
// Scope is used for filtering on the SSE side.
// UserID, if set, restricts delivery to that user only.
type Event struct {
	Type   string            `json:"type"`
	Scope  map[string]string `json:"scope,omitempty"`
	UserID string            `json:"user_id,omitempty"`
	Data   any               `json:"data,omitempty"`
}
