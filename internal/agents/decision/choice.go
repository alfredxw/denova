// Package decision implements bounded typed System One requests without a
// chat-provider adapter. Callers own scene policy, fallbacks, and persistence.
package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"denova/config"
	agentrun "denova/internal/agents/run"
)

const MaxRequestBytes = 1024 * 1024
const maxResponseBytes = 1024 * 1024

const (
	questionTypeChoice = "choice"
	questionTypeNoul   = "noul"
	questionTypeScore  = "score"

	maxChoiceCriteria = 255
	minScoreLevels    = 2
	maxScoreLevels    = 10
	scoreTolerance    = 1e-3
)

// Question is one typed System One question. Choice and noul carry an option
// map in Criteria; score carries ordered level descriptions in Levels. The JSON
// representation always uses the "criteria" field for both shapes.
type Question struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria"`
	Levels       []string          `json:"-"`
}

func Choice(instructions string, criteria map[string]string) Question {
	return Question{Type: questionTypeChoice, Instructions: instructions, Criteria: criteria}
}

// Noul builds a yes/no probability question. Optional criteria may describe
// the true and false outcomes.
func Noul(instructions string, criteria ...map[string]string) Question {
	question := Question{Type: questionTypeNoul, Instructions: instructions}
	if len(criteria) > 0 {
		question.Criteria = criteria[0]
	}
	return question
}

// Score builds an ordered rating question whose levels are indexed from zero.
func Score(instructions string, levels []string) Question {
	return Question{Type: questionTypeScore, Instructions: instructions, Levels: levels}
}

func (q Question) MarshalJSON() ([]byte, error) {
	if q.Type == questionTypeScore {
		return json.Marshal(struct {
			Type         string   `json:"type"`
			Instructions string   `json:"instructions"`
			Criteria     []string `json:"criteria"`
		}{q.Type, q.Instructions, q.Levels})
	}
	if q.Type == questionTypeNoul && len(q.Criteria) == 0 {
		return json.Marshal(struct {
			Type         string `json:"type"`
			Instructions string `json:"instructions"`
		}{q.Type, q.Instructions})
	}
	return json.Marshal(struct {
		Type         string            `json:"type"`
		Instructions string            `json:"instructions"`
		Criteria     map[string]string `json:"criteria"`
	}{q.Type, q.Instructions, q.Criteria})
}

func (q *Question) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type         string          `json:"type"`
		Instructions string          `json:"instructions"`
		Criteria     json.RawMessage `json:"criteria"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	q.Type = raw.Type
	q.Instructions = raw.Instructions
	q.Criteria = nil
	q.Levels = nil
	if len(raw.Criteria) == 0 || bytes.Equal(bytes.TrimSpace(raw.Criteria), []byte("null")) {
		return nil
	}
	if raw.Type == questionTypeScore {
		return json.Unmarshal(raw.Criteria, &q.Levels)
	}
	return json.Unmarshal(raw.Criteria, &q.Criteria)
}

type Answer struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice"`
	Noul          *float64           `json:"noul,omitempty"`
	Score         *float64           `json:"score,omitempty"`
	Confidence    *float64           `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
	Legend        map[string]string  `json:"legend,omitempty"`
}

// Accepted treats missing confidence and malformed/out-of-catalog answers as
// uncertainty, preserving valid siblings for scene-specific partial fallback.
func (a Answer) Accepted(q Question, minimum float64) bool {
	switch q.Type {
	case questionTypeChoice:
		return a.acceptedChoice(q, minimum)
	case questionTypeNoul:
		return a.acceptedNoul()
	case questionTypeScore:
		return a.acceptedScore(q, minimum)
	default:
		return false
	}
}

func (a Answer) acceptedChoice(q Question, minimum float64) bool {
	_, known := q.Criteria[a.Choice]
	p, present := a.Probabilities[a.Choice]
	if a.Type != questionTypeChoice || !known || a.Confidence == nil ||
		!(*a.Confidence >= minimum && *a.Confidence <= 1) || !present || !(p >= 0 && p <= 1) {
		return false
	}
	for key, probability := range a.Probabilities {
		if _, exists := q.Criteria[key]; !exists || !(probability >= 0 && probability <= p) {
			return false
		}
	}
	return true
}

func (a Answer) acceptedNoul() bool {
	if a.Type != questionTypeNoul || a.Noul == nil || !(*a.Noul >= 0 && *a.Noul <= 1) {
		return false
	}
	if a.Confidence != nil && !(*a.Confidence >= 0 && *a.Confidence <= 1) {
		return false
	}
	return true
}

func (a Answer) acceptedScore(q Question, minimum float64) bool {
	levels := len(q.Levels)
	if a.Type != questionTypeScore || levels < minScoreLevels || levels > maxScoreLevels ||
		a.Confidence == nil || !(*a.Confidence >= minimum && *a.Confidence <= 1) ||
		a.Score == nil || !(*a.Score >= 0 && *a.Score <= float64(levels-1)) ||
		len(a.Probabilities) == 0 || len(a.Legend) != levels {
		return false
	}
	sum, weighted := 0.0, 0.0
	for key, probability := range a.Probabilities {
		index, valid := scoreIndex(key, levels)
		if !valid || !(probability >= 0 && probability <= 1) {
			return false
		}
		sum += probability
		weighted += float64(index) * probability
	}
	if math.Abs(sum-1) > scoreTolerance || math.Abs(weighted-*a.Score) > scoreTolerance {
		return false
	}
	for key := range a.Legend {
		if _, valid := scoreIndex(key, levels); !valid {
			return false
		}
	}
	return true
}

func scoreIndex(key string, levels int) (int, bool) {
	index, err := strconv.Atoi(key)
	if err != nil || index < 0 || index >= levels || strconv.Itoa(index) != key {
		return 0, false
	}
	return index, true
}

func validateQuestion(name string, q Question) error {
	switch q.Type {
	case questionTypeChoice:
		if len(q.Criteria) < 1 || len(q.Criteria) > maxChoiceCriteria {
			return fmt.Errorf("decision question %q requires 1 to 255 choices", name)
		}
	case questionTypeNoul:
		for key, description := range q.Criteria {
			if key != "true" && key != "false" {
				return fmt.Errorf("decision question %q accepts only true and false criteria", name)
			}
			if strings.TrimSpace(description) == "" {
				return fmt.Errorf("decision question %q requires criteria descriptions", name)
			}
		}
	case questionTypeScore:
		if len(q.Levels) < minScoreLevels || len(q.Levels) > maxScoreLevels {
			return fmt.Errorf("decision question %q requires 2 to 10 score levels", name)
		}
		for _, level := range q.Levels {
			if strings.TrimSpace(level) == "" {
				return fmt.Errorf("decision question %q requires non-empty score levels", name)
			}
		}
	default:
		return fmt.Errorf("decision question %q has unsupported type", name)
	}
	return nil
}

// Evaluate performs one cancellable HTTP exchange. Its infrastructure deadline
// bounds the optional optimization, not the fallback LLM's total execution.
func Evaluate(ctx context.Context, settings *config.DecisionSettings, scene string, state any, questions map[string]Question) (answers map[string]Answer, err error) {
	start := time.Now()
	span, ctx := agentrun.StartTraceSpan(ctx, "decision."+scene, map[string]any{"questions": len(questions)})
	defer func() {
		slog.InfoContext(ctx, "Decision evaluation completed", "scene", scene, "questions", len(questions), "answers", len(answers), "duration_ms", time.Since(start).Milliseconds(), "error", err)
		status := "ok"
		if err != nil {
			status = "error"
		}
		span.Finish(status, map[string]any{"answers": len(answers)})
	}()
	model, configured := settings.Resolve()
	if !configured {
		return nil, fmt.Errorf("decision model is not configured")
	}
	for name, q := range questions {
		if err := validateQuestion(name, q); err != nil {
			return nil, err
		}
	}
	body, err := json.Marshal(struct {
		Model     string              `json:"model"`
		State     any                 `json:"state"`
		Questions map[string]Question `json:"questions"`
	}{model.Model, state, questions})
	if err != nil {
		return nil, err
	}
	if len(body) > MaxRequestBytes {
		return nil, fmt.Errorf("decision request exceeds %d bytes", MaxRequestBytes)
	}
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, model.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := model.APIKey; key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		// Do not include endpoint URLs or provider bodies in logs: either may
		// contain credentials or user content.
		if requestCtx.Err() != nil {
			return nil, requestCtx.Err()
		}
		return nil, fmt.Errorf("decision transport failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("decision HTTP status %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read decision response: %w", err)
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("decision response exceeds byte limit")
	}
	var result struct {
		Model   string            `json:"model"`
		Answers map[string]Answer `json:"answers"`
		Usage   struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("invalid decision response")
	}
	slog.InfoContext(ctx, "Decision model usage", "scene", scene, "model", result.Model, "input_tokens", result.Usage.InputTokens, "output_tokens", result.Usage.OutputTokens)
	return result.Answers, nil
}
