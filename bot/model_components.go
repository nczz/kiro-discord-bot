package bot

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/google/uuid"
	"github.com/nczz/kiro-discord-bot/channel"
	"github.com/nczz/kiro-discord-bot/internal/secrets"
	L "github.com/nczz/kiro-discord-bot/locale"
)

const (
	modelCustomPrefix = "modelui"
	modelPageSize     = 25
	modelStateTTL     = 15 * time.Minute
)

type modelPanelState struct {
	mu          sync.Mutex
	RequesterID string
	GuildID     string
	ChannelID   string
	TargetID    string
	InThread    bool
	Engine      string
	CurrentID   string
	DefaultID   string
	Source      channel.ModelCatalogSource
	Models      []channel.ModelCatalogEntry
	Group       string
	GroupPage   int
	ModelPage   int
	Query       string
	SelectedID  string
	Expires     time.Time
}

type indexedModel struct {
	Index int
	Model channel.ModelCatalogEntry
}

var modelPanelStates sync.Map

func pruneModelPanelStates(now time.Time) {
	modelPanelStates.Range(func(key, value any) bool {
		state, ok := value.(*modelPanelState)
		if !ok {
			modelPanelStates.Delete(key)
			return true
		}
		state.mu.Lock()
		expired := now.After(state.Expires)
		state.mu.Unlock()
		if expired {
			modelPanelStates.Delete(key)
		}
		return true
	})
}

func (b *Bot) openModelPanel(ctx cmdCtx) {
	catalog, err := b.modelCatalog(ctx.targetID, ctx.channelID, ctx.inThread)
	if err != nil {
		ctx.sendReply(commandError(err))
		return
	}
	pruneModelPanelStates(time.Now())
	state := &modelPanelState{
		RequesterID: ctx.userID,
		GuildID:     ctx.guildID,
		ChannelID:   ctx.channelID,
		TargetID:    ctx.targetID,
		InThread:    ctx.inThread,
		Expires:     time.Now().Add(modelStateTTL),
	}
	applyModelCatalogToState(state, catalog, false)
	token := strings.ReplaceAll(uuid.NewString(), "-", "")
	modelPanelStates.Store(token, state)
	content, components := buildModelPanel(state, token, "")
	ctx.sendReplyWithComponents(content, components, map[string]any{
		"ephemeral":      true,
		"has_components": true,
		"model_ui":       "panel",
		"model_count":    len(state.Models),
		"engine":         state.Engine,
	})
}

func (b *Bot) modelCatalog(targetID, parentChannelID string, inThread bool) (channel.ModelCatalog, error) {
	if inThread {
		return b.manager.ThreadModelCatalog(targetID, parentChannelID)
	}
	return b.manager.ChannelModelCatalog(parentChannelID)
}

func applyModelCatalogToState(state *modelPanelState, catalog channel.ModelCatalog, preserveSelection bool) {
	selected := ""
	if preserveSelection {
		selected = state.SelectedID
	}
	state.Engine = catalog.Engine
	state.CurrentID = catalog.CurrentID
	state.DefaultID = catalog.DefaultID
	state.Source = catalog.Source
	state.Models = append([]channel.ModelCatalogEntry(nil), catalog.Models...)
	state.SelectedID = ""
	if selected != "" && modelCatalogContains(state.Models, selected) {
		state.SelectedID = selected
	}
	groups := modelPanelGroups(state.Models)
	if !modelContainsString(groups, state.Group) {
		state.Group = modelGroupForCurrent(state.Models, state.CurrentID)
		if state.Group == "" && len(groups) > 0 {
			state.Group = groups[0]
		}
	}
	state.GroupPage = pageContainingString(groups, state.Group, modelPageSize)
	state.ModelPage = 0
	state.Expires = time.Now().Add(modelStateTTL)
}

func buildModelPanel(state *modelPanelState, token, prefix string) (string, []discordgo.MessageComponent) {
	var content strings.Builder
	if strings.TrimSpace(prefix) != "" {
		content.WriteString(prefix)
		content.WriteString("\n\n")
	}
	current := state.CurrentID
	if current == "" {
		current = L.Get("model.ui.agent_default")
	}
	content.WriteString(L.Getf("model.ui.header", state.Engine, current, len(state.Models)))
	content.WriteString("\n")
	content.WriteString(L.Getf("model.ui.source", modelCatalogSourceLabel(state.Source)))
	if state.Group != "" {
		content.WriteString("\n")
		content.WriteString(L.Getf("model.ui.group", modelGroupLabel(state.Engine, state.Group)))
	}
	if state.Query != "" {
		content.WriteString("\n")
		content.WriteString(L.Getf("model.ui.search", state.Query))
	}
	if state.SelectedID != "" {
		content.WriteString("\n\n")
		content.WriteString(L.Getf("model.ui.pending", state.SelectedID))
		if state.SelectedID != state.CurrentID {
			content.WriteString("\n")
			content.WriteString(L.Get("model.ui.apply_hint"))
		}
	}

	groups := modelPanelGroups(state.Models)
	components := make([]discordgo.MessageComponent, 0, 4)
	groupPages := pageCount(len(groups), modelPageSize)
	if len(groups) > 1 {
		state.GroupPage = normalizePage(state.GroupPage, groupPages)
		start, end := pageBounds(len(groups), state.GroupPage, modelPageSize)
		options := make([]discordgo.SelectMenuOption, 0, end-start)
		for idx := start; idx < end; idx++ {
			group := groups[idx]
			options = append(options, discordgo.SelectMenuOption{
				Label:   truncateDiscordComponentText(modelGroupLabel(state.Engine, group), 100),
				Value:   "g:" + strconv.Itoa(idx),
				Default: group == state.Group,
			})
		}
		components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.SelectMenu{
				MenuType:    discordgo.StringSelectMenu,
				CustomID:    modelComponentID(token, "group"),
				Placeholder: L.Get("model.ui.group_placeholder"),
				MaxValues:   1,
				Options:     options,
			},
		}})
	}

	models := modelPanelModels(state)
	modelPages := pageCount(len(models), modelPageSize)
	state.ModelPage = normalizePage(state.ModelPage, modelPages)
	start, end := pageBounds(len(models), state.ModelPage, modelPageSize)
	if len(models) > 0 {
		options := make([]discordgo.SelectMenuOption, 0, end-start)
		for _, indexed := range models[start:end] {
			model := indexed.Model
			label := model.Name
			if label == "" {
				label = model.ID
			}
			options = append(options, discordgo.SelectMenuOption{
				Label:       truncateDiscordComponentText(label, 100),
				Value:       "m:" + strconv.Itoa(indexed.Index),
				Description: truncateDiscordComponentText(modelOptionDescription(model), 100),
				Default:     model.ID == selectedOrCurrentModel(state),
			})
		}
		components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.SelectMenu{
				MenuType:    discordgo.StringSelectMenu,
				CustomID:    modelComponentID(token, "select"),
				Placeholder: L.Get("model.ui.model_placeholder"),
				MaxValues:   1,
				Options:     options,
			},
		}})
		content.WriteString("\n")
		content.WriteString(L.Getf("model.ui.page", state.ModelPage+1, modelPages, len(models)))
	} else {
		content.WriteString("\n\n")
		content.WriteString(L.Get("model.ui.empty"))
	}

	navigation := make([]discordgo.MessageComponent, 0, 5)
	if groupPages > 1 {
		navigation = append(navigation,
			discordgo.Button{Label: L.Get("model.ui.group_prev"), Style: discordgo.SecondaryButton, CustomID: modelComponentID(token, "gprev"), Disabled: state.GroupPage <= 0},
			discordgo.Button{Label: L.Get("model.ui.group_next"), Style: discordgo.SecondaryButton, CustomID: modelComponentID(token, "gnext"), Disabled: state.GroupPage >= groupPages-1},
		)
	}
	if modelPages > 1 {
		navigation = append(navigation,
			discordgo.Button{Label: L.Get("model.ui.prev"), Style: discordgo.SecondaryButton, CustomID: modelComponentID(token, "prev"), Disabled: state.ModelPage <= 0},
			discordgo.Button{Label: L.Get("model.ui.next"), Style: discordgo.SecondaryButton, CustomID: modelComponentID(token, "next"), Disabled: state.ModelPage >= modelPages-1},
		)
	}
	navigation = append(navigation, discordgo.Button{Label: L.Get("model.ui.search_btn"), Style: discordgo.SecondaryButton, CustomID: modelComponentID(token, "search")})
	components = append(components, discordgo.ActionsRow{Components: navigation})

	applyDisabled := state.SelectedID == "" || state.SelectedID == state.CurrentID
	components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: L.Get("model.ui.refresh"), Style: discordgo.SecondaryButton, CustomID: modelComponentID(token, "refresh")},
		discordgo.Button{Label: L.Get("model.ui.apply"), Style: discordgo.PrimaryButton, CustomID: modelComponentID(token, "apply"), Disabled: applyDisabled},
		discordgo.Button{Label: L.Get("model.ui.close"), Style: discordgo.SecondaryButton, CustomID: modelComponentID(token, "close")},
	}})
	return content.String(), components
}

func (b *Bot) handleModelComponent(ds *discordgo.Session, i *discordgo.InteractionCreate) {
	parts := strings.Split(i.MessageComponentData().CustomID, ":")
	if len(parts) != 3 || parts[0] != modelCustomPrefix {
		return
	}
	token, action := parts[1], parts[2]
	state, ok := loadModelPanelState(token)
	if !ok {
		respondInteractionEphemeral(ds, i, L.Get("model.ui.expired"))
		return
	}
	requester, _ := interactionUser(i)
	state.mu.Lock()
	defer state.mu.Unlock()
	if !modelPanelInteractionAllowed(state, requester, i.GuildID, i.ChannelID) {
		respondInteractionEphemeral(ds, i, L.Get("model.ui.not_owner"))
		return
	}
	if time.Now().After(state.Expires) {
		modelPanelStates.Delete(token)
		respondInteractionEphemeral(ds, i, L.Get("model.ui.expired"))
		return
	}
	state.Expires = time.Now().Add(modelStateTTL)

	auditCtx := ctxForAudit(state.ChannelID, state.TargetID, state.InThread, state.GuildID, requester, "")
	auditCtx.interactionID = i.ID
	b.recordCommandInvoked(auditCtx, "model-panel", "component", action, i.ID)
	completionStatus := "completed"
	completionError := ""
	defer func() {
		b.recordCommandCompleted(auditCtx, "model-panel", "component", completionStatus, completionError)
	}()

	data := i.MessageComponentData()
	switch action {
	case "group":
		groups := modelPanelGroups(state.Models)
		idx, valid := selectedPanelIndex(data.Values, "g:", len(groups))
		if !valid {
			respondInteractionEphemeral(ds, i, L.Get("model.ui.expired"))
			return
		}
		state.Group = groups[idx]
		state.GroupPage = pageContainingString(groups, state.Group, modelPageSize)
		state.ModelPage = 0
		state.Query = ""
		b.updateModelPanelInteraction(ds, i, auditCtx, state, token, "")
	case "select":
		idx, valid := selectedPanelIndex(data.Values, "m:", len(state.Models))
		if !valid {
			respondInteractionEphemeral(ds, i, L.Get("model.ui.expired"))
			return
		}
		state.SelectedID = state.Models[idx].ID
		b.updateModelPanelInteraction(ds, i, auditCtx, state, token, "")
	case "gprev", "gnext":
		groups := modelPanelGroups(state.Models)
		if action == "gprev" {
			state.GroupPage--
		} else {
			state.GroupPage++
		}
		state.GroupPage = normalizePage(state.GroupPage, pageCount(len(groups), modelPageSize))
		start, _ := pageBounds(len(groups), state.GroupPage, modelPageSize)
		if len(groups) > 0 {
			state.Group = groups[start]
		}
		state.ModelPage = 0
		state.Query = ""
		b.updateModelPanelInteraction(ds, i, auditCtx, state, token, "")
	case "prev":
		state.ModelPage--
		b.updateModelPanelInteraction(ds, i, auditCtx, state, token, "")
	case "next":
		state.ModelPage++
		b.updateModelPanelInteraction(ds, i, auditCtx, state, token, "")
	case "search":
		b.openModelSearchModal(ds, i, token, state.Query)
	case "refresh":
		if !b.deferModelPanelUpdate(ds, i, auditCtx, action) {
			completionStatus, completionError = "error", "defer_failed"
			return
		}
		catalog, err := b.modelCatalog(state.TargetID, state.ChannelID, state.InThread)
		if err != nil {
			completionStatus, completionError = "error", "catalog_refresh_failed"
			b.editDeferredModelPanel(ds, i, auditCtx, state, token, commandError(err))
			return
		}
		applyModelCatalogToState(state, catalog, true)
		b.editDeferredModelPanel(ds, i, auditCtx, state, token, L.Get("model.ui.refreshed"))
	case "apply":
		if !b.deferModelPanelUpdate(ds, i, auditCtx, action) {
			completionStatus, completionError = "error", "defer_failed"
			return
		}
		if err := b.applyModelPanelSelection(state); err != nil {
			completionStatus, completionError = "error", modelPanelErrorCode(err)
			b.editDeferredModelPanel(ds, i, auditCtx, state, token, modelSwitchError(err))
			return
		}
		catalog, err := b.modelCatalog(state.TargetID, state.ChannelID, state.InThread)
		if err != nil {
			completionStatus, completionError = "error", "catalog_refresh_failed"
			b.editDeferredModelPanel(ds, i, auditCtx, state, token, commandError(err))
			return
		}
		selected := state.SelectedID
		applyModelCatalogToState(state, catalog, false)
		b.editDeferredModelPanel(ds, i, auditCtx, state, token, L.Getf("model.ui.applied", selected))
	case "close":
		modelPanelStates.Delete(token)
		content := L.Get("model.ui.closed")
		err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage, Data: &discordgo.InteractionResponseData{Content: content, Components: []discordgo.MessageComponent{}, AllowedMentions: &discordgo.MessageAllowedMentions{}}})
		b.recordInteractionResponseDelivery(auditCtx, "model-panel", "closed", content, discordgo.InteractionResponseUpdateMessage, map[string]any{"ephemeral": true}, err)
	}
}

func (b *Bot) handleModelSearchModal(ds *discordgo.Session, i *discordgo.InteractionCreate) {
	parts := strings.Split(i.ModalSubmitData().CustomID, ":")
	if len(parts) != 3 || parts[0] != modelCustomPrefix || parts[2] != "searchmodal" {
		return
	}
	token := parts[1]
	state, ok := loadModelPanelState(token)
	if !ok {
		respondInteractionEphemeral(ds, i, L.Get("model.ui.expired"))
		return
	}
	requester, _ := interactionUser(i)
	state.mu.Lock()
	defer state.mu.Unlock()
	if !modelPanelInteractionAllowed(state, requester, i.GuildID, i.ChannelID) {
		respondInteractionEphemeral(ds, i, L.Get("model.ui.not_owner"))
		return
	}
	query := ""
	for _, row := range i.ModalSubmitData().Components {
		actionRow, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, component := range actionRow.Components {
			if input, ok := component.(*discordgo.TextInput); ok && input.CustomID == "query" {
				query = strings.TrimSpace(input.Value)
			}
		}
	}
	state.Query = query
	state.ModelPage = 0
	state.Expires = time.Now().Add(modelStateTTL)
	auditCtx := ctxForAudit(state.ChannelID, state.TargetID, state.InThread, state.GuildID, requester, "")
	auditCtx.interactionID = i.ID
	b.updateModelPanelInteraction(ds, i, auditCtx, state, token, "")
}

func (b *Bot) openModelSearchModal(ds *discordgo.Session, i *discordgo.InteractionCreate, token, query string) {
	err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: modelComponentID(token, "searchmodal"),
			Title:    L.Get("model.ui.search_title"),
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{CustomID: "query", Label: L.Get("model.ui.search_label"), Placeholder: L.Get("model.ui.search_placeholder"), Style: discordgo.TextInputShort, Value: query, Required: false, MaxLength: 100},
				}},
			},
		},
	})
	if err != nil {
		log.Printf("[model-ui] search modal failed: %v", err)
	}
}

func (b *Bot) applyModelPanelSelection(state *modelPanelState) error {
	selected := strings.TrimSpace(state.SelectedID)
	if selected == "" {
		return fmt.Errorf("model selection is empty")
	}
	if !b.manager.ChannelInitialized(state.ChannelID) {
		return errModelChannelUninitialized
	}
	engine := b.manager.ChannelEngine(state.ChannelID)
	if state.InThread {
		engine = b.manager.ThreadEngine(state.TargetID, state.ChannelID)
	}
	if engine != state.Engine {
		return errModelPanelStale
	}
	catalog, err := b.modelCatalog(state.TargetID, state.ChannelID, state.InThread)
	if err != nil {
		return err
	}
	if catalog.Engine != state.Engine || !modelCatalogContains(catalog.Models, selected) {
		return errModelPanelStale
	}
	if selected == catalog.CurrentID {
		return nil
	}
	if state.InThread {
		return b.manager.ResetThreadAgentWithModel(state.TargetID, selected)
	}
	_, err = b.manager.SwitchModel(state.ChannelID, selected)
	return err
}

var (
	errModelPanelStale           = errors.New("model panel is stale")
	errModelChannelUninitialized = errors.New("channel is not initialized")
)

func modelSwitchError(err error) string {
	switch err {
	case nil:
		return ""
	case errModelPanelStale:
		return L.Get("model.ui.stale")
	case errModelChannelUninitialized:
		return L.Get("model.ui.uninitialized")
	default:
		if errors.Is(err, channel.ErrSessionBusy) {
			return L.Get("model.busy")
		}
		return commandError(err)
	}
}

func modelPanelErrorCode(err error) string {
	switch err {
	case errModelPanelStale:
		return "stale"
	case errModelChannelUninitialized:
		return "channel_uninitialized"
	default:
		if errors.Is(err, channel.ErrSessionBusy) {
			return "session_busy"
		}
		return "switch_failed"
	}
}

func (b *Bot) updateModelPanelInteraction(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx, state *modelPanelState, token, prefix string) {
	content, components := buildModelPanel(state, token, prefix)
	content = secrets.RedactEnv(content)
	err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage, Data: &discordgo.InteractionResponseData{Content: content, Components: components, AllowedMentions: &discordgo.MessageAllowedMentions{}}})
	b.recordInteractionResponseDelivery(auditCtx, "model-panel", "updated", content, discordgo.InteractionResponseUpdateMessage, map[string]any{"ephemeral": true, "engine": state.Engine, "model_count": len(state.Models)}, err)
}

func (b *Bot) deferModelPanelUpdate(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx, action string) bool {
	err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
	b.recordInteractionResponseDelivery(auditCtx, "model-panel", "deferred", "", discordgo.InteractionResponseDeferredMessageUpdate, map[string]any{"ephemeral": true, "action": action}, err)
	return err == nil
}

func (b *Bot) editDeferredModelPanel(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx, state *modelPanelState, token, prefix string) {
	content, components := buildModelPanel(state, token, prefix)
	content = secrets.RedactEnv(content)
	_, err := ds.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &content, Components: &components, AllowedMentions: &discordgo.MessageAllowedMentions{}})
	b.recordInteractionResponseDelivery(auditCtx, "model-panel", "updated", content, discordgo.InteractionResponseUpdateMessage, map[string]any{"ephemeral": true, "engine": state.Engine, "model_count": len(state.Models)}, err)
}

func loadModelPanelState(token string) (*modelPanelState, bool) {
	value, ok := modelPanelStates.Load(token)
	if !ok {
		return nil, false
	}
	state, ok := value.(*modelPanelState)
	return state, ok && state != nil
}

func modelPanelInteractionAllowed(state *modelPanelState, requesterID, guildID, targetID string) bool {
	return requesterID != "" && requesterID == state.RequesterID && guildID == state.GuildID && targetID == state.TargetID
}

func modelComponentID(token, action string) string {
	return strings.Join([]string{modelCustomPrefix, token, action}, ":")
}

func selectedPanelIndex(values []string, prefix string, length int) (int, bool) {
	if len(values) != 1 || !strings.HasPrefix(values[0], prefix) {
		return 0, false
	}
	idx, err := strconv.Atoi(strings.TrimPrefix(values[0], prefix))
	return idx, err == nil && idx >= 0 && idx < length
}

func modelPanelGroups(models []channel.ModelCatalogEntry) []string {
	seen := make(map[string]struct{})
	groups := make([]string, 0)
	for _, model := range models {
		group := strings.TrimSpace(model.Group)
		if group == "" {
			group = "other"
		}
		if _, ok := seen[group]; ok {
			continue
		}
		seen[group] = struct{}{}
		groups = append(groups, group)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		left, right := modelGroupRank(groups[i]), modelGroupRank(groups[j])
		if left != right {
			return left < right
		}
		return strings.ToLower(groups[i]) < strings.ToLower(groups[j])
	})
	return groups
}

func modelGroupRank(group string) int {
	switch group {
	case "auto":
		return 0
	case "anthropic":
		return 1
	case "openai":
		return 2
	case "other":
		return 4
	default:
		return 3
	}
}

func modelGroupForCurrent(models []channel.ModelCatalogEntry, currentID string) string {
	for _, model := range models {
		if model.ID == currentID {
			return model.Group
		}
	}
	return ""
}

func modelPanelModels(state *modelPanelState) []indexedModel {
	query := strings.ToLower(strings.TrimSpace(state.Query))
	out := make([]indexedModel, 0, len(state.Models))
	for idx, model := range state.Models {
		group := model.Group
		if group == "" {
			group = "other"
		}
		if state.Group != "" && group != state.Group {
			continue
		}
		if query != "" {
			haystack := strings.ToLower(strings.Join([]string{model.ID, model.Name, model.Description}, "\n"))
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		out = append(out, indexedModel{Index: idx, Model: model})
	}
	sort.SliceStable(out, func(i, j int) bool {
		left, right := out[i].Model, out[j].Model
		leftRank := modelSelectionRank(left.ID, state.CurrentID, state.DefaultID)
		rightRank := modelSelectionRank(right.ID, state.CurrentID, state.DefaultID)
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		leftName := strings.ToLower(firstNonEmptyModel(left.Name, left.ID))
		rightName := strings.ToLower(firstNonEmptyModel(right.Name, right.ID))
		if leftName == rightName {
			return left.ID < right.ID
		}
		return leftName < rightName
	})
	return out
}

func modelSelectionRank(id, currentID, defaultID string) int {
	if id != "" && id == currentID {
		return 0
	}
	if id != "" && id == defaultID {
		return 1
	}
	return 2
}

func modelOptionDescription(model channel.ModelCatalogEntry) string {
	parts := []string{model.ID}
	if model.ContextWindowTokens > 0 {
		parts = append(parts, formatModelContext(model.ContextWindowTokens))
	}
	if model.RateMultiplier > 0 && model.RateUnit != "" {
		parts = append(parts, fmt.Sprintf("%gx %s", model.RateMultiplier, model.RateUnit))
	}
	if model.Description != "" {
		parts = append(parts, model.Description)
	}
	return strings.Join(parts, " · ")
}

func formatModelContext(tokens int) string {
	if tokens >= 1_000_000 && tokens%1_000_000 == 0 {
		return fmt.Sprintf("%dM", tokens/1_000_000)
	}
	if tokens >= 1_000 {
		return fmt.Sprintf("%dK", tokens/1_000)
	}
	return strconv.Itoa(tokens)
}

func modelGroupLabel(engine, group string) string {
	switch group {
	case "auto":
		return L.Get("model.ui.group.auto")
	case "anthropic":
		return L.Get("model.ui.group.anthropic")
	case "openai":
		return L.Get("model.ui.group.openai")
	case "other":
		return L.Get("model.ui.group.other")
	}
	if provider, ok := strings.CutPrefix(group, "provider:"); ok {
		if engine == "omp" && provider == "kiro" {
			return L.Getf("model.ui.group.provider_via_omp", provider)
		}
		return provider
	}
	return group
}

func modelCatalogSourceLabel(source channel.ModelCatalogSource) string {
	switch source {
	case channel.ModelCatalogSourceActiveSession:
		return L.Get("model.ui.source.active")
	case channel.ModelCatalogSourceKiroCLI:
		return L.Get("model.ui.source.kiro_cli")
	case channel.ModelCatalogSourceACPProbe:
		return L.Get("model.ui.source.acp_probe")
	default:
		return L.Get("model.ui.source.unknown")
	}
}

func selectedOrCurrentModel(state *modelPanelState) string {
	if state.SelectedID != "" {
		return state.SelectedID
	}
	return state.CurrentID
}

func modelCatalogContains(models []channel.ModelCatalogEntry, id string) bool {
	for _, model := range models {
		if model.ID == id {
			return true
		}
	}
	return false
}

func modelContainsString(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func pageContainingString(values []string, value string, size int) int {
	for idx, item := range values {
		if item == value {
			return idx / size
		}
	}
	return 0
}

func pageCount(total, size int) int {
	if total <= 0 {
		return 1
	}
	return (total + size - 1) / size
}

func normalizePage(page, pages int) int {
	if page < 0 {
		return 0
	}
	if page >= pages {
		return pages - 1
	}
	return page
}

func pageBounds(total, page, size int) (int, int) {
	page = normalizePage(page, pageCount(total, size))
	start := page * size
	if start > total {
		start = total
	}
	end := start + size
	if end > total {
		end = total
	}
	return start, end
}

func firstNonEmptyModel(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
