package bot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/heartbeat"
	"github.com/nczz/kiro-discord-bot/internal/secrets"
	"github.com/nczz/kiro-discord-bot/internal/textutil"
	L "github.com/nczz/kiro-discord-bot/locale"
)

// handleCronModal responds to /cron by showing a modal form.
func (b *Bot) handleCronModal(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx) {
	const command = "cron"
	err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: "cron_add_modal",
			Title:    L.Get("cron.modal.title"),
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    "cron_name",
						Label:       L.Get("cron.modal.name"),
						Style:       discordgo.TextInputShort,
						Placeholder: L.Get("cron.modal.name_ph"),
						Required:    true,
						MaxLength:   100,
					},
				}},
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    "cron_schedule",
						Label:       L.Get("cron.modal.schedule"),
						Style:       discordgo.TextInputShort,
						Placeholder: L.Get("cron.modal.schedule_ph"),
						Required:    true,
						MaxLength:   100,
					},
				}},
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    "cron_prompt",
						Label:       L.Get("cron.modal.prompt"),
						Style:       discordgo.TextInputParagraph,
						Placeholder: L.Get("cron.modal.prompt_ph"),
						Required:    true,
						MaxLength:   2000,
					},
				}},
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    "cron_model",
						Label:       L.Get("cron.modal.model"),
						Style:       discordgo.TextInputShort,
						Placeholder: L.Get("cron.modal.model_ph"),
						Required:    false,
						MaxLength:   100,
					},
				}},
			},
		},
	})
	b.recordInteractionResponseDelivery(auditCtx, command, "modal", L.Get("cron.modal.title"), discordgo.InteractionResponseModal, map[string]any{"modal_custom_id": "cron_add_modal"}, err)
}

// handleCronModalSubmit processes the modal form submission.
func (b *Bot) handleCronModalSubmit(ds *discordgo.Session, i *discordgo.InteractionCreate) {
	if !b.manager.ChannelInitialized(i.ChannelID) {
		respondInteraction(ds, i, L.Getf("setup.required.command", "/cron"))
		return
	}
	data := i.ModalSubmitData()
	fields := map[string]string{}
	for _, row := range data.Components {
		ar, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, comp := range ar.Components {
			ti, ok := comp.(*discordgo.TextInput)
			if !ok {
				continue
			}
			fields[ti.CustomID] = ti.Value
		}
	}

	name := fields["cron_name"]
	scheduleInput := fields["cron_schedule"]
	prompt := fields["cron_prompt"]
	model := fields["cron_model"]

	// Parse schedule
	cronExpr, err := heartbeat.ParseSchedule(scheduleInput)
	if err != nil {
		respondInteraction(ds, i, L.Getf("error.parse_schedule", err.Error()))
		return
	}

	username := ""
	userID := ""
	if i.Member != nil && i.Member.User != nil {
		username = i.Member.User.Username
		userID = i.Member.User.ID
	}
	guildID := ""
	if i.GuildID != "" {
		guildID = i.GuildID
	}

	job := &heartbeat.CronJob{
		Name:            name,
		OwnerChannelID:  i.ChannelID,
		TargetChannelID: i.ChannelID,
		GuildID:         guildID,
		Schedule:        cronExpr,
		ScheduleHuman:   scheduleInput,
		Prompt:          prompt,
		Model:           model,
		HistoryLimit:    10,
		Enabled:         true,
		CreatedBy:       username,
		CreatedByID:     userID,
	}
	if err := b.cronStore.Add(job); err != nil {
		respondInteraction(ds, i, L.Getf("error.save_failed", err.Error()))
		return
	}
	b.cronTask.RecalcNextRun(job)

	respondInteraction(ds, i, L.Getf("cron.created",
		name, cronExpr, heartbeat.DescribeSchedule(cronExpr), truncate(prompt, 200)))
}

// handleCronEditSubmit processes the edit modal form submission.
func (b *Bot) handleCronEditSubmit(ds *discordgo.Session, i *discordgo.InteractionCreate, jobID string) {
	job, err := b.cronTask.AuthorizeJobMutation(b.cronInteractionMutationRequest(ds, i, jobID))
	if err != nil {
		respondInteraction(ds, i, cronMutationErrorMessage(err))
		return
	}
	if !b.manager.ChannelInitialized(job.OwnerChannelID) {
		respondInteraction(ds, i, L.Getf("setup.required.command", "/cron"))
		return
	}

	data := i.ModalSubmitData()
	fields := map[string]string{}
	for _, row := range data.Components {
		ar, ok := row.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, comp := range ar.Components {
			ti, ok := comp.(*discordgo.TextInput)
			if !ok {
				continue
			}
			fields[ti.CustomID] = ti.Value
		}
	}

	scheduleInput := fields["cron_schedule"]
	name := fields["cron_name"]
	prompt := fields["cron_prompt"]
	model := fields["cron_model"]
	job, err = b.cronTask.UpdateCronJob(heartbeat.CronJobUpdateRequest{
		JobMutationRequest: b.cronInteractionMutationRequest(ds, i, jobID),
		Update: heartbeat.CronUpdate{
			Name: &name, Schedule: &scheduleInput, Prompt: &prompt,
		},
		Model: &model,
	})
	if err != nil {
		if errors.Is(err, heartbeat.ErrCronMutationForbidden) ||
			errors.Is(err, heartbeat.ErrCronMutationWrongTarget) ||
			errors.Is(err, heartbeat.ErrCronMutationRunning) {
			respondInteraction(ds, i, cronMutationErrorMessage(err))
		} else {
			respondInteraction(ds, i, L.Getf("error.parse_schedule", err.Error()))
		}
		return
	}

	respondInteraction(ds, i, L.Getf("cron.updated",
		job.Name, job.Schedule, heartbeat.DescribeSchedule(job.Schedule), truncate(job.Prompt, 200)))
}

// handleReminderEditSubmit processes the one-time reminder edit modal.
func (b *Bot) handleReminderEditSubmit(ds *discordgo.Session, i *discordgo.InteractionCreate, jobID string) {
	job, ok := b.cronStore.Get(jobID)
	if !ok {
		respondInteraction(ds, i, L.Get("remind.update.not_found"))
		return
	}
	fields := modalFields(i.ModalSubmitData())
	name, timeInput, content := fields["reminder_name"], fields["reminder_time"], fields["reminder_content"]
	target, nextRun, err := reminderEditTime(job, timeInput, b.cronLocationOrLocal())
	if err != nil {
		respondInteraction(ds, i, L.Get("remind.update.invalid_time"))
		return
	}
	updated, err := b.updateReminderFromInteraction(ds, i, job, heartbeat.ReminderUpdate{
		Name: &name, ScheduleHuman: &timeInput, NextRun: &nextRun, Prompt: &content,
	})
	if err != nil {
		respondInteraction(ds, i, reminderUpdateErrorMessage(err))
		return
	}
	b.updateCronCard(ds, i, updated, L.Getf("remind.updated",
		updated.Name, target.In(b.cronLocationOrLocal()).Format("2006/01/02 15:04"), truncate(updated.Prompt, 200)))
}

func reminderEditTime(job *heartbeat.CronJob, input string, loc *time.Location) (time.Time, string, error) {
	if job != nil && strings.TrimSpace(input) == strings.TrimSpace(job.ScheduleHuman) {
		if target, err := time.Parse(time.RFC3339, strings.TrimSpace(job.NextRun)); err == nil {
			return target.In(loc), job.NextRun, nil
		}
	}
	target, err := heartbeat.ParseTime(input, loc)
	if err != nil {
		return time.Time{}, "", err
	}
	return target, target.Format(time.RFC3339), nil
}

func (b *Bot) updateReminderFromInteraction(ds *discordgo.Session, i *discordgo.InteractionCreate, job *heartbeat.CronJob, update heartbeat.ReminderUpdate) (*heartbeat.CronJob, error) {
	if job == nil {
		return nil, heartbeat.ErrReminderNotFound
	}
	userID, _ := interactionUser(i)
	canManage := false
	if strings.TrimSpace(job.CreatedByID) == "" || strings.TrimSpace(job.CreatedByID) != userID {
		canManage = b.userCanManageAuditTarget(ds, userID, job.OwnerChannelID)
	}
	return b.cronTask.UpdateReminder(heartbeat.ReminderUpdateRequest{
		JobID:            job.ID,
		ContextChannelID: i.ChannelID,
		ActorID:          userID,
		CanManageChannel: canManage,
		Update:           update,
	})
}

func (b *Bot) cronInteractionMutationRequest(ds *discordgo.Session, i *discordgo.InteractionCreate, jobID string) heartbeat.JobMutationRequest {
	userID, _ := interactionUser(i)
	ownerID := i.ChannelID
	if parentID := resolveThreadParent(ds, i.ChannelID); parentID != "" {
		ownerID = parentID
	}
	return heartbeat.JobMutationRequest{
		JobID:                 jobID,
		ContextOwnerChannelID: ownerID,
		ContextTargetID:       i.ChannelID,
		ActorID:               userID,
		CanManageChannel:      b.userCanManageAuditTarget(ds, userID, ownerID),
	}
}

func cronMutationErrorMessage(err error) string {
	switch {
	case errors.Is(err, heartbeat.ErrCronMutationNotFound):
		return L.Get("cron.mutation.not_found")
	case errors.Is(err, heartbeat.ErrCronMutationForbidden):
		return L.Get("cron.mutation.forbidden")
	case errors.Is(err, heartbeat.ErrCronMutationWrongTarget):
		return L.Get("cron.mutation.invalid_target")
	case errors.Is(err, heartbeat.ErrCronMutationRunning):
		return L.Get("cron.mutation.running")
	case errors.Is(err, heartbeat.ErrCronMutationOneShot):
		return L.Get("cron.one_shot_action_unsupported")
	default:
		return L.Get("cron.mutation.failed")
	}
}

func cronJobsVisibleToActor(jobs []*heartbeat.CronJob, actorID string, canManage bool) []*heartbeat.CronJob {
	if canManage {
		return jobs
	}
	actorID = strings.TrimSpace(actorID)
	visible := make([]*heartbeat.CronJob, 0, len(jobs))
	for _, job := range jobs {
		if job != nil && job.OneShot && actorID != "" && strings.TrimSpace(job.CreatedByID) == actorID {
			visible = append(visible, job)
		}
	}
	return visible
}

func reminderUpdateErrorMessage(err error) string {
	switch {
	case errors.Is(err, heartbeat.ErrReminderNotFound):
		return L.Get("remind.update.not_found")
	case errors.Is(err, heartbeat.ErrReminderForbidden), errors.Is(err, heartbeat.ErrReminderUnauthenticated):
		return L.Get("remind.update.forbidden")
	case errors.Is(err, heartbeat.ErrReminderRunning):
		return L.Get("remind.update.running")
	case errors.Is(err, heartbeat.ErrReminderTimePast):
		return L.Get("remind.update.time_past")
	case errors.Is(err, heartbeat.ErrReminderWrongTarget), errors.Is(err, heartbeat.ErrReminderNotOneShot):
		return L.Get("remind.update.invalid_target")
	default:
		return L.Get("remind.update.failed")
	}
}

// handleCronList responds to /cron-list with a list of jobs and action buttons.
func (b *Bot) handleCronList(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx) {
	const command = "cron-list"
	visibility := commandResponseVisibility(command, "")
	err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: commandInteractionFlags(visibility)},
	})
	visibilityMetadata := commandVisibilityMetadata(visibility)
	b.recordInteractionResponseDelivery(auditCtx, command, "deferred", "", discordgo.InteractionResponseDeferredChannelMessageWithSource, visibilityMetadata, err)

	canManage := b.userCanManageAuditTarget(ds, auditCtx.userID, auditCtx.channelID)
	jobs := cronJobsVisibleToActor(
		b.cronStore.ListForTarget(auditCtx.channelID, auditCtx.targetID),
		auditCtx.userID,
		canManage,
	)
	if len(jobs) == 0 {
		b.followupInteractionForCommand(ds, i, auditCtx, command, L.Get("cron.list.empty"), nil)
		return
	}

	for index, job := range jobs {
		content, components := buildCronCard(job, b.cronLocationOrLocal())
		content = secrets.RedactEnv(content)
		sent, err := ds.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
			Content:         content,
			Components:      components,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Flags:           commandInteractionFlags(visibility),
		})
		b.recordCommandResponseDelivery(auditCtx, command, "slash", "sent", content, mergeMetadata(map[string]any{"part_index": index + 1, "part_total": len(jobs), "has_components": true}, visibilityMetadata), sent, err)
	}
}

// handleCronButton processes button clicks on cron-list messages.
func (b *Bot) handleCronButton(ds *discordgo.Session, i *discordgo.InteractionCreate) {
	customID := i.MessageComponentData().CustomID

	// Parse action and job ID
	var action, jobID string
	for _, prefix := range []string{"cron_pause_", "cron_resume_", "cron_run_", "cron_edit_", "cron_delete_"} {
		if strings.HasPrefix(customID, prefix) {
			action = strings.TrimSuffix(strings.TrimPrefix(prefix, "cron_"), "_")
			jobID = strings.TrimPrefix(customID, prefix)
			break
		}
	}
	if jobID == "" {
		return
	}

	job, err := b.cronTask.AuthorizeJobMutation(b.cronInteractionMutationRequest(ds, i, jobID))
	if err != nil {
		respondInteraction(ds, i, cronMutationErrorMessage(err))
		return
	}
	if oneShotCronActionUnsupported(job, action) {
		respondInteraction(ds, i, L.Get("cron.one_shot_action_unsupported"))
		return
	}

	switch action {
	case "pause":
		updated, err := b.cronTask.SetJobEnabled(b.cronInteractionMutationRequest(ds, i, jobID), false)
		if err != nil {
			respondInteraction(ds, i, cronMutationErrorMessage(err))
			return
		}
		b.updateCronCard(ds, i, updated, L.Getf("cron.paused", updated.Name))
	case "resume":
		if (!job.OneShot || job.UseAgent) && !b.manager.ChannelInitialized(job.OwnerChannelID) {
			respondInteraction(ds, i, L.Getf("setup.required.command", "/cron"))
			return
		}
		updated, err := b.cronTask.SetJobEnabled(b.cronInteractionMutationRequest(ds, i, jobID), true)
		if err != nil {
			if job.OneShot && errors.Is(err, heartbeat.ErrReminderTimePast) {
				respondInteraction(ds, i, reminderUpdateErrorMessage(err))
			} else {
				respondInteraction(ds, i, cronMutationErrorMessage(err))
			}
			return
		}
		b.updateCronCard(ds, i, updated, L.Getf("cron.resumed", updated.Name))
	case "run":
		if !b.manager.ChannelInitialized(job.OwnerChannelID) {
			respondInteraction(ds, i, L.Getf("setup.required.command", "/cron-run"))
			return
		}
		updated, err := b.cronTask.RunJobNow(b.cronInteractionMutationRequest(ds, i, jobID))
		if err != nil {
			respondInteraction(ds, i, cronMutationErrorMessage(err))
			return
		}
		b.updateCronCard(ds, i, updated, L.Getf("cron.running", updated.Name))
	case "delete":
		deleted, err := b.cronTask.DeleteJob(b.cronInteractionMutationRequest(ds, i, jobID))
		if err != nil {
			respondInteraction(ds, i, cronMutationErrorMessage(err))
			return
		}
		if err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content:         secrets.RedactEnv(L.Getf("cron.deleted", deleted.Name)),
				Components:      []discordgo.MessageComponent{},
				AllowedMentions: &discordgo.MessageAllowedMentions{},
			},
		}); err != nil {
			log.Printf("[interaction] cron delete respond failed: %v", err)
		}
	case "edit":
		if job.OneShot {
			userID, _ := interactionUser(i)
			canManage := false
			creatorID := strings.TrimSpace(job.CreatedByID)
			if creatorID == "" || creatorID != userID {
				canManage = b.userCanManageAuditTarget(ds, userID, job.OwnerChannelID)
			}
			if !canManage && (creatorID == "" || creatorID != userID) {
				respondInteraction(ds, i, L.Get("remind.update.forbidden"))
				return
			}
			timeValue := job.ScheduleHuman
			if strings.TrimSpace(timeValue) == "" {
				if target, err := time.Parse(time.RFC3339, job.NextRun); err == nil {
					timeValue = target.In(b.cronLocationOrLocal()).Format("2006-01-02 15:04")
				}
			}
			if err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseModal,
				Data: &discordgo.InteractionResponseData{
					CustomID: "reminder_edit_modal_" + jobID,
					Title:    L.Get("remind.modal.title_edit"),
					Components: []discordgo.MessageComponent{
						discordgo.ActionsRow{Components: []discordgo.MessageComponent{
							discordgo.TextInput{CustomID: "reminder_name", Label: L.Get("cron.modal.name"), Style: discordgo.TextInputShort, Value: job.Name, Required: true, MaxLength: 100},
						}},
						discordgo.ActionsRow{Components: []discordgo.MessageComponent{
							discordgo.TextInput{CustomID: "reminder_time", Label: L.Get("remind.modal.time"), Style: discordgo.TextInputShort, Value: timeValue, Required: true, MaxLength: 100},
						}},
						discordgo.ActionsRow{Components: []discordgo.MessageComponent{
							discordgo.TextInput{CustomID: "reminder_content", Label: L.Get("remind.modal.content"), Style: discordgo.TextInputParagraph, Value: job.Prompt, Required: true, MaxLength: 2000},
						}},
					},
				},
			}); err != nil {
				log.Printf("[interaction] reminder edit modal respond failed: %v", err)
			}
			return
		}
		if !b.manager.ChannelInitialized(job.OwnerChannelID) {
			respondInteraction(ds, i, L.Getf("setup.required.command", "/cron"))
			return
		}
		if err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseModal,
			Data: &discordgo.InteractionResponseData{
				CustomID: "cron_edit_modal_" + jobID,
				Title:    L.Get("cron.modal.title_edit"),
				Components: []discordgo.MessageComponent{
					discordgo.ActionsRow{Components: []discordgo.MessageComponent{
						discordgo.TextInput{CustomID: "cron_name", Label: L.Get("cron.modal.name"), Style: discordgo.TextInputShort, Value: job.Name, Required: true, MaxLength: 100},
					}},
					discordgo.ActionsRow{Components: []discordgo.MessageComponent{
						discordgo.TextInput{CustomID: "cron_schedule", Label: L.Get("cron.modal.schedule"), Style: discordgo.TextInputShort, Value: job.ScheduleHuman, Required: true, MaxLength: 100},
					}},
					discordgo.ActionsRow{Components: []discordgo.MessageComponent{
						discordgo.TextInput{CustomID: "cron_prompt", Label: L.Get("cron.modal.prompt"), Style: discordgo.TextInputParagraph, Value: job.Prompt, Required: true, MaxLength: 2000},
					}},
					discordgo.ActionsRow{Components: []discordgo.MessageComponent{
						discordgo.TextInput{CustomID: "cron_model", Label: L.Get("cron.modal.model"), Style: discordgo.TextInputShort, Value: job.Model, Required: false, MaxLength: 100},
					}},
				},
			},
		}); err != nil {
			log.Printf("[interaction] cron edit modal respond failed: %v", err)
		}
	}
}

func oneShotCronActionUnsupported(job *heartbeat.CronJob, action string) bool {
	return job != nil && job.OneShot && action == "run"
}

func (b *Bot) cronLocationOrLocal() *time.Location {
	if b.cronTimezone != "" {
		if loc, err := time.LoadLocation(b.cronTimezone); err == nil {
			return loc
		}
	}
	return time.Now().Location()
}

// buildCronCard renders a job's content and buttons for display.
func buildCronCard(job *heartbeat.CronJob, loc *time.Location) (string, []discordgo.MessageComponent) {
	status := "✅"
	if job.OneShot {
		status = "🔔"
	}
	if !job.Enabled {
		status = "⏸️"
	}

	lastRun := L.Get("cron.list.last_run_none")
	if job.LastRun != "" {
		if t, err := time.Parse(time.RFC3339, job.LastRun); err == nil {
			lastRun = t.In(loc).Format("01/02 15:04")
		}
	}
	nextRun := L.Get("cron.list.next_run_pending")
	if job.NextRun != "" {
		if t, err := time.Parse(time.RFC3339, job.NextRun); err == nil {
			nextRun = t.In(loc).Format("01/02 15:04")
		}
	}

	var content string
	target := "<#" + job.TargetChannelID + ">"
	if job.OneShot {
		content = L.Getf("cron.list.reminder_item", status, job.Name, nextRun, lastRun, target, truncate(job.Prompt, 100))
	} else {
		schedDesc := "`" + job.Schedule + "` " + heartbeat.DescribeSchedule(job.Schedule)
		content = L.Getf("cron.list.item", status, job.Name, schedDesc, lastRun, nextRun, target, truncate(job.Prompt, 100))
	}

	var buttons []discordgo.MessageComponent
	if job.Enabled {
		buttons = append(buttons, discordgo.Button{
			Label: L.Get("cron.btn.pause"), Style: discordgo.SecondaryButton, CustomID: "cron_pause_" + job.ID,
		})
	} else {
		buttons = append(buttons, discordgo.Button{
			Label: L.Get("cron.btn.resume"), Style: discordgo.SuccessButton, CustomID: "cron_resume_" + job.ID,
		})
	}
	if job.OneShot {
		buttons = append(buttons,
			discordgo.Button{Label: L.Get("cron.btn.edit"), Style: discordgo.SecondaryButton, CustomID: "cron_edit_" + job.ID},
		)
	} else {
		buttons = append(buttons,
			discordgo.Button{Label: L.Get("cron.btn.run"), Style: discordgo.PrimaryButton, CustomID: "cron_run_" + job.ID},
			discordgo.Button{Label: L.Get("cron.btn.edit"), Style: discordgo.SecondaryButton, CustomID: "cron_edit_" + job.ID},
		)
	}
	buttons = append(buttons, discordgo.Button{Label: L.Get("cron.btn.delete"), Style: discordgo.DangerButton, CustomID: "cron_delete_" + job.ID})

	return content, []discordgo.MessageComponent{discordgo.ActionsRow{Components: buttons}}
}

// updateCronCard updates the button message in-place with refreshed job state + status line.
func (b *Bot) updateCronCard(ds *discordgo.Session, i *discordgo.InteractionCreate, job *heartbeat.CronJob, statusMsg string) {
	content, components := buildCronCard(job, b.cronLocationOrLocal())
	content = secrets.RedactEnv(statusMsg + "\n\n" + content)
	if err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:         content,
			Components:      components,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	}); err != nil {
		log.Printf("[interaction] cron card update failed: %v (content_len=%d)", err, len(content))
	}
}

// handleCronRun handles /cron-run <name>
func (b *Bot) handleCronRun(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx, selector string) {
	const command = "cron-run"
	job, err := b.cronStore.ResolveRecurringByOwner(auditCtx.channelID, selector)
	if err != nil {
		b.respondInteractionForCommand(ds, i, auditCtx, command, cronLookupErrorMessage(err, selector), nil)
		return
	}
	job, err = b.cronTask.RunJobNow(b.cronInteractionMutationRequest(ds, i, job.ID))
	if err != nil {
		b.respondInteractionForCommand(ds, i, auditCtx, command, cronMutationErrorMessage(err), nil)
		return
	}
	b.respondInteractionForCommand(ds, i, auditCtx, command, L.Getf("cron.running", job.Name), nil)
}

func cronLookupErrorMessage(err error, selector string) string {
	if errors.Is(err, heartbeat.ErrCronLookupAmbiguous) {
		return L.Get("cron.lookup.ambiguous")
	}
	return L.Getf("cron.not_found", selector)
}

func (b *Bot) respondInteractionForCommand(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx, command, msg string, metadata map[string]any) {
	msg = secrets.RedactEnv(msg)
	visibility := commandResponseVisibility(command, "")
	metadata = mergeMetadata(metadata, commandVisibilityMetadata(visibility))
	err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content:         msg,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Flags:           commandInteractionFlags(visibility),
		},
	})
	b.recordInteractionResponseDelivery(auditCtx, command, "sent", msg, discordgo.InteractionResponseChannelMessageWithSource, metadata, err)
}

func (b *Bot) followupInteractionForCommand(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx, command, msg string, metadata map[string]any) {
	msg = secrets.RedactEnv(msg)
	visibility := commandResponseVisibility(command, "")
	metadata = mergeMetadata(metadata, commandVisibilityMetadata(visibility))
	sent, err := ds.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
		Content:         msg,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
		Flags:           commandInteractionFlags(visibility),
	})
	b.recordCommandResponseDelivery(auditCtx, command, "slash", "sent", msg, metadata, sent, err)
}

func respondInteraction(ds *discordgo.Session, i *discordgo.InteractionCreate, msg string) {
	msg = secrets.RedactEnv(msg)
	if err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content:         msg,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Flags:           discordgo.MessageFlagsEphemeral,
		},
	}); err != nil {
		log.Printf("[interaction] respond failed: %v (content_len=%d)", err, len(msg))
	}
}

func sendChannelMessage(ds *discordgo.Session, channelID, msg string) (*discordgo.Message, error) {
	return sendDiscordText(ds, channelID, msg, nil)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return textutil.TruncateUTF8Bytes(s, n) + "..."
}

// handleCronTextCommand handles !cron text commands.
func (b *Bot) handleCronTextCommand(ds *discordgo.Session, ctx cmdCtx, content string) {
	switch {
	case content == "!cron list":
		canManage := b.userCanManageAuditTarget(ds, ctx.userID, ctx.channelID)
		jobs := cronJobsVisibleToActor(
			b.cronStore.ListForTarget(ctx.channelID, ctx.targetID),
			ctx.userID,
			canManage,
		)
		if len(jobs) == 0 {
			ctx.sendReply(L.Get("cron.list.empty"))
			return
		}
		var sb strings.Builder
		sb.WriteString(L.Get("cron.list.header"))
		for i, job := range jobs {
			status := "✅"
			if !job.Enabled {
				status = "⏸️"
			}
			if job.OneShot {
				status = "🔔"
			}
			sb.WriteString(fmt.Sprintf("%d. %s **%s** — %s\n   %s: <#%s>\n   Prompt: %s\n",
				i+1, status, job.Name, job.ScheduleHuman, L.Get("cron.list.target"), job.TargetChannelID, truncate(job.Prompt, 80)))
		}
		ctx.sendReply(sb.String())

	case strings.HasPrefix(content, "!cron run "):
		if ctx.inThread {
			ctx.sendReply(L.Get("error.channel_only"))
			return
		}
		if !b.manager.ChannelInitialized(ctx.channelID) {
			ctx.sendReply(L.Getf("setup.required.command", "!cron run"))
			return
		}
		selector := strings.TrimSpace(strings.TrimPrefix(content, "!cron run "))
		job, err := b.cronStore.ResolveRecurringByOwner(ctx.channelID, selector)
		if err != nil {
			ctx.sendReply(cronLookupErrorMessage(err, selector))
			return
		}
		job, err = b.cronTask.RunJobNow(heartbeat.JobMutationRequest{
			JobID:                 job.ID,
			ContextOwnerChannelID: ctx.channelID,
			ContextTargetID:       ctx.targetID,
			ActorID:               ctx.userID,
			CanManageChannel:      b.userCanManageAuditTarget(ds, ctx.userID, ctx.channelID),
		})
		if err != nil {
			ctx.sendReply(cronMutationErrorMessage(err))
			return
		}
		ctx.sendReply(L.Getf("cron.running", job.Name))

	default:
		ctx.sendReply(L.Get("cron.usage"))
	}
}

// handleRemind handles /remind slash command.
func (b *Bot) handleRemind(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx, timeStr, content string, useAgent bool) {
	const command = "remind"
	loc := time.Now().Location()
	if b.cronTimezone != "" {
		if l, err := time.LoadLocation(b.cronTimezone); err == nil {
			loc = l
		}
	}

	target, err := heartbeat.ParseTime(timeStr, loc)
	if err != nil {
		b.respondInteractionForCommand(ds, i, auditCtx, command, L.Getf("error.parse_time", err.Error()), nil)
		return
	}

	userID := ""
	username := ""
	if i.Member != nil && i.Member.User != nil {
		userID = i.Member.User.ID
		username = i.Member.User.Username
	}
	guildID := i.GuildID

	job := &heartbeat.CronJob{
		Name:            L.Getf("remind.name_prefix", truncate(content, 30)),
		OwnerChannelID:  auditCtx.channelID,
		TargetChannelID: i.ChannelID,
		GuildID:         guildID,
		Prompt:          content,
		OneShot:         true,
		UseAgent:        useAgent,
		MentionID:       userID,
		Enabled:         true,
		CreatedBy:       username,
		CreatedByID:     userID,
		NextRun:         target.Format(time.RFC3339),
		ScheduleHuman:   timeStr,
		HistoryLimit:    0,
	}
	if err := b.cronStore.Add(job); err != nil {
		b.respondInteractionForCommand(ds, i, auditCtx, command, L.Getf("error.save_failed", err.Error()), nil)
		return
	}

	b.respondInteractionForCommand(ds, i, auditCtx, command, L.Getf("remind.created",
		target.Format("2006/01/02 15:04"), content), map[string]any{"use_agent": useAgent})
}

// handleRemindText handles !remind text command.
func (b *Bot) handleRemindText(ds *discordgo.Session, ctx cmdCtx, content string) {
	// Parse: !remind <time> <content>
	// Check for --agent flag
	useAgent := false
	if strings.HasPrefix(content, "--agent ") {
		useAgent = true
		content = strings.TrimPrefix(content, "--agent ")
	}
	if useAgent && !b.manager.ChannelInitialized(ctx.channelID) {
		ctx.sendReply(L.Getf("setup.required.command", "!remind --agent"))
		return
	}

	// Find first space after time portion
	parts := strings.SplitN(content, " ", 2)
	if len(parts) < 2 {
		ctx.sendReply(L.Get("remind.usage"))
		return
	}

	// Try progressively longer time strings
	loc := time.Now().Location()
	if b.cronTimezone != "" {
		if l, err := time.LoadLocation(b.cronTimezone); err == nil {
			loc = l
		}
	}

	words := strings.Fields(content)
	var target time.Time
	var timeStr, prompt string
	var found bool

	for i := 1; i <= len(words) && i <= 3; i++ {
		candidate := strings.Join(words[:i], " ")
		if t, err := heartbeat.ParseTime(candidate, loc); err == nil {
			target = t
			timeStr = candidate
			prompt = strings.TrimSpace(strings.Join(words[i:], " "))
			found = true
		}
	}
	if !found || prompt == "" {
		ctx.sendReply(L.Get("error.parse_time_or_empty"))
		return
	}

	job := &heartbeat.CronJob{
		Name:            L.Getf("remind.name_prefix", truncate(prompt, 30)),
		OwnerChannelID:  ctx.channelID,
		TargetChannelID: ctx.targetID,
		GuildID:         ctx.guildID,
		Prompt:          prompt,
		OneShot:         true,
		UseAgent:        useAgent,
		MentionID:       ctx.userID,
		Enabled:         true,
		CreatedBy:       ctx.username,
		CreatedByID:     ctx.userID,
		NextRun:         target.Format(time.RFC3339),
		ScheduleHuman:   timeStr,
		HistoryLimit:    0,
	}
	if err := b.cronStore.Add(job); err != nil {
		ctx.sendReply(L.Getf("error.save_failed", err.Error()))
		return
	}

	ctx.sendReply(L.Getf("remind.created",
		target.Format("2006/01/02 15:04"), prompt))
}

// handleCronPrompt handles /cron-prompt <description>
func (b *Bot) handleCronPrompt(ds *discordgo.Session, i *discordgo.InteractionCreate, auditCtx cmdCtx, input string) {
	const command = "cron-prompt"
	visibility := commandResponseVisibility(command, "")
	// Deferred response — parsing takes a few seconds
	err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: commandInteractionFlags(visibility)},
	})
	visibilityMetadata := commandVisibilityMetadata(visibility)
	b.recordInteractionResponseDelivery(auditCtx, command, "deferred", "", discordgo.InteractionResponseDeferredChannelMessageWithSource, visibilityMetadata, err)
	if msg, rejected := b.manager.UsageLimitRejection(auditCtx.guildID, auditCtx.userID); rejected {
		b.followupInteractionForCommand(ds, i, auditCtx, command, msg, map[string]any{"parse_status": "rejected", "reason": "usage_limit"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	result, err := b.parseCronPrompt(ctx, input)
	if err != nil {
		if errors.Is(err, ErrScheduleUncertain) {
			b.followupInteractionForCommand(ds, i, auditCtx, command, L.Get("cron.prompt.no_schedule"), map[string]any{"parse_status": "uncertain"})
		} else {
			b.followupInteractionForCommand(ds, i, auditCtx, command, L.Getf("cron.prompt.failed", 3), map[string]any{"parse_status": "failed"})
		}
		log.Printf("[cron-prompt] parse failed: %v", err)
		return
	}

	// Show parsed result with confirm/cancel buttons
	desc := heartbeat.DescribeSchedule(result.Schedule)
	msg := secrets.RedactEnv(L.Getf("cron.prompt.confirm", result.Name, result.Schedule, desc, result.Prompt))

	confirmID := b.cronPromptConfirmCustomID(result)
	cancelID := "cronp_cancel"

	sent, err := ds.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
		Content:         msg,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
		Flags:           commandInteractionFlags(visibility),
		Components: []discordgo.MessageComponent{
			discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.Button{
					Label:    L.Get("cron.prompt.btn.confirm"),
					Style:    discordgo.SuccessButton,
					CustomID: confirmID,
				},
				discordgo.Button{
					Label:    L.Get("cron.prompt.btn.cancel"),
					Style:    discordgo.DangerButton,
					CustomID: cancelID,
				},
			}},
		},
	})
	b.recordCommandResponseDelivery(auditCtx, command, "slash", "sent", msg, mergeMetadata(map[string]any{"has_components": true, "parse_status": "ok"}, visibilityMetadata), sent, err)
}
func (b *Bot) cronPromptConfirmCustomID(result *ParsedCronJob) string {
	key := randomA2AConfirmationID()
	b.cronPromptCache.Store(key, result)
	return "cronp_confirm_" + key
}

// handleCronPromptButton handles confirm/cancel buttons from /cron-prompt.
func (b *Bot) handleCronPromptButton(ds *discordgo.Session, i *discordgo.InteractionCreate) {
	customID := i.MessageComponentData().CustomID

	if customID == "cronp_cancel" {
		if err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content:         "❌ " + L.Get("cancel.success"),
				Components:      []discordgo.MessageComponent{},
				AllowedMentions: &discordgo.MessageAllowedMentions{},
			},
		}); err != nil {
			log.Printf("[interaction] cronp_cancel respond failed: %v", err)
		}
		return
	}

	if !strings.HasPrefix(customID, "cronp_confirm_") {
		return
	}
	if !b.manager.ChannelInitialized(i.ChannelID) {
		respondInteraction(ds, i, L.Getf("setup.required.command", "/cron-prompt"))
		return
	}

	key := strings.TrimPrefix(customID, "cronp_confirm_")
	cached, ok := b.cronPromptCache.LoadAndDelete(key)
	if !ok {
		respondInteraction(ds, i, "❌ "+L.Get("error.expired"))
		return
	}
	result := *cached

	username := ""
	userID := ""
	guildID := ""
	if i.Member != nil && i.Member.User != nil {
		username = i.Member.User.Username
		userID = i.Member.User.ID
	}
	if i.GuildID != "" {
		guildID = i.GuildID
	}

	job := &heartbeat.CronJob{
		Name:            result.Name,
		OwnerChannelID:  i.ChannelID,
		TargetChannelID: i.ChannelID,
		GuildID:         guildID,
		Schedule:        result.Schedule,
		ScheduleHuman:   result.Schedule,
		Prompt:          result.Prompt,
		HistoryLimit:    10,
		Enabled:         true,
		CreatedBy:       username,
		CreatedByID:     userID,
	}
	if err := b.cronStore.Add(job); err != nil {
		respondInteraction(ds, i, L.Getf("error.save_failed", err.Error()))
		return
	}
	b.cronTask.RecalcNextRun(job)

	desc := heartbeat.DescribeSchedule(result.Schedule)
	content := secrets.RedactEnv(L.Getf("cron.prompt.created", result.Name, result.Schedule, desc))
	if err := ds.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:         content,
			Components:      []discordgo.MessageComponent{},
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	}); err != nil {
		log.Printf("[interaction] cronp_confirm respond failed: %v", err)
	}
}
