package domain

import "errors"

// ErrValidation marks bad caller input — a missing/unknown field or a
// referenced row that does not exist. Wrap validation failures with %w so
// handlers can answer 400 instead of 500 (`errors.Is(err, ErrValidation)`).
var ErrValidation = errors.New("validation")

// ErrReferenced marks a delete refused because published content still points
// at the row. Glossary entries referenced by a translated chapter's chunks can
// only be removed after those chapters are re-rendered (PLANS §3.5).
var ErrReferenced = errors.New("referenced")
