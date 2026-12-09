package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/upstream"
)

type catalog struct {
	mu        sync.RWMutex
	refresh   sync.Mutex
	Data      []byte    `json:"-"`
	Updated   time.Time `json:"updated"`
	LastError string    `json:"last_error,omitempty"`
	Source    string    `json:"source"`
}

func (g *Gateway) initModels() {
	defaultModel, _ := g.cfg.ResolveModel("")
	data, _ := json.Marshal(map[string]any{"object": "list", "data": []any{map[string]any{"id": defaultModel, "object": "model", "owned_by": "opencrabs", "created": 0}}})
	g.models.Data = data
	g.models.Source = "fallback"
	var cache struct {
		BaseURL string
		Data    json.RawMessage
		Updated time.Time
	}
	if raw, err := os.ReadFile(filepath.Join(g.cfg.DataDir, "models.json")); err == nil && json.Unmarshal(raw, &cache) == nil && cache.BaseURL == g.cfg.BaseURL && validModels(cache.Data) == nil {
		g.models.Data = cache.Data
		g.models.Updated = cache.Updated
		g.models.Source = "cache"
	}
}

func validModels(raw []byte) error {
	var list struct {
		Object string `json:"object"`
		Data   []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &list) != nil || list.Object != "list" || len(list.Data) == 0 {
		return errors.New("upstream returned an empty or invalid model catalog")
	}
	for _, m := range list.Data {
		if m.ID == "" {
			return errors.New("upstream model has no ID")
		}
	}
	return nil
}

func (g *Gateway) RefreshModels(ctx context.Context) error {
	g.models.refresh.Lock()
	defer g.models.refresh.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := g.up.Do(ctx, http.MethodGet, "/models", nil)
	var raw []byte
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			err = fmt.Errorf("model discovery returned HTTP %d", resp.StatusCode)
		} else {
			raw, err = upstream.ReadLimited(resp.Body, 2<<20)
			if err == nil {
				err = validModels(raw)
			}
		}
	}
	g.models.mu.Lock()
	defer g.models.mu.Unlock()
	if err != nil {
		g.models.LastError = err.Error()
		if !g.models.Updated.IsZero() {
			g.models.Source = "cache"
		}
		return err
	}
	g.models.Data = raw
	g.models.Updated = time.Now()
	g.models.LastError = ""
	g.models.Source = "live"
	cache, _ := json.Marshal(struct {
		BaseURL string
		Data    json.RawMessage
		Updated time.Time
	}{g.cfg.BaseURL, raw, g.models.Updated})
	if err = config.WritePrivate(filepath.Join(g.cfg.DataDir, "models.json"), cache); err != nil {
		g.models.LastError = "model cache could not be saved"
	}
	return nil
}

func (g *Gateway) PollModels(ctx context.Context) {
	_ = g.RefreshModels(ctx)
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = g.RefreshModels(ctx)
		}
	}
}
