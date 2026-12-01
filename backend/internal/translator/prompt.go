package translator

// AppendOverride appends a user-provided override as an additional instructions section.
func AppendOverride(base string, override *string) string {
	if override == nil || *override == "" {
		return base
	}
	return base + "\n\n## Additional Instructions\n\n" + *override
}
