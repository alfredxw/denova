package interactive

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"denova/internal/interactive/modulelib"
	"denova/internal/presetlayout"
)

const (
	gamePlanningTemplateVersion            = 1
	DefaultGamePlanningTemplateID          = "default"
	MaxGamePlanningTemplateSections        = 64
	maxGamePlanningSectionTitleBytes       = 256
	maxGamePlanningSectionDescriptionBytes = 16 * 1024
)

var ErrGamePlanningTemplateRevisionConflict = errors.New("planning template changed elsewhere; reload before saving")

// GamePlanningSection is one ordered planning concern. The ID is stable UI
// identity; only Title and Description are projected into model-visible Markdown.
type GamePlanningSection struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// GamePlanningTemplate is a reusable outline for a story's current plan.
type GamePlanningTemplate struct {
	Version           int                   `json:"version"`
	ID                string                `json:"id"`
	Name              string                `json:"name"`
	Description       string                `json:"description"`
	Sections          []GamePlanningSection `json:"sections"`
	Path              string                `json:"path,omitempty"`
	Custom            bool                  `json:"custom"`
	BuiltinOverridden bool                  `json:"builtin_overridden,omitempty"`
	Invalid           bool                  `json:"invalid,omitempty"`
	Error             string                `json:"error,omitempty"`
	CreatedAt         string                `json:"created_at,omitempty"`
	UpdatedAt         string                `json:"updated_at,omitempty"`
	Revision          string                `json:"revision,omitempty"`
}

type GamePlanningTemplateLibrary struct {
	*modulelib.Library[GamePlanningTemplate]
}

func NewGamePlanningTemplateLibrary(novaDir string) *GamePlanningTemplateLibrary {
	return &GamePlanningTemplateLibrary{
		Library: modulelib.New(modulelib.Spec[GamePlanningTemplate]{
			Dir: presetlayout.GamePlanning(strings.TrimSpace(novaDir)), DefaultID: DefaultGamePlanningTemplateID,
			TypeLabel: "planning template", RevisionConflictErr: ErrGamePlanningTemplateRevisionConflict,
			DisallowBuiltinCreate: true, Builtins: builtinGamePlanningTemplates,
			NormalizeID:   NormalizeGamePlanningTemplateID,
			ValidateID:    func(id string) error { return validateDirectorModuleID(id, "planning template") },
			NewID:         func(t GamePlanningTemplate) string { return newGamePlanningTemplateID(t.Name) },
			ValidateWrite: validateGamePlanningTemplateWriteBounds,
			Normalize:     normalizeGamePlanningTemplate, Validate: validateGamePlanningTemplate,
			KeepBuiltin: func(cur, b GamePlanningTemplate, _ int, _ func() bool) bool {
				return cur.BuiltinOverridden || cur.Version == b.Version
			},
		}),
	}
}

func NormalizeGamePlanningTemplateID(id string) string { return NormalizeStoryDirectorID(id) }

func IsBuiltinGamePlanningTemplateID(id string) bool {
	_, ok := builtinGamePlanningTemplateByID(NormalizeGamePlanningTemplateID(id))
	return ok
}

func normalizeGamePlanningTemplate(item GamePlanningTemplate) GamePlanningTemplate {
	item.Version, item.ID = gamePlanningTemplateVersion, NormalizeGamePlanningTemplateID(item.ID)
	item.Name, item.Description = strings.TrimSpace(item.Name), strings.TrimSpace(item.Description)
	sections, usedIDs := make([]GamePlanningSection, 0, len(item.Sections)), map[string]bool{}
	for index, section := range item.Sections {
		section.Title, section.Description = strings.Join(strings.Fields(section.Title), " "), strings.TrimSpace(section.Description)
		baseID := firstNonEmptyString(NormalizeGamePlanningTemplateID(section.ID), NormalizeGamePlanningTemplateID(section.Title), fmt.Sprintf("section-%d", index+1))
		section.ID = baseID
		for suffix := 2; usedIDs[section.ID]; suffix++ {
			section.ID = fmt.Sprintf("%s-%d", baseID, suffix)
		}
		usedIDs[section.ID] = true
		sections = append(sections, section)
	}
	item.Sections = sections
	return item
}

func validateGamePlanningTemplateWriteBounds(item GamePlanningTemplate) error {
	if len([]byte(strings.TrimSpace(item.Name))) > 256 {
		return errors.New("planning template name exceeds 256 bytes")
	}
	if len([]byte(strings.TrimSpace(item.Description))) > 1024 {
		return errors.New("planning template description exceeds 1024 bytes")
	}
	if len(item.Sections) > MaxGamePlanningTemplateSections {
		return fmt.Errorf("planning template may contain at most %d sections", MaxGamePlanningTemplateSections)
	}
	for _, section := range item.Sections {
		if len([]byte(strings.TrimSpace(section.Title))) > maxGamePlanningSectionTitleBytes {
			return fmt.Errorf("planning section title exceeds %d bytes", maxGamePlanningSectionTitleBytes)
		}
		if len([]byte(strings.TrimSpace(section.Description))) > maxGamePlanningSectionDescriptionBytes {
			return fmt.Errorf("planning section description exceeds %d bytes", maxGamePlanningSectionDescriptionBytes)
		}
	}
	return nil
}

func validateGamePlanningTemplate(item GamePlanningTemplate) error {
	if err := validateDirectorModuleID(item.ID, "planning template"); err != nil {
		return err
	}
	if err := validateGamePlanningTemplateWriteBounds(item); err != nil {
		return err
	}
	if strings.TrimSpace(item.Name) == "" {
		return errors.New("planning template name is required")
	}
	if len(item.Sections) == 0 {
		return errors.New("planning template requires at least one section")
	}
	seenTitles := map[string]bool{}
	for _, section := range item.Sections {
		title := strings.TrimSpace(section.Title)
		if title == "" {
			return errors.New("planning section title is required")
		}
		if key := strings.ToLower(title); seenTitles[key] {
			return fmt.Errorf("planning section titles must be unique: %s", section.Title)
		} else {
			seenTitles[key] = true
		}
	}
	if len([]byte(RenderGamePlanningTemplateMarkdown(item))) > StoryContextMaxBytes {
		return fmt.Errorf("rendered planning template exceeds %d bytes", StoryContextMaxBytes)
	}
	return nil
}

func newGamePlanningTemplateID(name string) string {
	base := NormalizeGamePlanningTemplateID(name)
	if base == "" || IsBuiltinGamePlanningTemplateID(base) {
		base = "planning-template"
	}
	return fmt.Sprintf("%s-%d", base, time.Now().UTC().Unix())
}

// RenderGamePlanningTemplateMarkdown projects structured sections into Markdown.
func RenderGamePlanningTemplateMarkdown(item GamePlanningTemplate) string {
	item = normalizeGamePlanningTemplate(item)
	var sb strings.Builder
	for index, section := range item.Sections {
		if index > 0 {
			sb.WriteString("\n\n")
		}
		fmt.Fprintf(&sb, "## %s", section.Title)
		if section.Description != "" {
			sb.WriteString("\n\n")
			sb.WriteString(section.Description)
		}
	}
	return strings.TrimSpace(sb.String())
}

// GamePlanningGuideMarkdown projects the selected outline and story-owned
// optional event material into stable English model context.
func GamePlanningGuideMarkdown(item GamePlanningTemplate, eventPackages []EventPackage, limitBytes int) string {
	item = normalizeGamePlanningTemplate(item)
	if len(item.Sections) == 0 {
		item = DefaultGamePlanningTemplate()
	}
	var sb strings.Builder
	sb.WriteString("### Planning document template\n\n")
	sb.WriteString("Use the ordered outline below as a mutable adventure blueprint for the current branch. Preserve every ATX H2 heading so routine turns can update section bodies independently. Plan future direction, setups, entrances, exits, event windows, likely responses, and payoffs; give the active arc and next few candidate scenes more detail than distant material. Use committed history, Actor State, Lore, and user intent only as constraints, never as content to summarize. Remove completed or invalid material instead of archiving it here. Do not duplicate exact state values or action-choice labels. Section descriptions are planning guidance, not established canon or a fixed plot.\n\n")
	sb.WriteString(RenderGamePlanningTemplateMarkdown(item))
	for _, pkg := range eventPackages {
		if !pkg.Enabled {
			continue
		}
		for _, card := range pkg.Events {
			if card.Enabled && strings.TrimSpace(card.DescriptionMarkdown) != "" {
				fmt.Fprintf(&sb, "\n\n### Optional event material: %s / %s\n\n%s", strings.TrimSpace(pkg.Name), strings.TrimSpace(card.TypeName), strings.TrimSpace(card.DescriptionMarkdown))
			}
		}
	}
	return trimBytes(strings.TrimSpace(sb.String()), limitBytes)
}

func DefaultGamePlanningTemplate() GamePlanningTemplate {
	item, _ := builtinGamePlanningTemplateByID(DefaultGamePlanningTemplateID)
	return item
}

func builtinGamePlanningTemplateByID(id string) (GamePlanningTemplate, bool) {
	for _, item := range builtinGamePlanningTemplates() {
		if item.ID == id {
			return item, true
		}
	}
	return GamePlanningTemplate{}, false
}

func builtinGamePlanningTemplates() []GamePlanningTemplate {
	pt := func(id, name, desc string, secs [][3]string) GamePlanningTemplate {
		sections := make([]GamePlanningSection, 0, len(secs))
		for _, s := range secs {
			sections = append(sections, GamePlanningSection{ID: s[0], Title: s[1], Description: s[2]})
		}
		return normalizeGamePlanningTemplate(GamePlanningTemplate{Version: gamePlanningTemplateVersion, ID: id, Name: name, Description: desc, Sections: sections})
	}
	return []GamePlanningTemplate{
		pt("default", "Classic adventure", "A broadly applicable plan with a clear long line, flexible arcs, prepared near-term beats, and room for player-led change.", [][3]string{
			{"long-term-direction", "Long-term direction", "Define likely end states, irreversible transformations, the central dramatic question, and what must remain open to player choice. Plan possibilities rather than a fixed script."},
			{"mid-term-arcs", "Mid-term arcs", "Design the next major arcs, their prerequisites, escalation, turning points, and possible exits."},
			{"near-term-beats", "Near-term beats", "Plan the next few meaningful beats with purpose, pressure, information, consequences, and a return point for player agency."},
			{"character-deployment", "Character deployment", "Plan each important character's next useful entrance, exit, intervention, relationship movement, and independent action."},
			{"threads-and-payoffs", "Threads and payoffs", "Schedule open promises, clues, mysteries, threats, debts, setups, and their plausible payoff windows."},
			{"branch-possibilities", "Branch possibilities", "Preserve distinct responses to plausible player directions. State what can change, what remains invariant, and how preparation can be recycled without forcing a route."},
			{"continuity-and-replanning", "Continuity and replanning", "Use committed history, Actor State, Lore, and user intent only as constraints. Define triggers for local adjustment or full replanning, and remove material that is completed or no longer viable."},
		}),
		pt("directed-longform", "Directed long-form", "A detailed, stable-mainline plan for progression stories, epic plots, and other narratives that need deliberate long-range structure.", [][3]string{
			{"story-promise-and-endgame", "Story promise and endgame", "Define the experience this story should ultimately deliver, the central dramatic question, likely end states, and transformations that require long preparation."},
			{"major-phase-map", "Major phase map", "Lay out the major phases or volumes in order, with the purpose, prerequisite, escalation, turning point, and exit condition of each. Keep distant phases concise until they approach."},
			{"current-arc-blueprint", "Current arc blueprint", "Detail the active arc's objective, opposition, discoveries, reversals, midpoint, climax, aftermath, and the bridges into later arcs."},
			{"near-term-scene-plan", "Near-term scene plan", "Prepare the next two to four candidate scenes with their dramatic job, location, active cast, pressure, information change, and handoff back to player agency."},
			{"character-entrances-and-exits", "Character entrances and exits", "Schedule important introductions, returns, spotlight turns, temporary absences, betrayals, deaths, and departures only when their setup and story function are ready."},
			{"setup-and-payoff-chain", "Setup and payoff chain", "Connect promises, abilities, rivals, mysteries, objects, costs, and foreshadowing to suitable reinforcement and payoff windows across phases."},
			{"deviation-and-recovery", "Deviation and recovery", "Preserve player agency by defining which milestones are movable, which functions can transfer to another scene or character, and what signals require restructuring the main line."},
		}),
		pt("character-relationships", "Character and relationships", "A character-led outline for motives, relationships, emotional turns, and ensemble pacing.", [][3]string{
			{"emotional-premise", "Emotional premise", "Define the central emotional question, the relationship experiences the story promises, and the boundaries that must remain responsive to player choice."},
			{"character-trajectories", "Character trajectories", "Plan each central character's desire, fear, contradiction, independent agenda, pressure points, and several plausible transformations."},
			{"relationship-trajectories", "Relationship trajectories", "Design the next meaningful movement in each important bond or rivalry, including setup, pressure, choice, reaction, and consequences rather than a predetermined outcome."},
			{"current-emotional-arc", "Current emotional arc", "Detail the active emotional arc's immediate tension, unspoken need, scene opportunities, turning point, and a satisfying temporary landing point."},
			{"emotional-beats", "Emotional beats", "Plan earned emotional turns with setup, pressure, choice, reaction, and space for the player to respond."},
			{"ensemble-deployment", "Ensemble deployment", "Schedule entrances, exits, reunions, absences, and spotlight rotation so relationships can breathe and the same cast does not crowd every scene."},
			{"secrets-and-boundaries", "Secrets and boundaries", "Plan when knowledge, concealment, mistaken assumptions, refusals, and personal boundaries may change, including the preparation each revelation requires."},
			{"relationship-branches", "Relationship branches", "Preserve distinct relationship outcomes driven by player choices without precommitting affection, conflict, or reconciliation."},
		}),
		pt("mystery-dread", "Mystery and dread", "A fair-clue, pressure-aware plan for mysteries, investigations, horror, and concealed-rule stories.", [][3]string{
			{"hidden-truth-and-logic", "Hidden truth and logic", "Define the concealed truth, cause, timeline, responsible forces, stakes, and any supernatural or procedural rules. Keep this as future reveal structure, not a recap of discovered facts."},
			{"revelation-ladder", "Revelation ladder", "Order the realizations needed to move from surface questions to the core truth, with prerequisites, reversals, and the decision each revelation enables."},
			{"clue-network", "Clue network", "Prepare multiple perceptible clues for every decisive inference, alternative access routes, clue combinations, and ways to relocate essential information without making one route mandatory."},
			{"pressure-and-dread", "Pressure and dread", "Plan how danger, uncertainty, isolation, time pressure, cost, and moments of relief escalate without relying on arbitrary punishment or withholding all actionable information."},
			{"suspects-and-threats", "Suspects and threats", "Give suspects, witnesses, factions, and hostile forces motives, vulnerabilities, countermoves, breaking points, and independent next actions."},
			{"current-investigation-window", "Current investigation window", "Prepare the next few viable locations, conversations, tests, discoveries, and complications, including what each can reveal or put at risk."},
			{"failure-forward", "Failure-forward routes", "Design costs, partial discoveries, escalating danger, and recovery routes so failed approaches change the situation without ending the investigation in a dead end."},
			{"confrontations-and-aftermath", "Confrontations and aftermath", "Prepare several plausible confrontation, escape, exposure, containment, or survival outcomes and the evidence and choices required to earn them."},
		}),
		pt("episodic-emergent", "Episodic and emergent", "A light, adaptive plan for episodic adventures, infinite-flow structures, slice-of-life stories, and player-led open play.", [][3]string{
			{"enduring-premise", "Enduring premise", "Define the repeatable story engine, emotional or thematic center, persistent questions, and continuity promises that make varied episodes feel like one story."},
			{"season-momentum", "Season momentum", "Keep one or two loose medium-term movements that can accumulate across episodes without forcing every episode to serve a single main quest."},
			{"active-opportunities", "Active opportunities", "Prepare a small, varied pool of optional goals, invitations, destinations, problems, and relationship moments with clear stakes and expiry or transformation conditions."},
			{"next-episode-candidates", "Next episode candidates", "Detail only the next few likely episodes or scenarios enough to improvise: premise, active cast, opening pressure, possible turn, and reusable exit."},
			{"cast-rotation", "Cast rotation", "Plan recurring-character returns, guest entrances, temporary exits, pairings, and spotlight rotation so the world feels inhabited without overcrowding every episode."},
			{"world-clocks", "World clocks", "Advance a few background forces, recurring rivals, routines, or location changes independently, and choose signals that let the player notice their momentum."},
			{"continuity-seeds", "Continuity seeds", "Plant lightweight callbacks, promises, relationship changes, mysteries, and objects that may grow into later episodes without turning every seed into an obligation."},
			{"regrouping-rules", "Regrouping and replanning", "Define when to retire stale opportunities, promote an emergent thread into a main arc, return to the baseline rhythm, or rebuild the plan after a major player-led change."},
		}),
	}
}
