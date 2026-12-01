package server

import "github.com/forsen/llm_translator/internal/translator"

// validFlow reports whether id is a registered translation flow. No fallback:
// the create-translation form must send an explicit, known flow (B-14).
func validFlow(id string) bool {
	for _, f := range translator.AllFlows() {
		if f.ID == id {
			return true
		}
	}
	return false
}
