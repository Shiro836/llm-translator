package translator

import "github.com/forsen/llm_translator/internal/domain"

// Flow names — stored as text in translated_books.flow. The ids themselves
// live in domain so the service layer can validate them without importing the
// translator (B-16); these are aliases.
const (
	FlowAgent  = domain.FlowAgent  // agent translates with tools, publishes via publish_chapter
	FlowHybrid = domain.FlowHybrid // agent preps glossary → translation endpoint translates → agent annotates glossary
)

// AllFlows returns all registered flow names for UI dropdowns.
func AllFlows() []FlowInfo {
	return []FlowInfo{
		{ID: FlowAgent, Name: "Agent", Description: "Agent translates with tools"},
		{ID: FlowHybrid, Name: "Hybrid", Description: "Glossary → Translation → Annotation"},
	}
}

type FlowInfo struct {
	ID          string
	Name        string
	Description string
}
