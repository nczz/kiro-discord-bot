package channel

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"

	"github.com/nczz/kiro-discord-bot/acp"
)

// ModelCatalogSource identifies the runtime source that advertised a model list.
type ModelCatalogSource string

const (
	ModelCatalogSourceActiveSession ModelCatalogSource = "active_session"
	ModelCatalogSourceKiroCLI       ModelCatalogSource = "kiro_cli"
	ModelCatalogSourceACPProbe      ModelCatalogSource = "acp_probe"
)

// ModelCatalogEntry is a structured, Discord-safe model catalog item. Optional
// commercial metadata is populated only when the engine reports it directly.
type ModelCatalogEntry struct {
	ID                  string
	Name                string
	Description         string
	Group               string
	ContextWindowTokens int
	RateMultiplier      float64
	RateUnit            string
}

// ModelCatalog describes the effective model choices for one Discord target.
type ModelCatalog struct {
	Engine    string
	CurrentID string
	DefaultID string
	Source    ModelCatalogSource
	Models    []ModelCatalogEntry
}

// ChannelModelCatalog returns the effective model catalog for one channel.
func (m *Manager) ChannelModelCatalog(channelID string) (ModelCatalog, error) {
	dialect, binary := m.engineForChannel(channelID)
	catalog := ModelCatalog{Engine: dialect.String()}

	m.mu.Lock()
	agent, active := m.agents[channelID]
	m.mu.Unlock()
	if active && agent != nil && agent.IsAlive() {
		if models := agent.AvailableModels(); len(models) > 0 {
			catalog.CurrentID = strings.TrimSpace(agent.CurrentModelID())
			catalog.Source = ModelCatalogSourceActiveSession
			catalog.Models = modelCatalogEntries(dialect, models)
			if dialect == acp.DialectKiro {
				if rich, defaultID, err := m.cliModelCatalog(); err == nil {
					catalog.DefaultID = defaultID
					catalog.Models = mergeModelCatalogMetadata(catalog.Models, rich)
				}
			}
			return catalog, nil
		}
	}

	if dialect == acp.DialectKiro {
		models, defaultID, err := m.cliModelCatalog()
		if err != nil {
			return ModelCatalog{}, err
		}
		catalog.CurrentID = defaultID
		if sess, ok := m.getChannelSession(channelID); ok && strings.TrimSpace(sess.Model) != "" {
			catalog.CurrentID = strings.TrimSpace(sess.Model)
		} else if strings.TrimSpace(m.defaultModel) != "" {
			catalog.CurrentID = strings.TrimSpace(m.defaultModel)
		}
		catalog.DefaultID = defaultID
		catalog.Source = ModelCatalogSourceKiroCLI
		catalog.Models = models
		return catalog, nil
	}

	cwd, currentID, err := m.channelModelListContext(channelID)
	if err != nil {
		return ModelCatalog{}, err
	}
	catalog.CurrentID = currentID
	models, agentCurrentID, err := m.modelsFromOneShotAgent(modelListAgentName("model-list", channelID), dialect, binary, cwd)
	if err != nil {
		return ModelCatalog{}, err
	}
	if catalog.CurrentID == "" {
		catalog.CurrentID = agentCurrentID
	}
	catalog.DefaultID = agentCurrentID
	catalog.Source = ModelCatalogSourceACPProbe
	catalog.Models = modelCatalogEntries(dialect, models)
	return catalog, nil
}

// ThreadModelCatalog returns the effective model catalog for one thread.
func (m *Manager) ThreadModelCatalog(threadID, parentChannelID string) (ModelCatalog, error) {
	dialect, binary := m.engineForThread(threadID, parentChannelID)
	catalog := ModelCatalog{Engine: dialect.String()}

	m.mu.Lock()
	entry, active := m.threadAgents[threadID]
	m.mu.Unlock()
	if active && entry != nil && entry.agent != nil && entry.agent.IsAlive() {
		if models := entry.agent.AvailableModels(); len(models) > 0 {
			catalog.CurrentID = strings.TrimSpace(entry.agent.CurrentModelID())
			catalog.Source = ModelCatalogSourceActiveSession
			catalog.Models = modelCatalogEntries(dialect, models)
			if dialect == acp.DialectKiro {
				if rich, defaultID, err := m.cliModelCatalog(); err == nil {
					catalog.DefaultID = defaultID
					catalog.Models = mergeModelCatalogMetadata(catalog.Models, rich)
				}
			}
			return catalog, nil
		}
	}

	if dialect == acp.DialectKiro {
		models, defaultID, err := m.cliModelCatalog()
		if err != nil {
			return ModelCatalog{}, err
		}
		catalog.CurrentID = defaultID
		if sess, ok := m.getThreadSession(threadID); ok && strings.TrimSpace(sess.Model) != "" {
			catalog.CurrentID = strings.TrimSpace(sess.Model)
		} else if sess, ok := m.getChannelSession(parentChannelID); ok && strings.TrimSpace(sess.Model) != "" {
			catalog.CurrentID = strings.TrimSpace(sess.Model)
		} else if strings.TrimSpace(m.defaultModel) != "" {
			catalog.CurrentID = strings.TrimSpace(m.defaultModel)
		}
		catalog.DefaultID = defaultID
		catalog.Source = ModelCatalogSourceKiroCLI
		catalog.Models = models
		return catalog, nil
	}

	cwd, currentID, err := m.threadModelListContext(threadID, parentChannelID)
	if err != nil {
		return ModelCatalog{}, err
	}
	catalog.CurrentID = currentID
	models, agentCurrentID, err := m.modelsFromOneShotAgent(modelListAgentName("thread-model-list", threadID), dialect, binary, cwd)
	if err != nil {
		return ModelCatalog{}, err
	}
	if catalog.CurrentID == "" {
		catalog.CurrentID = agentCurrentID
	}
	catalog.DefaultID = agentCurrentID
	catalog.Source = ModelCatalogSourceACPProbe
	catalog.Models = modelCatalogEntries(dialect, models)
	return catalog, nil
}

func (m *Manager) cliModelCatalog() ([]ModelCatalogEntry, string, error) {
	out, err := exec.Command(m.kiroCLI, "chat", "--list-models", "-f", "json").Output()
	if err != nil {
		return nil, "", fmt.Errorf("list models: %w", err)
	}
	var result struct {
		Models []struct {
			Name          string  `json:"model_name"`
			ID            string  `json:"model_id"`
			Description   string  `json:"description"`
			ContextWindow int     `json:"context_window_tokens"`
			Rate          float64 `json:"rate_multiplier"`
			Unit          string  `json:"rate_unit"`
		} `json:"models"`
		Default string `json:"default_model"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, "", fmt.Errorf("parse models: %w", err)
	}
	models := make([]ModelCatalogEntry, 0, len(result.Models))
	for _, model := range result.Models {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			continue
		}
		models = append(models, ModelCatalogEntry{
			ID:                  id,
			Name:                strings.TrimSpace(model.Name),
			Description:         strings.TrimSpace(model.Description),
			Group:               modelCatalogGroup(acp.DialectKiro, id),
			ContextWindowTokens: model.ContextWindow,
			RateMultiplier:      model.Rate,
			RateUnit:            strings.TrimSpace(model.Unit),
		})
	}
	return models, strings.TrimSpace(result.Default), nil
}

func modelCatalogEntries(dialect acp.Dialect, models []acp.ModelEntry) []ModelCatalogEntry {
	out := make([]ModelCatalogEntry, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, model := range models {
		id := strings.TrimSpace(model.ModelID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, ModelCatalogEntry{
			ID:          id,
			Name:        strings.TrimSpace(model.Name),
			Description: strings.TrimSpace(model.Description),
			Group:       modelCatalogGroup(dialect, id),
		})
	}
	return out
}

func modelCatalogGroup(dialect acp.Dialect, modelID string) string {
	modelID = strings.TrimSpace(modelID)
	if dialect == acp.DialectOmp {
		if provider, _, ok := strings.Cut(modelID, "/"); ok && provider != "" {
			return "provider:" + provider
		}
		return "provider:other"
	}
	lower := strings.ToLower(modelID)
	switch {
	case lower == "auto":
		return "auto"
	case strings.HasPrefix(lower, "claude-"):
		return "anthropic"
	case strings.HasPrefix(lower, "gpt-"):
		return "openai"
	default:
		return "other"
	}
}

func mergeModelCatalogMetadata(available, rich []ModelCatalogEntry) []ModelCatalogEntry {
	byID := make(map[string]ModelCatalogEntry, len(rich))
	for _, model := range rich {
		byID[model.ID] = model
	}
	out := make([]ModelCatalogEntry, 0, len(available))
	for _, model := range available {
		metadata, ok := byID[model.ID]
		if !ok {
			out = append(out, model)
			continue
		}
		if model.Name != "" {
			metadata.Name = model.Name
		}
		if model.Description != "" {
			metadata.Description = model.Description
		}
		out = append(out, metadata)
	}
	return out
}
