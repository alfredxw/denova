package interaction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type InteractionKind string

const (
	InteractionAsk        InteractionKind = "ask"
	InteractionPermission InteractionKind = "permission"
)

type LocalizedText struct {
	Chinese string `json:"zh" jsonschema:"minLength=1,maxLength=8192" jsonschema_description:"Simplified Chinese user-visible text."`
	English string `json:"en" jsonschema:"minLength=1,maxLength=8192" jsonschema_description:"English translation of the same user-visible text."`
}

type InteractionOption struct {
	Value       string `json:"value" jsonschema:"minLength=1,maxLength=256,pattern=^[A-Za-z0-9][A-Za-z0-9._:-]*$" jsonschema_description:"Stable option ID; other is reserved for the host-provided free-text choice."`
	Label       string `json:"label" jsonschema:"minLength=1,maxLength=4096" jsonschema_description:"Concise user-visible label in the same language as the user's current input."`
	Description string `json:"description,omitempty" jsonschema:"maxLength=4096" jsonschema_description:"Optional consequence or tradeoff in the same language as the user's current input."`
	Recommended bool   `json:"recommended,omitempty" jsonschema_description:"Set true on exactly one option per choice question to recommend it."`
}

type InteractionQuestion struct {
	ID            string              `json:"id" jsonschema:"minLength=1,maxLength=256,pattern=^[A-Za-z0-9][A-Za-z0-9._:-]*$" jsonschema_description:"Stable question ID used to correlate the answer."`
	Prompt        string              `json:"prompt" jsonschema:"minLength=1,maxLength=8192" jsonschema_description:"User-facing question in the same language as the user's current input."`
	Options       []InteractionOption `json:"options,omitempty" jsonschema_description:"Prefer two or three choices; use four only when every option is materially different. The host adds Other automatically."`
	Multiple      bool                `json:"multiple,omitempty" jsonschema_description:"Allow more than one listed option."`
	AllowFreeText bool                `json:"allow_free_text,omitempty" jsonschema_description:"True only for a free-text question without options."`
}

type PermissionOption struct {
	Value       string        `json:"value"`
	Label       LocalizedText `json:"label"`
	Description LocalizedText `json:"description"`
}

type PermissionChoice string

const (
	PermissionAllowOnce PermissionChoice = "allow_once"
	PermissionRemember  PermissionChoice = "remember"
	PermissionDeny      PermissionChoice = "deny"
)

type PermissionPresentation struct {
	ToolDefinitionHash string             `json:"tool_definition_hash,omitempty"`
	Tool               string             `json:"tool"`
	CallID             string             `json:"call_id"`
	Arguments          json.RawMessage    `json:"arguments"`
	Reason             LocalizedText      `json:"reason"`
	Mode               string             `json:"mode"`
	Command            string             `json:"command,omitempty"`
	Details            string             `json:"details,omitempty"`
	Cwd                string             `json:"cwd,omitempty"`
	Risk               string             `json:"risk"`
	RuleID             string             `json:"rule_id"`
	ArgsHash           string             `json:"args_hash"`
	CanRemember        bool               `json:"can_remember,omitempty"`
	RuleMatcherVersion int                `json:"rule_matcher_version,omitempty"`
	RuleMatchKey       string             `json:"rule_match_key,omitempty"`
	RuleDisplayPattern string             `json:"rule_display_pattern,omitempty"`
	Options            []PermissionOption `json:"options"`
}

type InteractionRequest struct {
	ID           string                  `json:"id"`
	Kind         InteractionKind         `json:"kind"`
	Questions    []InteractionQuestion   `json:"questions,omitempty"`
	Permission   *PermissionPresentation `json:"permission,omitempty"`
	AllowOther   bool                    `json:"allow_other,omitempty"`
	Verification *ToolEffectVerification `json:"verification,omitempty"`
}

type ToolEffectVerification struct {
	ExecutionID string          `json:"execution_id"`
	Tool        string          `json:"tool"`
	Arguments   json.RawMessage `json:"arguments"`
}

type InteractionAnswer struct {
	QuestionID string   `json:"question_id" jsonschema:"minLength=1,maxLength=256" jsonschema_description:"Question ID being answered."`
	Values     []string `json:"values,omitempty" jsonschema_description:"Selected option values for a choice question."`
	Text       string   `json:"text,omitempty" jsonschema:"maxLength=65536" jsonschema_description:"User-entered answer for a free-text or Other choice."`
}

type InteractionResponse struct {
	Answers    []InteractionAnswer `json:"answers,omitempty"`
	Permission PermissionChoice    `json:"permission,omitempty"`
	Cancelled  bool                `json:"cancelled,omitempty"`
}

type InteractionResolution struct {
	Answers    []InteractionAnswer `json:"answers,omitempty"`
	Permission PermissionChoice    `json:"permission,omitempty"`
	Cancelled  bool                `json:"cancelled,omitempty"`
}

type InteractionPolicy interface {
	Identity() agentschema.CapabilityIdentity
	ValidateRequest(context.Context, InteractionRequest) error
	Resolve(context.Context, InteractionRequest, InteractionResponse) (InteractionResolution, error)
}

type standardInteractionPolicy struct{}

const (
	maxInteractionRequestBytes      = 128 << 10
	maxInteractionStableIDBytes     = 256
	maxInteractionQuestionTextBytes = 8 << 10
	maxInteractionOptionTextBytes   = 4 << 10
	maxInteractionAnswerTextBytes   = 64 << 10
	maxInteractionChoiceOptions     = 4
)

var interactionStableIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

func (standardInteractionPolicy) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "interaction.standard", Version: 4}
}

func (standardInteractionPolicy) ValidateRequest(_ context.Context, req InteractionRequest) error {
	if err := validateInteractionStableID("Interaction Request ID", req.ID); err != nil {
		return err
	}
	switch req.Kind {
	case InteractionAsk:
		if req.Permission != nil {
			return errors.New("ask Interaction requires one to three questions")
		}
		if err := validateAskStructure(req, true); err != nil {
			return err
		}
		encoded, err := json.Marshal(req.Questions)
		if err != nil {
			return fmt.Errorf("encode ask Interaction questions: %w", err)
		}
		if len(encoded) > maxInteractionRequestBytes {
			return fmt.Errorf("ask Interaction question payload exceeds %d bytes", maxInteractionRequestBytes)
		}
	case InteractionPermission:
		p := req.Permission
		if p == nil || len(req.Questions) != 0 || strings.TrimSpace(p.Tool) == "" || strings.TrimSpace(p.CallID) == "" ||
			!json.Valid(p.Arguments) || strings.TrimSpace(p.Mode) == "" || strings.TrimSpace(p.Risk) == "" ||
			strings.TrimSpace(p.RuleID) == "" || strings.TrimSpace(p.ArgsHash) == "" {
			return errors.New("permission Interaction requires tool, call ID, and valid arguments")
		}
		if err := ValidateLocalizedText(p.Reason); err != nil {
			return fmt.Errorf("permission Interaction reason: %w", err)
		}
		want := map[string]bool{string(PermissionAllowOnce): true, string(PermissionDeny): true, string(PermissionRemember): p.CanRemember}
		seen := make(map[string]bool, len(p.Options))
		for _, opt := range p.Options {
			if !want[opt.Value] || seen[opt.Value] {
				return fmt.Errorf("permission Interaction has invalid option %q", opt.Value)
			}
			seen[opt.Value] = true
			if err := ValidateLocalizedText(opt.Label); err != nil {
				return fmt.Errorf("permission option %q label: %w", opt.Value, err)
			}
			if err := ValidateLocalizedText(opt.Description); err != nil {
				return fmt.Errorf("permission option %q description: %w", opt.Value, err)
			}
		}
		if !seen[string(PermissionAllowOnce)] || !seen[string(PermissionDeny)] || p.CanRemember != seen[string(PermissionRemember)] {
			return errors.New("permission Interaction options do not match policy choices")
		}
	default:
		return fmt.Errorf("unsupported Interaction kind %q", req.Kind)
	}
	return nil
}

func validateAskStructure(req InteractionRequest, checkText bool) error {
	if err := validateInteractionStableID("Interaction Request ID", req.ID); err != nil {
		return err
	}
	if len(req.Questions) < 1 || len(req.Questions) > 3 {
		return errors.New("ask Interaction requires one to three questions")
	}
	seenQ := make(map[string]struct{}, len(req.Questions))
	for i, q := range req.Questions {
		if err := validateInteractionStableID("ID", q.ID); err != nil {
			return fmt.Errorf("Interaction question %d: %w", i, err)
		}
		if _, dup := seenQ[q.ID]; dup {
			return fmt.Errorf("Interaction question %q is duplicated", q.ID)
		}
		seenQ[q.ID] = struct{}{}
		if checkText {
			if strings.TrimSpace(q.Prompt) == "" {
				return fmt.Errorf("Interaction question %d: prompt is required", i)
			}
			if len(q.Prompt) > maxInteractionQuestionTextBytes {
				return fmt.Errorf("Interaction question %d: prompt exceeds %d bytes", i, maxInteractionQuestionTextBytes)
			}
		}
		if len(q.Options) == 0 {
			if !q.AllowFreeText || q.Multiple {
				return fmt.Errorf("free-text question %q must allow text and cannot be multi-select", q.ID)
			}
			continue
		}
		if len(q.Options) < 2 || len(q.Options) > maxInteractionChoiceOptions {
			return fmt.Errorf("choice question %q requires two to four options", q.ID)
		}
		seenO := make(map[string]struct{}, len(q.Options))
		for _, o := range q.Options {
			if err := validateInteractionStableID("option value", o.Value); err != nil {
				return fmt.Errorf("Interaction question %q: %w", q.ID, err)
			}
			if strings.EqualFold(o.Value, "other") {
				return fmt.Errorf("option value %q is reserved for the host-provided Other choice", o.Value)
			}
			if _, dup := seenO[o.Value]; dup {
				return fmt.Errorf("option %q is duplicated", o.Value)
			}
			seenO[o.Value] = struct{}{}
			if checkText {
				if strings.TrimSpace(o.Label) == "" {
					return fmt.Errorf("Interaction question %d: option %q label is required", i, o.Value)
				}
				if o.Description != "" && strings.TrimSpace(o.Description) == "" {
					return fmt.Errorf("Interaction question %d: option %q description cannot be blank", i, o.Value)
				}
				if len(o.Label)+len(o.Description) > maxInteractionOptionTextBytes {
					return fmt.Errorf("Interaction question %d: option %q text exceeds %d bytes", i, o.Value, maxInteractionOptionTextBytes)
				}
			}
		}
	}
	return nil
}

func ValidateLocalizedText(value LocalizedText) error {
	if strings.TrimSpace(value.Chinese) == "" || strings.TrimSpace(value.English) == "" {
		return errors.New("both Chinese and English text are required")
	}
	return nil
}

func validateInteractionStableID(field, value string) error {
	if value == "" || strings.TrimSpace(value) != value || len(value) > maxInteractionStableIDBytes || !interactionStableIDPattern.MatchString(value) {
		return fmt.Errorf("%s must contain 1..%d bytes using letters, numbers, '.', '_', ':', or '-'", field, maxInteractionStableIDBytes)
	}
	return nil
}

func (policy standardInteractionPolicy) Resolve(ctx context.Context, req InteractionRequest, resp InteractionResponse) (InteractionResolution, error) {
	if err := policy.ValidateRequest(ctx, req); err != nil {
		return InteractionResolution{}, err
	}
	if resp.Cancelled {
		return InteractionResolution{Cancelled: true}, nil
	}
	switch req.Kind {
	case InteractionPermission:
		switch resp.Permission {
		case PermissionAllowOnce, PermissionRemember, PermissionDeny:
			return InteractionResolution{Permission: resp.Permission}, nil
		default:
			return InteractionResolution{}, fmt.Errorf("%w: permission response must allow once, remember, or deny", agentschema.ErrInvalidInteractionResponse)
		}
	case InteractionAsk:
		return resolveAskResolution(req, resp)
	default:
		return InteractionResolution{}, fmt.Errorf("unsupported Interaction kind %q", req.Kind)
	}
}

func ResolvePersistedStandardAsk(encoded json.RawMessage, resp InteractionResponse) (InteractionResolution, error) {
	if len(encoded) > maxInteractionRequestBytes+(4<<10) {
		return InteractionResolution{}, fmt.Errorf("persisted ask Interaction exceeds %d bytes", maxInteractionRequestBytes+(4<<10))
	}
	// Decode only structural fields so legacy persisted Ask JSON with object-typed prompts/labels still resolves.
	var stored struct {
		ID         string          `json:"id"`
		Kind       InteractionKind `json:"kind"`
		Permission json.RawMessage `json:"permission,omitempty"`
		AllowOther bool            `json:"allow_other,omitempty"`
		Questions  []struct {
			ID            string `json:"id"`
			Multiple      bool   `json:"multiple,omitempty"`
			AllowFreeText bool   `json:"allow_free_text,omitempty"`
			Options       []struct{ Value string `json:"value"` } `json:"options,omitempty"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(encoded, &stored); err != nil {
		return InteractionResolution{}, fmt.Errorf("decode persisted Ask resolution contract: %w", err)
	}
	if stored.Kind != InteractionAsk {
		return InteractionResolution{}, fmt.Errorf("persisted Interaction kind %q is not Ask", stored.Kind)
	}
	if len(stored.Permission) != 0 && string(stored.Permission) != "null" {
		return InteractionResolution{}, errors.New("persisted Ask Interaction contains a Permission presentation")
	}
	req := InteractionRequest{ID: stored.ID, Kind: InteractionAsk, AllowOther: stored.AllowOther, Questions: make([]InteractionQuestion, len(stored.Questions))}
	for i, q := range stored.Questions {
		opts := make([]InteractionOption, len(q.Options))
		for j, o := range q.Options {
			opts[j].Value = o.Value
		}
		req.Questions[i] = InteractionQuestion{ID: q.ID, Options: opts, Multiple: q.Multiple, AllowFreeText: q.AllowFreeText}
	}
	if err := validateAskStructure(req, false); err != nil {
		return InteractionResolution{}, err
	}
	if resp.Cancelled {
		return InteractionResolution{Cancelled: true}, nil
	}
	return resolveAskResolution(req, resp)
}

func resolveAskResolution(req InteractionRequest, resp InteractionResponse) (res InteractionResolution, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("%w: %w", agentschema.ErrInvalidInteractionResponse, err)
		}
	}()
	questions := make(map[string]InteractionQuestion, len(req.Questions))
	for _, q := range req.Questions {
		questions[q.ID] = q
	}
	answers := make(map[string]InteractionAnswer, len(resp.Answers))
	for _, ans := range resp.Answers {
		if len(ans.Text) > maxInteractionAnswerTextBytes {
			return InteractionResolution{}, fmt.Errorf("custom answer for %q exceeds %d bytes", ans.QuestionID, maxInteractionAnswerTextBytes)
		}
		q, exists := questions[ans.QuestionID]
		if !exists {
			return InteractionResolution{}, fmt.Errorf("answer targets unknown question %q", ans.QuestionID)
		}
		if _, dup := answers[ans.QuestionID]; dup {
			return InteractionResolution{}, fmt.Errorf("question %q has multiple answers", ans.QuestionID)
		}
		allowed := make(map[string]struct{}, len(q.Options))
		for _, o := range q.Options {
			allowed[o.Value] = struct{}{}
		}
		if !q.Multiple && len(ans.Values) > 1 {
			return InteractionResolution{}, fmt.Errorf("question %q accepts one option", ans.QuestionID)
		}
		seen := make(map[string]struct{}, len(ans.Values))
		for _, v := range ans.Values {
			if _, ok := allowed[v]; !ok {
				return InteractionResolution{}, fmt.Errorf("question %q received unknown option %q", ans.QuestionID, v)
			}
			if _, dup := seen[v]; dup {
				return InteractionResolution{}, fmt.Errorf("question %q repeats option %q", ans.QuestionID, v)
			}
			seen[v] = struct{}{}
		}
		ans.Text = strings.TrimSpace(ans.Text)
		if len(q.Options) == 0 {
			if len(ans.Values) != 0 || ans.Text == "" {
				return InteractionResolution{}, fmt.Errorf("free-text question %q requires text and no option", ans.QuestionID)
			}
		} else if ans.Text != "" {
			if !req.AllowOther {
				return InteractionResolution{}, fmt.Errorf("question %q does not accept free text", ans.QuestionID)
			}
			if len(ans.Values) != 0 && !q.Multiple {
				return InteractionResolution{}, fmt.Errorf("question %q cannot combine Other with a selected option", ans.QuestionID)
			}
		}
		if len(ans.Values) == 0 && ans.Text == "" {
			return InteractionResolution{}, fmt.Errorf("question %q has an empty answer", ans.QuestionID)
		}
		ans.Values = append([]string(nil), ans.Values...)
		answers[ans.QuestionID] = ans
	}
	if len(answers) != len(req.Questions) {
		return InteractionResolution{}, errors.New("every Interaction question requires an answer")
	}
	ordered := make([]InteractionAnswer, len(req.Questions))
	for i, q := range req.Questions {
		ordered[i] = answers[q.ID]
	}
	return InteractionResolution{Answers: ordered}, nil
}

type interactionClient interface {
	Request(context.Context, InteractionRequest) (InteractionResolution, error)
}
type interactionContextKey struct{}

func ContextWithInteractionClient(ctx context.Context, client interactionClient) context.Context {
	return context.WithValue(ctx, interactionContextKey{}, client)
}

func RequestInteraction(ctx context.Context, req InteractionRequest) (InteractionResolution, error) {
	if ctx == nil {
		return InteractionResolution{}, agentschema.ErrCapabilityUnsupported
	}
	client, _ := ctx.Value(interactionContextKey{}).(interactionClient)
	if client == nil {
		return InteractionResolution{}, agentschema.ErrCapabilityUnsupported
	}
	return client.Request(ctx, req)
}

func EffectiveInteractionPolicy(policy InteractionPolicy) InteractionPolicy {
	if policy == nil {
		return standardInteractionPolicy{}
	}
	return policy
}

func IsStandardInteractionPolicy(policy InteractionPolicy) bool {
	_, ok := policy.(standardInteractionPolicy)
	return ok
}

func StandardInteraction() InteractionPolicy { return standardInteractionPolicy{} }
func Standard() InteractionPolicy            { return standardInteractionPolicy{} }
