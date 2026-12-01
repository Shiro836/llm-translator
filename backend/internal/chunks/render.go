// Package chunks renders translated_chunks (JSON) into reader HTML.
//
// A glossary chunk carries a snapshot of the published text plus a reference
// to the glossary entry/form it came from. Rendering never drops a chunk: the
// snapshot text is rendered as-is; the reference only decorates it (span with
// data-entry-id) so the reader can show a glossary popover. Legacy chunks
// without snapshot text resolve the form from the glossary entry.
package chunks

import (
	"encoding/json"
	"html/template"
	"log/slog"
	"strings"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

// Parse decodes the translated_chunks JSON column.
func Parse(raw json.RawMessage) ([]domain.Chunk, error) {
	var cs []domain.Chunk
	if err := json.Unmarshal(raw, &cs); err != nil {
		return nil, err
	}
	return cs, nil
}

// EntryIDs returns the distinct glossary entry IDs referenced by chunks.
func EntryIDs(cs []domain.Chunk) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	var ids []uuid.UUID
	for _, c := range cs {
		id, ok := entryID(c)
		if !ok {
			continue
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// PlainText flattens chunks to plain text.
func PlainText(cs []domain.Chunk, entries map[uuid.UUID]*domain.GlossaryEntry) string {
	var sb strings.Builder
	for _, c := range cs {
		sb.WriteString(Text(c, entries))
	}
	return sb.String()
}

// HTML renders chunks as <p> paragraphs; glossary chunks become
// <span class="gl" data-entry-id="…">text</span>. Paragraph breaks are
// newlines inside text chunks; a paragraph may span several chunks.
func HTML(cs []domain.Chunk, entries map[uuid.UUID]*domain.GlossaryEntry) template.HTML {
	var sb strings.Builder
	var para strings.Builder // current paragraph HTML
	flush := func() {
		if strings.TrimSpace(para.String()) != "" {
			sb.WriteString("<p>")
			sb.WriteString(strings.TrimSpace(para.String()))
			sb.WriteString("</p>\n")
		}
		para.Reset()
	}
	for _, c := range cs {
		text := Text(c, entries)
		if id, ok := entryID(c); ok {
			para.WriteString(`<span class="gl" data-entry-id="`)
			para.WriteString(id.String())
			para.WriteString(`">`)
			para.WriteString(template.HTMLEscapeString(text))
			para.WriteString(`</span>`)
			continue
		}
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			if i > 0 {
				flush()
			}
			para.WriteString(template.HTMLEscapeString(line))
		}
	}
	flush()
	return template.HTML(sb.String())
}

// TextToHTML converts plain text with newline-separated paragraphs to <p> blocks.
func TextToHTML(text string) template.HTML {
	return HTML([]domain.Chunk{{Text: text}}, nil)
}

// Text returns the display text of one chunk: the snapshot if present,
// otherwise the referenced glossary form. Never empty for a glossary chunk
// unless both the snapshot and the entry are missing.
func Text(c domain.Chunk, entries map[uuid.UUID]*domain.GlossaryEntry) string {
	if c.GlossaryEntryID == nil || c.Text != "" {
		return c.Text
	}
	id, ok := entryID(c)
	if !ok {
		return ""
	}
	entry := entries[id]
	if entry == nil {
		slog.Error("legacy glossary chunk without snapshot: entry not found", "id", id)
		return ""
	}
	idx := 0
	if c.FormIndex != nil {
		idx = *c.FormIndex
	}
	// §3.18: the form index is a case index into the declension of the number
	// the chunk asks for; a plural-only entry has no singular block at all.
	forms := entry.FormsFor(c.Plural)
	if idx < 0 || idx >= len(forms) {
		slog.Error("legacy glossary chunk without snapshot: form index out of range", "entry", entry.TermOriginal, "index", idx, "plural", c.Plural, "forms", len(forms))
		return entry.TermTranslated
	}
	return forms[idx]
}

func entryID(c domain.Chunk) (uuid.UUID, bool) {
	if c.GlossaryEntryID == nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(*c.GlossaryEntryID)
	if err != nil {
		slog.Error("invalid glossary entry ID in chunk", "id", *c.GlossaryEntryID)
		return uuid.Nil, false
	}
	return id, true
}
