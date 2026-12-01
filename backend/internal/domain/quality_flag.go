package domain

// Quality-flag vocabulary (§3.14). Deliberately small and explicit: a flag is
// a machine-readable verdict a check produced, never free-form prose. The
// evidence goes into Detail.
const (
	// QualityFlagUnfinished — the translation ends before the original does
	// (aligner.CheckCut ending comparison).
	QualityFlagUnfinished = "unfinished"
	// QualityFlagSummarised — the translation does not cover the original's
	// paragraphs / length (internal/quality, the same code as the publish gate).
	QualityFlagSummarised = "summarised"
	// QualityFlagCut — the translation SITE truncated the source text and the
	// chapter was imported anyway (§3.9's import preview verdict, persisted
	// instead of thrown away).
	QualityFlagCut = "cut"
)

// QualityFlag is one verdict with the evidence that produced it. Stored as a
// JSONB array on translated_chapters.quality_flags, so a flag is indexable
// (`quality_flags @> '[{"flag":"cut"}]'`) and still carries its reason.
type QualityFlag struct {
	Flag   string `json:"flag"`
	Detail string `json:"detail"`
}

// ValidQualityFlag reports whether s is a known flag name.
func ValidQualityFlag(s string) bool {
	return s == QualityFlagUnfinished || s == QualityFlagSummarised || s == QualityFlagCut
}
