package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/lang"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type EndpointService interface {
	Create(ctx context.Context, p *domain.CreateEndpointParams) (*domain.LLMEndpoint, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.LLMEndpoint, error)
	List(ctx context.Context) ([]*domain.LLMEndpoint, error)
	Update(ctx context.Context, id uuid.UUID, p *domain.UpdateEndpointParams) (*domain.LLMEndpoint, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type EndpointHandler struct {
	service EndpointService
	logger  *slog.Logger
}

func NewEndpointHandler(service EndpointService, logger *slog.Logger) *EndpointHandler {
	return &EndpointHandler{service: service, logger: logger}
}

func (h *EndpointHandler) Routes(r chi.Router) {
	r.Post("/", h.Create)
	r.Get("/", h.List)
	r.Get("/{id}", h.Get)
	r.Patch("/{id}", h.Update)
	r.Delete("/{id}", h.Delete)
	r.Post("/{id}/test", h.Test)
}

func (h *EndpointHandler) Create(w http.ResponseWriter, r *http.Request) {
	var p domain.CreateEndpointParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ep, err := h.service.Create(r.Context(), &p)
	if err != nil {
		h.logger.Error("create endpoint", "error", err)
		// Bad input is a 400, not a 500 (B-15).
		if errors.Is(err, domain.ErrValidation) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, ep)
}

func (h *EndpointHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	ep, err := h.service.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("get endpoint", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if ep == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, ep)
}

func (h *EndpointHandler) List(w http.ResponseWriter, r *http.Request) {
	eps, err := h.service.List(r.Context())
	if err != nil {
		h.logger.Error("list endpoints", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, eps)
}

func (h *EndpointHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	var p domain.UpdateEndpointParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ep, err := h.service.Update(r.Context(), id, &p)
	if err != nil {
		h.logger.Error("update endpoint", "error", err)
		if errors.Is(err, domain.ErrValidation) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if ep == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, ep)
}

func (h *EndpointHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	if err := h.service.Delete(r.Context(), id); err != nil {
		h.logger.Error("delete endpoint", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *EndpointHandler) Test(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	ep, err := h.service.GetByID(r.Context(), id)
	if err != nil || ep == nil {
		writeError(w, http.StatusNotFound, "endpoint not found")
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// The MT row does not speak the agent dialects (§3.12), so the agent
	// factory refuses it — ping it with the MT client instead (B-45).
	if ep.APIType == qwenMTAPIType {
		h.testQwenMT(w, r, ep)
		return
	}

	client, err := llmclient.FromEndpoint(ep)
	if err != nil {
		h.logger.Error("endpoint test", "endpoint", ep.Name, "error", err)
		fmt.Fprintf(w, `<div class="endpoint-test-result endpoint-test-result--fail">%s</div>`, err.Error())
		return
	}
	resp, err := client.Complete(r.Context(), &llmclient.Request{
		Input:           []llmclient.Item{llmclient.UserItem("Say hi in one word.")},
		MaxOutputTokens: ep.MaxOutputTokens,
	})

	if err != nil {
		fmt.Fprintf(w, `<div class="endpoint-test-result endpoint-test-result--fail">%s</div>`, err.Error())
		return
	}

	fmt.Fprintf(w, `<div class="endpoint-test-result endpoint-test-result--ok">OK — %s replied: "%s" (%d tokens)</div>`,
		ep.ModelName, resp.Text, resp.Usage.TotalTokens)
}

// testQwenMT pings a Qwen-MT endpoint the only way it can be pinged: with a
// one-word translation. The output limit is the endpoint's own (§3.7) — the MT
// client refuses to run without it.
func (h *EndpointHandler) testQwenMT(w http.ResponseWriter, r *http.Request, ep *domain.LLMEndpoint) {
	client := llmclient.NewQwenMT(ep.BaseURL, ep.APIKey, ep.ModelName)
	res, err := client.Translate(r.Context(), &llmclient.QwenMTRequest{
		Text:       "你好",
		SourceLang: lang.ZH,
		TargetLang: lang.RU,
		MaxTokens:  ep.MaxOutputTokens,
	})
	if err != nil {
		h.logger.Error("endpoint test (qwen-mt)", "endpoint", ep.Name, "error", err)
		fmt.Fprintf(w, `<div class="endpoint-test-result endpoint-test-result--fail">%s</div>`, err.Error())
		return
	}

	fmt.Fprintf(w, `<div class="endpoint-test-result endpoint-test-result--ok">OK — %s translated 你好 as "%s" (%d tokens)</div>`,
		ep.ModelName, strings.TrimSpace(res.Text), res.Usage.TotalTokens)
}
