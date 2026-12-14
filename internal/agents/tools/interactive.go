package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"denova/internal/interactive"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/invopop/jsonschema"
)

const (
	SubmitInteractiveTurnToolName            = "submit_interactive_turn"
	recommendedTurnStateChangesPerSubmission = 24
)

type searchStoryHistoryInput struct {
	Keywords     []string `json:"keywords,omitempty" jsonschema:"description=Character, location, item, clue, or event keywords to search. Every keyword participates in matching. Omit to browse recent turns."`
	Match        string   `json:"match,omitempty" jsonschema:"description=Keyword matching: any matches at least one keyword; all requires every keyword. Default any."`
	BeforeTurnID string   `json:"before_turn_id,omitempty" jsonschema:"description=Search only current-branch history before this turn_id, preventing the current turn from being treated as an earlier fact."`
	Limit        int      `json:"limit,omitempty" jsonschema:"minimum=1,description=Desired page size, default 8. The shared tool-result byte budget may reduce the actual result count."`
	Cursor       string   `json:"cursor,omitempty" jsonschema:"description=Opaque next_cursor from the previous page; valid only for an identical search."`
}

type interactiveTurnCheckToolInput struct {
	Action       string                            `json:"action" jsonschema_description:"The action the player actually attempts this turn."`
	Intent       string                            `json:"intent" jsonschema_description:"The goal the player intends to achieve through this action."`
	Challenge    string                            `json:"challenge" jsonschema_description:"The risk, obstacle, or conflict requiring a fixed d20 ruling."`
	Cost         string                            `json:"cost" jsonschema_description:"Potential consequences such as failure, exposure, resource use, or relationship loss."`
	State        string                            `json:"state" jsonschema_description:"Only visible state, resources, position, relationships, or constraints directly relevant to this check."`
	Adjudication interactive.TurnCheckAdjudication `json:"adjudication,omitempty"`
	Rule         interactive.TurnCheckRule         `json:"rule,omitempty"`
	Bonuses      []interactive.TurnCheckBonus      `json:"bonuses,omitempty"`
	Difficulty   string                            `json:"difficulty" jsonschema:"enum=very_easy,enum=easy,enum=normal,enum=hard,enum=very_hard"`
	Outcomes     struct {
		CriticalSuccess struct {
			Result string `json:"result" jsonschema_description:"Final consequence that prose must follow when this tier is selected."`
		} `json:"critical_success"`
		Success struct {
			Result string `json:"result" jsonschema_description:"Final consequence that prose must follow when this tier is selected."`
		} `json:"success"`
		Failure struct {
			Result string `json:"result" jsonschema_description:"Final consequence that prose must follow when this tier is selected."`
		} `json:"failure"`
		CriticalFailure struct {
			Result string `json:"result" jsonschema_description:"Final consequence that prose must follow when this tier is selected."`
		} `json:"critical_failure"`
	} `json:"outcomes"`
}

func newInteractiveHistoryTools(ctx InteractiveContext) ([]agenttool.ToolDefinition, error) {
	ctx.StoryID, ctx.BranchID = strings.TrimSpace(ctx.StoryID), strings.TrimSpace(ctx.BranchID)
	if ctx.MaxResultBytes <= 0 {
		ctx.MaxResultBytes = defaultToolResultMaxBytes
	}
	if ctx.Store == nil || ctx.StoryID == "" {
		return nil, nil
	}
	t, err := agenttool.InferTool("search_story_history",
		"Search committed historical turns on the current branch. Turn events are the source of historical truth. Results contain only bounded player actions, narrative excerpts, state changes, and exact turn_id values and can be rebuilt from the event log. Use this to continue earlier characters, locations, clues, promises, or causality. Never treat results as current Actor State or future Director planning.",
		func(_ context.Context, in searchStoryHistoryInput) (string, error) {
			res, err := ctx.Store.SearchStoryHistory(ctx.StoryID, ctx.BranchID, interactive.StoryHistorySearchRequest{
				Keywords: in.Keywords, Match: in.Match, BeforeTurnID: in.BeforeTurnID, Limit: in.Limit, Cursor: in.Cursor, MaxBytes: ctx.MaxResultBytes,
			})
			if err != nil {
				return "", err
			}
			b, err := json.Marshal(res)
			return string(b), err
		})
	if err != nil {
		return nil, err
	}
	desc := BoundedRecoverableReadDescriptor(ToolSourceHistory, "", agentschema.ToolResultRecoveryRerun)
	desc.MaxResultBytes = ctx.MaxResultBytes
	def, err := Define(t, desc)
	return []agenttool.ToolDefinition{def}, err
}

// NewInteractiveTurn builds the rule-resolution and turn-submission tools for one story-scoped Agent run.
func NewInteractiveTurn(ctx InteractiveContext) ([]agenttool.ToolDefinition, error) {
	return newInteractiveTurnTools(ctx)
}

func newInteractiveTurnTools(ctx InteractiveContext) ([]agenttool.ToolDefinition, error) {
	if ctx.PrepareTurn == nil && ctx.SubmitTurnResult == nil {
		return nil, nil
	}
	defs := make([]agenttool.ToolDefinition, 0, 2)
	if ctx.PrepareTurn != nil {
		desc := strings.Join([]string{
			"Execute one fixed d20 rule check for this turn. The Interactive Agent provides the action, intent, challenge, cost, relevant current state, pre-roll adjudication, runtime bonus sources and values, difficulty, and critical-success/success/failure/critical-failure consequences. This tool rolls, applies advantage or disadvantage, computes the target, resolves the tier, and returns the selected final consequence.",
			"Protocol: difficulty is very_easy/easy/normal/hard/very_hard; use normal for ordinary difficulty, never medium/moderate. adjudication explains why a check is required, the stakes, the difficulty basis, and the advantage/disadvantage basis. State references use actor_id + field_id in state_refs. rule is optional; when present, template is dice_check and roll_mode is normal/advantage/disadvantage. When a TRPG rule catalog is available, provide its exact template_id; the backend resolves fixed template values and audit metadata.",
			"When context provides a TRPG check configuration, first use trigger, must_check_examples, and skip_check_examples to decide whether to check, then use difficulty_guidance for difficulty/bonuses. The four outcomes describe narrative consequences only and do not include state operations.",
			"When state_bindings are available, choose binding_id and provide actor_id plus target_actor_id when needed. The tool reads Actor State to calculate binding modifiers and outcome_state_changes; do not calculate them again. narrative_state_refs only help write the four outcomes.*.result values before the roll.",
			`Minimal example: {"action":"pick the lock","intent":"enter the warehouse","challenge":"open it before the patrol arrives","cost":"failure reveals the intrusion","state":"The protagonist has simple tools.","adjudication":{"reason":"Time pressure and failure would change the alert state.","stakes":"Failure brings the patrol closer.","difficulty_reason":"The old lock is simple but a patrol is nearby, so use normal difficulty.","roll_mode_reason":"The tools fit but the environment is tense, so roll normally.","state_refs":[{"actor_id":"Rowan","field_id":"stamina"}]},"rule":{"template_id":"dm-osr-player-skill","label":"OSR player-skill priority","failure_policy":"blocked"},"bonuses":[{"kind":"equipment","reason":"Simple lock-picking tools","value":2}],"difficulty":"normal","outcomes":{"critical_success":{"result":"Open it silently and find an extra clue."},"success":{"result":"Open it, but lose time."},"failure":{"result":"The lock stays shut and the patrol draws closer."},"critical_failure":{"result":"The tool breaks and alerts the patrol."}}}`,
		}, "\n")
		t, err := agenttool.InferTool("prepare_interactive_turn", desc, func(callCtx context.Context, in interactiveTurnCheckToolInput) (agentschema.ToolResult, error) {
			res, err := ctx.PrepareTurn(callCtx, interactive.TurnCheckRequest{
				Action: in.Action, Intent: in.Intent, Challenge: in.Challenge, Cost: in.Cost, State: in.State,
				Adjudication: in.Adjudication, Rule: in.Rule, Bonuses: in.Bonuses, Difficulty: in.Difficulty,
				Outcomes: interactive.TurnCheckOutcomes{
					CriticalSuccess: interactive.TurnCheckOutcome{Result: in.Outcomes.CriticalSuccess.Result},
					Success:         interactive.TurnCheckOutcome{Result: in.Outcomes.Success.Result},
					Failure:         interactive.TurnCheckOutcome{Result: in.Outcomes.Failure.Result},
					CriticalFailure: interactive.TurnCheckOutcome{Result: in.Outcomes.CriticalFailure.Result},
				},
			})
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			modelData, err := json.MarshalIndent(res.ModelToolOutput(), "", "  ")
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			displayData, err := json.MarshalIndent(res.ToolOutput(), "", "  ")
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			return agentschema.ToolResult{ModelContent: string(modelData), DisplayContent: string(displayData), Details: json.RawMessage(displayData), Status: agentschema.ToolResultSuccess}, nil
		})
		if err != nil {
			return nil, err
		}
		def, err := Define(t, interactiveStoryWorkflowDescriptor())
		if err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	if ctx.SubmitTurnResult != nil {
		stage := "When stage characters are enabled, select matching enabled Lore images for characters present in the final scene established by this turn's prose, including the opening. Include presentation.characters in the first submission for characters entering the scene or changing images; remove characters who have left with {item_id,asset_id:null}. Mere mentions, memories, and off-scene characters do not establish presence. Preserve unchanged images, and omit characters with no matching available image rather than inventing references. Choose each image using its metadata and the prose; image metadata does not establish story facts. Background changes are optional and allowed only when stage background is enabled. When ambient is enabled, select one available local audio asset for the final scene with presentation.ambient, omit an unchanged track, or use ambient:null to clear it. Audio never changes in response to a mere mention or memory. Use exact item_id and asset_id pairs from the injected catalog or Lore material tools. Omit unchanged slots; background:null clears the background, and characters:[] preserves the cast. Never put presentation tags in prose. Invalid media changes are ignored without retrying the turn. Respect disabled layers and choose one final stage per turn, not a timeline."
		if ctx.PresentationSelectedByHost {
			stage = "Stage media are selected automatically after submission. Focus on prose and state; do not select or submit stage media."
		}
		desc := strings.Join([]string{
			"After outputting all player-visible prose, submit this turn's state_changes and choices through one entry point. Include both in the first call. The current runtime context states whether Game Agent planning is enabled. When ready=false, resubmit only fields named by retry_modules; accepted modules are retained. End immediately when ready=true without repeating or rewriting prose.",
			"When initialize_story_state_schema is available, finalize the schema draft before prose. The first state_changes must fill every field in initialization_guide.required_state_changes together with other major state established by prose. Do not use empty, unset, unknown, or pending placeholders. This tool does not replace schema initialization.",
			fmt.Sprintf("Submit state_changes as a native JSON array, never as a JSON.stringify string. A normal turn should usually stay within %d items; this is not a validation limit, and a complex opening or genuinely larger fact set may exceed it. Never drop important state established by prose merely to reduce the count. Each item uses exactly one operation: replace={op,actor_id,field_id,value,optional subpath}, delta={op,actor_id,field_id,value,optional subpath}, create={op,actor_id,template_id,name,optional role/description/initial_state}, or archive/restore={op,actor_id,reason}. create has no field_id, subpath, or value. Put every initial field for a new Actor in one create.initial_state instead of replacing fields before creation. archive is only for an Actor confirmed dead or permanently gone whose history must remain; restore is only for returning an archived Actor. Both require established factual reasons and must not be inferred automatically from health or narrative wording. Include only fields changed in prose, use exact IDs from the Actor State Handbook, and do not repeat fields consumed by RuleResolution.", recommendedTurnStateChangesPerSubmission),
			"For create, choose an applicable template and supply the Actor's display name. Use the established system IDs story and world for their state objects. For new characters, actor_id must equal name in the story language. Copy existing IDs exactly.",
			"If the story Actor uses story_context, set 当前事件 every turn when defined. Initialize 当前详细地点 when defined and unset, and update it when the location changes. If creating story, put these values in create.initial_state.",
			"choices must match the prose ending and contain exactly the number of distinct suggestions configured for the current story. Submit an empty array only for a terminal turn whose prepare_interactive_turn result has terminal_candidate.",
			"When a module is rejected, repair the same intended state facts. Do not bypass validation by deleting an important character, ability, item, location, or situation already established in prose. You may merge a new Actor's initial_state or compress redundant descriptions.",
			fmt.Sprintf("When planning is enabled, plan_update maintains private future intent as Markdown up to %d bytes. If no plan exists, initialize it with mode=replace_document and follow the injected planning template. For routine changes to an existing modular plan, prefer mode=replace_sections and send only changed section bodies; headings must copy existing unique H2 text exactly. Use replace_document for major replans or any heading, order, or module change. Otherwise omit plan_update while the plan remains useful. Valid sibling section edits are retained when another section is rejected, so retry only retry_sections. When planning is disabled, omit plan_update.", 64*1024),
			stage,
			"Use the current turn's Actor State Handbook as the authority for the complete parameter template, available IDs, field types, and the number of choices placeholders matching this story's choice_count.",
		}, "\n")
		t, err := newSubmitInteractiveTurnTool(desc, ctx.SubmitTurnResult, ctx.RequestTurnCompletion, ctx.PresentationSelectedByHost)
		if err != nil {
			return nil, err
		}
		def, err := Define(t, interactiveStoryWorkflowDescriptor())
		if err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	return defs, nil
}

type submitInteractiveTurnToolSchema struct {
	Presentation *interactive.PresentationPatchSchema `json:"presentation,omitempty" jsonschema_description:"Stage changes for this completed turn. When characters are enabled and matching Lore images exist, submit changes for characters present in the final scene. Omit unchanged slots. Omission and invalid references preserve the previous stage. This field never blocks turn readiness."`
	StateChanges []interactive.TurnStateChangeInput   `json:"state_changes,omitempty" jsonschema_description:"Incremental Actor state changes established by this turn's prose. Submit a native JSON array, never a serialized string. Submit an empty array when nothing changed."`
	Choices      []string                             `json:"choices,omitempty" jsonschema_description:"The configured number of distinct next-action suggestions. Use an empty array only when RuleResolution declared terminal_candidate."`
	PlanUpdate   *interactive.TurnPlanUpdateInput     `json:"plan_update,omitempty" jsonschema_description:"Only when Game Agent planning is enabled. Initialize or restructure with replace_document; routinely update existing unique H2 bodies with replace_sections. Omit while the current plan remains useful."`
}

type submitInteractiveTurnTool struct {
	info              *agentschema.ToolInfo
	submit            func(context.Context, interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error)
	requestCompletion func(context.Context) bool
}

func newSubmitInteractiveTurnTool(desc string, submit func(context.Context, interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error), requestCompletion func(context.Context) bool, hostSelected bool) (agenttool.Tool, error) {
	info, err := agenttool.GoStruct2ToolInfo[submitInteractiveTurnToolSchema](SubmitInteractiveTurnToolName, desc)
	if err != nil {
		return nil, err
	}
	params, err := info.ParamsOneOf.ToJSONSchema()
	if err != nil {
		return nil, err
	}
	if params == nil || params.Properties == nil {
		return nil, fmt.Errorf("submit_interactive_turn schema missing root properties")
	}
	sc, ok := params.Properties.Get("state_changes")
	if !ok || sc == nil {
		return nil, fmt.Errorf("submit_interactive_turn schema missing state_changes")
	}
	sc.Description = fmt.Sprintf("%s A normal turn should usually stay within %d items; this is not a validation limit, and a complex opening or genuinely larger fact set may exceed it.", strings.TrimSpace(sc.Description), recommendedTurnStateChangesPerSubmission)
	pres, _ := params.Properties.Get("presentation")
	pres.Comments = "agent:independent-batch-item"
	bg, _ := pres.Properties.Get("background")
	amb, _ := pres.Properties.Get("ambient")
	chars, _ := pres.Properties.Get("characters")
	for _, ref := range []*jsonschema.Schema{bg, amb, chars.Items} {
		asset, _ := ref.Properties.Get("asset_id")
		asset.Type, asset.AnyOf = "", []*jsonschema.Schema{{Type: "string"}, {Type: "null"}}
	}
	for _, slot := range []*jsonschema.Schema{bg, amb} {
		slot.Type, slot.AnyOf = "", []*jsonschema.Schema{{Type: "object"}, {Type: "null"}}
	}
	if hostSelected {
		params.Properties.Delete("presentation")
	}
	info.ParamsOneOf = agentschema.NewParamsOneOfByJSONSchema(params)
	return &submitInteractiveTurnTool{info: info, submit: submit, requestCompletion: requestCompletion}, nil
}

func (t *submitInteractiveTurnTool) Info(context.Context) (*agentschema.ToolInfo, error) {
	return t.info, nil
}

func (t *submitInteractiveTurnTool) Run(ctx context.Context, args string, _ ...agenttool.ToolOption) (agentschema.ToolResult, error) {
	receipt, err := t.submit(ctx, interactive.DecodeInteractiveTurnSubmissionInput(args))
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	if receipt.Ready {
		req := t.requestCompletion != nil && t.requestCompletion(ctx)
		slog.InfoContext(ctx, fmt.Sprintf("[interactive-turn] accepted all result modules completion_requested=%t", req))
	}
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	res := agentschema.TextToolResult(string(data))
	res.Details = data
	return res, nil
}

func newInteractiveProtagonistTools(ctx InteractiveContext) ([]agenttool.ToolDefinition, error) {
	if ctx.SelectStoryProtagonist == nil {
		return nil, nil
	}
	type in struct {
		LoreItemID string `json:"lore_item_id" jsonschema_description:"Exact stable ID of any enabled character entry from the provided Lore character catalog. A protagonist tag is not required."`
	}
	t, err := agenttool.InferTool("select_story_protagonist",
		"Select the player-controlled protagonist during an unresolved opening. Choose any enabled Lore character that best fits the story premise, not only a character tagged protagonist. Call this exactly once before opening prose; the backend validates the ID and freezes a story-owned snapshot.",
		func(callCtx context.Context, arg in) (string, error) {
			selected, err := ctx.SelectStoryProtagonist(callCtx, arg.LoreItemID)
			if err != nil {
				return "", err
			}
			b, err := json.MarshalIndent(selected, "", "  ")
			if err != nil {
				return "", fmt.Errorf("serialize selected story protagonist: %w", err)
			}
			return string(b), nil
		})
	if err != nil {
		return nil, err
	}
	def, err := Define(t, interactiveStoryWorkflowDescriptor())
	return []agenttool.ToolDefinition{def}, err
}

type openingStateSchemaBatchToolInput struct {
	Summary  string `json:"summary,omitempty" jsonschema_description:"Brief summary of this opening state-schema review."`
	Items    []struct {
		ItemID       string   `json:"item_id" jsonschema_description:"Stable unique idempotency ID using only letters, digits, dots, underscores, colons, or hyphens."`
		DependsOn    []string `json:"depends_on,omitempty" jsonschema:"maxItems=16" jsonschema_description:"Other item_id values this item depends on."`
		Summary      string   `json:"summary,omitempty" jsonschema_description:"Brief summary of this item's review or structural change."`
		Requirements []struct {
			Source struct {
				Kind string `json:"kind" jsonschema:"enum=opening,enum=lore,enum=trpg" jsonschema_description:"Source kind. Use opening for the opening draft, lore only for material already read, and trpg for rule templates."`
				ID   string `json:"id" jsonschema_description:"Stable source ID. When kind=opening, use opening-draft exactly."`
			} `json:"source"`
			Requirement  string   `json:"requirement,omitempty" jsonschema_description:"Why this story needs to retain, add, or replace this long-lived state field, or why an inherited field is unsuitable. For remove/ignored, a non-empty reason is reused if this is accidentally omitted; other decisions still require it."`
			ValuePolicy  string   `json:"value_policy" jsonschema:"enum=schema_only" jsonschema_description:"Always schema_only for the opening structure tool. Do not set Actor values here."`
			ExpectedType string   `json:"expected_type,omitempty" jsonschema:"enum=number,enum=string,enum=bool,enum=enum,enum=object,enum=list" jsonschema_description:"Required for covered/add/replace and must match the target field type. May be omitted for remove/ignored."`
			Min          *float64 `json:"min,omitempty" jsonschema_description:"Provide only when the source explicitly requires a numeric lower bound and it matches the target field."`
			Max          *float64 `json:"max,omitempty" jsonschema_description:"Provide only when the source explicitly requires a numeric upper bound and it matches the target field."`
			Decision     string   `json:"decision" jsonschema:"enum=covered,enum=add,enum=replace,enum=remove,enum=ignored" jsonschema_description:"covered retains an existing field; add/replace/remove require a matching template_ops field operation; ignored excludes the source requirement from long-lived state."`
			TemplateID   string   `json:"template_id,omitempty" jsonschema_description:"Required for covered/add/replace/remove. Copy the Template ID exactly from the Actor State Handbook."`
			FieldID      string   `json:"field_id,omitempty" jsonschema_description:"Required for covered/add/replace/remove. Copy the target Field ID exactly; for add, provide the new Field ID."`
			Reason       string   `json:"reason,omitempty" jsonschema_description:"Required for remove/ignored. For other decisions, use only when a tradeoff needs explanation."`
		} `json:"requirements" jsonschema:"minItems=1,maxItems=64" jsonschema_description:"Self-contained sourced field reviews. covered/add/replace require template_id, field_id, and expected_type. remove requires the existing template_id, field_id, and reason."`
		Adaptation struct {
			Summary     string                                   `json:"summary,omitempty" jsonschema_description:"Brief summary of the structural diff."`
			TemplateOps []interactive.ActorStateTemplateSchemaOp `json:"template_ops,omitempty" jsonschema:"maxItems=64" jsonschema_description:"Smallest template and field diff needed for this item's requirements; use an empty array for covered."`
		} `json:"adaptation" jsonschema_description:"Only template_ops are allowed. Create Actors and set values later through submit_interactive_turn.state_changes."`
	} `json:"items" jsonschema_description:"Independent proposal items newly submitted or retried in this call. The backend returns accepted/rejected/blocked per item; resend only failed items."`
	Finalize bool `json:"finalize" jsonschema_description:"Whether to complete the draft after this batch succeeds. The backend cannot finalize while any item is rejected or blocked."`
}

func newInteractiveOpeningStateSchemaTools(ctx InteractiveContext) ([]agenttool.ToolDefinition, error) {
	if ctx.SubmitStateSchemaBatch == nil {
		return nil, nil
	}
	desc := strings.Join([]string{
		"Before opening-turn prose only, incrementally stage this story's state templates and field structure. The model-visible input is an opening-only, structure-only contract. Do not submit Actors, initial_actor_ops, or actor_ops.",
		"The opening draft source must be exactly source={\"kind\":\"opening\",\"id\":\"opening-draft\"}. value_policy is always schema_only. covered/add/replace require the existing or target template_id, field_id, and a valid expected_type. remove requires the existing template_id, field_id, reason, and matching field removal operation.",
		"Structural requirements and template_ops use Template IDs from the state handbook, never Actor IDs. For example, story is an actor_id whose template_id is story_context. The backend normalizes only misuse that maps uniquely from an initial Actor and always stores the canonical Template ID.",
		interactive.OpeningStateSchemaFieldSelectionRules,
		"Express friendship, romance, family, mentorship, rivalry, hostility, and other relationship stages according to their story semantics; never derive them automatically from affinity.",
		"Use a covered review for a concrete field with empty template_ops only when no independent structural need exists. The tool returns accepted, rejected, and blocked per item. Retry only failed items and output opening prose only after finalized=true.",
		"A finalized receipt includes initialization_guide. auto_initialized_fields are already covered by template defaults or initial Actor values. required_state_changes lists exact actor_id, template_id, field_id, and type values that the first submit_interactive_turn must fill together. Do not use empty, unset, unknown, or pending placeholders.",
		"The draft is never written alone. Structure, prose, every initial field, and choices persist atomically only when all pass. Create Actors and set all initial values later through submit_interactive_turn.state_changes.",
	}, "\n")
	t, err := agenttool.InferTool("initialize_story_state_schema", desc, func(callCtx context.Context, in openingStateSchemaBatchToolInput) (string, error) {
		raw, err := json.Marshal(in)
		if err != nil {
			return "", err
		}
		var batch interactive.ActorStateSchemaBatch
		if err := json.Unmarshal(raw, &batch); err != nil {
			return "", err
		}
		for i := range batch.Items {
			for ti := range batch.Items[i].Adaptation.TemplateOps {
				for fi := range batch.Items[i].Adaptation.TemplateOps[ti].FieldOps {
					fop := &batch.Items[i].Adaptation.TemplateOps[ti].FieldOps[fi]
					if (fop.Op == "add" || fop.Op == "replace") && strings.TrimSpace(fop.Field.Type) != "bool" {
						if _, isBool := fop.Field.Default.(bool); isBool {
							fop.Field.Default = nil
						}
					}
				}
			}
			for ri := range batch.Items[i].Requirements {
				r := &batch.Items[i].Requirements[ri]
				if strings.TrimSpace(r.Requirement) == "" && (r.Decision == "remove" || r.Decision == "ignored") {
					r.Requirement = r.Reason
				}
			}
		}
		res, err := ctx.SubmitStateSchemaBatch(callCtx, batch)
		if err != nil {
			return "", err
		}
		b, err := json.MarshalIndent(res, "", "  ")
		return string(b), err
	})
	if err != nil {
		return nil, err
	}
	def, err := Define(t, interactiveStoryWorkflowDescriptor())
	return []agenttool.ToolDefinition{def}, err
}
