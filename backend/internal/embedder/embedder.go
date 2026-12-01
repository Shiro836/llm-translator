package embedder

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/knights-analytics/hugot"
	"github.com/knights-analytics/hugot/pipelines"
	"github.com/pgvector/pgvector-go"
)

const (
	modelID  = "sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2"
	modelDir = "models"
)

// EmbedFunc generates a 384-dim embedding vector for text.
type EmbedFunc func(text string) (pgvector.Vector, error)

// Embedder wraps a hugot feature extraction pipeline.
type Embedder struct {
	session  *hugot.Session
	pipeline *pipelines.FeatureExtractionPipeline
}

// New creates an Embedder, downloading the model if needed.
func New() (*Embedder, error) {
	session, err := hugot.NewORTSession()
	if err != nil {
		return nil, fmt.Errorf("ONNX runtime: %w", err)
	}

	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		session.Destroy()
		return nil, fmt.Errorf("create models dir: %w", err)
	}

	expectedPath := filepath.Join(modelDir, "paraphrase-multilingual-MiniLM-L12-v2")
	if _, err := os.Stat(expectedPath); os.IsNotExist(err) {
		slog.Info("downloading embedding model", "model", modelID)
		opts := hugot.NewDownloadOptions()
		opts.OnnxFilePath = "onnx/model.onnx"
		downloadedPath, err := hugot.DownloadModel(modelID, modelDir, opts)
		if err != nil {
			session.Destroy()
			return nil, fmt.Errorf("download model: %w", err)
		}
		expectedPath = downloadedPath
		slog.Info("model downloaded", "path", expectedPath)
	} else {
		slog.Info("using cached embedding model", "path", expectedPath)
	}

	config := hugot.FeatureExtractionConfig{
		ModelPath: expectedPath,
		Name:      "glossary-embedder",
	}
	pipeline, err := hugot.NewPipeline(session, config)
	if err != nil {
		session.Destroy()
		return nil, fmt.Errorf("create pipeline: %w", err)
	}

	return &Embedder{
		session:  session,
		pipeline: pipeline,
	}, nil
}

// Embed generates a 384-dim embedding vector for the given text.
func (e *Embedder) Embed(text string) (pgvector.Vector, error) {
	result, err := e.pipeline.RunPipeline([]string{text})
	if err != nil {
		return pgvector.Vector{}, fmt.Errorf("run pipeline: %w", err)
	}
	if len(result.Embeddings) == 0 {
		return pgvector.Vector{}, fmt.Errorf("empty embedding result")
	}
	return pgvector.NewVector(result.Embeddings[0]), nil
}

// Close releases ONNX runtime resources.
func (e *Embedder) Close() error {
	return e.session.Destroy()
}
