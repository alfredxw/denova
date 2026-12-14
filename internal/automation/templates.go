package automation

import "strings"

// BuiltinTaskTemplates returns the application-level creation recipes.
func BuiltinTaskTemplates(locale string) []TaskTemplate {
	english := strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en")
	continueName := "续写章节"
	continueDescription := "读取大纲、进度与最近章节，并根据 Prompt 续写下一章。"
	continuePrompt := DefaultContinueWritingPrompt
	reviewName := "自动 Review"
	reviewDescription := "每 5 个新章节检查连续性、设定、节奏与语言质量。"
	reviewPrompt := DefaultReviewPrompt
	if english {
		continueName = "Continue Writing"
		continueDescription = "Read the outline, progress, and recent chapters, then continue the next chapter according to the prompt."
		continuePrompt = DefaultContinueWritingPromptEnglish
		reviewName = "Automatic Review"
		reviewDescription = "Review continuity, lore, pacing, and prose quality every five new chapters."
		reviewPrompt = DefaultReviewPromptEnglish
	}

	schedule := Schedule{Kind: ScheduleManual, Hour: 9, Minute: 0, Weekday: 1, DayOfMonth: 1, EveryHours: 6}
	return []TaskTemplate{
		{
			ID:          TemplateContinueWriting,
			Version:     1,
			Description: continueDescription,
			TargetKinds: []string{TargetKindWorkspace},
			Defaults: TaskTemplateDefaults{
				Enabled:         false,
				Name:            continueName,
				Template:        TemplateContinueWriting,
				Prompt:          continuePrompt,
				Schedule:        schedule,
				Triggers:        []TriggerDefinition{defaultScheduleTrigger(schedule)},
				SessionStrategy: SessionStrategyPerRun,
			},
		},
		{
			ID:          TemplateReview,
			Version:     1,
			Description: reviewDescription,
			TargetKinds: []string{TargetKindWorkspace},
			Defaults: TaskTemplateDefaults{
				Enabled:  false,
				Name:     reviewName,
				Template: TemplateReview,
				Prompt:   reviewPrompt,
				Schedule: schedule,
				Triggers: []TriggerDefinition{{
					ID:               "chapter_batch_review",
					Type:             TriggerTypeChapterBatch,
					Enabled:          true,
					NotifyPolicy:     NotifyPolicyInbox,
					ChapterBatchSize: 5,
				}},
				SessionStrategy: SessionStrategyPerRun,
			},
		},
	}
}
