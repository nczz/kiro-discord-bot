package bot

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/channel"
	L "github.com/nczz/kiro-discord-bot/locale"
)

func TestBuildModelPanelPaginatesLargeProvider(t *testing.T) {
	L.Load("en")
	models := make([]channel.ModelCatalogEntry, 0, 193)
	for i := range 193 {
		models = append(models, channel.ModelCatalogEntry{
			ID:          fmt.Sprintf("huggingface/model-%03d", i),
			Name:        fmt.Sprintf("Model %03d", i),
			Description: strings.Repeat("description ", 12),
			Group:       "provider:huggingface",
		})
	}
	state := &modelPanelState{Engine: "omp", CurrentID: models[0].ID, DefaultID: models[0].ID, Models: models, Group: "provider:huggingface"}
	content, components := buildModelPanel(state, "token", "")
	if !strings.Contains(content, "Page 1/8") || !strings.Contains(content, "193 matching") {
		t.Fatalf("panel content = %q", content)
	}
	menu := findModelSelect(t, components, "select")
	if len(menu.Options) != modelPageSize {
		t.Fatalf("model options = %d, want %d", len(menu.Options), modelPageSize)
	}
	for _, option := range menu.Options {
		if len([]rune(option.Label)) > 100 || len([]rune(option.Value)) > 100 || len([]rune(option.Description)) > 100 {
			t.Fatalf("option exceeds Discord limits: %+v", option)
		}
	}
	if findModelButton(t, components, "next").Disabled {
		t.Fatal("next button should be enabled")
	}
}

func TestBuildModelPanelPaginatesProviderGroups(t *testing.T) {
	L.Load("en")
	models := make([]channel.ModelCatalogEntry, 0, 27)
	for i := range 27 {
		models = append(models, channel.ModelCatalogEntry{ID: fmt.Sprintf("provider-%02d/model", i), Name: "Model", Group: fmt.Sprintf("provider:provider-%02d", i)})
	}
	state := &modelPanelState{Engine: "omp", Models: models, Group: models[0].Group}
	_, components := buildModelPanel(state, "token", "")
	menu := findModelSelect(t, components, "group")
	if len(menu.Options) != modelPageSize {
		t.Fatalf("group options = %d, want %d", len(menu.Options), modelPageSize)
	}
	if findModelButton(t, components, "gnext").Disabled {
		t.Fatal("next provider button should be enabled")
	}
}

func TestBuildModelPanelFiltersWithinSelectedProvider(t *testing.T) {
	L.Load("en")
	state := &modelPanelState{
		Engine: "omp",
		Group:  "provider:openai-codex",
		Query:  "terra",
		Models: []channel.ModelCatalogEntry{
			{ID: "openai-codex/gpt-sol", Name: "Sol", Group: "provider:openai-codex"},
			{ID: "openai-codex/gpt-terra", Name: "Terra", Group: "provider:openai-codex"},
			{ID: "kiro/gpt-terra", Name: "Terra", Group: "provider:kiro"},
		},
	}
	_, components := buildModelPanel(state, "token", "")
	menu := findModelSelect(t, components, "select")
	if len(menu.Options) != 1 || menu.Options[0].Label != "Terra" || menu.Options[0].Value != "m:1" {
		t.Fatalf("filtered options = %+v", menu.Options)
	}
}

func TestModelPanelInteractionBindsRequesterGuildAndTarget(t *testing.T) {
	state := &modelPanelState{RequesterID: "user-1", GuildID: "guild-1", TargetID: "thread-1"}
	if !modelPanelInteractionAllowed(state, "user-1", "guild-1", "thread-1") {
		t.Fatal("matching interaction should be allowed")
	}
	for _, tc := range []struct{ user, guild, target string }{
		{"user-2", "guild-1", "thread-1"},
		{"user-1", "guild-2", "thread-1"},
		{"user-1", "guild-1", "thread-2"},
	} {
		if modelPanelInteractionAllowed(state, tc.user, tc.guild, tc.target) {
			t.Fatalf("unexpected allowed interaction: %+v", tc)
		}
	}
}

func TestApplyModelPanelSelectionRejectsUninitializedAndStaleTargets(t *testing.T) {
	dataDir := t.TempDir()
	b := &Bot{manager: channel.NewManager(channel.ManagerConfig{
		DataDir: dataDir,
		Store:   mustSessionStore(t, dataDir),
	})}
	uninitialized := &modelPanelState{ChannelID: "channel", TargetID: "channel", Engine: "kiro", SelectedID: "model-a"}
	if err := b.applyModelPanelSelection(uninitialized); err != errModelChannelUninitialized {
		t.Fatalf("uninitialized error = %v", err)
	}

	if err := b.manager.SetCWD("channel", t.TempDir()); err != nil {
		t.Fatalf("SetCWD: %v", err)
	}
	stale := &modelPanelState{ChannelID: "channel", TargetID: "channel", Engine: "omp", SelectedID: "provider/model"}
	if err := b.applyModelPanelSelection(stale); err != errModelPanelStale {
		t.Fatalf("stale error = %v", err)
	}
}

func TestModelSwitchErrorLocalizesBusyState(t *testing.T) {
	L.Load("en")
	if got := modelSwitchError(channel.ErrSessionBusy); got != L.Get("model.busy") {
		t.Fatalf("busy error = %q", got)
	}
}

func TestPruneModelPanelStatesRemovesExpiredOnly(t *testing.T) {
	clearModelPanelTestStates()
	t.Cleanup(clearModelPanelTestStates)
	now := time.Now()
	modelPanelStates.Store("expired", &modelPanelState{Expires: now.Add(-time.Second)})
	modelPanelStates.Store("live", &modelPanelState{Expires: now.Add(time.Second)})
	pruneModelPanelStates(now)
	if _, ok := modelPanelStates.Load("expired"); ok {
		t.Fatal("expired state was retained")
	}
	if _, ok := modelPanelStates.Load("live"); !ok {
		t.Fatal("live state was removed")
	}
}

func clearModelPanelTestStates() {
	modelPanelStates.Range(func(key, _ any) bool {
		modelPanelStates.Delete(key)
		return true
	})
}

func findModelSelect(t *testing.T, components []discordgo.MessageComponent, action string) discordgo.SelectMenu {
	t.Helper()
	want := ":" + action
	for _, component := range components {
		row, ok := component.(discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, child := range row.Components {
			menu, ok := child.(discordgo.SelectMenu)
			if ok && strings.HasSuffix(menu.CustomID, want) {
				return menu
			}
		}
	}
	t.Fatalf("select %q not found", action)
	return discordgo.SelectMenu{}
}

func findModelButton(t *testing.T, components []discordgo.MessageComponent, action string) discordgo.Button {
	t.Helper()
	want := ":" + action
	for _, component := range components {
		row, ok := component.(discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, child := range row.Components {
			button, ok := child.(discordgo.Button)
			if ok && strings.HasSuffix(button.CustomID, want) {
				return button
			}
		}
	}
	t.Fatalf("button %q not found", action)
	return discordgo.Button{}
}
