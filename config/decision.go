package config

import (
	"net/url"
	"strings"
)

type DecisionSettings struct {
	Enabled            bool                       `toml:"enabled" json:"enabled"`
	Endpoints          []DecisionEndpointSettings `toml:"endpoints" json:"endpoints"`
	Profiles           []DecisionProfileSettings  `toml:"profiles" json:"profiles"`
	DefaultProfileID   string                     `toml:"default_profile_id" json:"default_profile_id"`
	GamePresentation   bool                       `toml:"game_presentation" json:"game_presentation"`
	LoreClassification bool                       `toml:"lore_classification" json:"lore_classification"`
	SemanticTriggers   bool                       `toml:"semantic_triggers" json:"semantic_triggers"`
}

type DecisionEndpointSettings struct {
	ID       string `toml:"id" json:"id"`
	Name     string `toml:"name" json:"name"`
	Enabled  *bool  `toml:"enabled,omitempty" json:"enabled,omitempty"`
	Endpoint string `toml:"endpoint" json:"endpoint"`
	APIKey   string `toml:"api_key" json:"api_key"`
}

type DecisionProfileSettings struct {
	ID         string `toml:"id" json:"id"`
	Name       string `toml:"name" json:"name"`
	Enabled    *bool  `toml:"enabled,omitempty" json:"enabled,omitempty"`
	EndpointID string `toml:"endpoint_id" json:"endpoint_id"`
	Model      string `toml:"model" json:"model"`
}

type ResolvedDecisionModel struct {
	Endpoint string
	APIKey   string
	Model    string
}

func (s *DecisionSettings) Resolve() (ResolvedDecisionModel, bool) {
	if s == nil || !s.Enabled || s.DefaultProfileID == "" {
		return ResolvedDecisionModel{}, false
	}
	profile, ok := findByID(s.Profiles, s.DefaultProfileID, func(p DecisionProfileSettings) string { return p.ID })
	if !ok || !boolValue(profile.Enabled, true) || profile.EndpointID == "" || strings.TrimSpace(profile.Model) == "" {
		return ResolvedDecisionModel{}, false
	}
	ep, ok := findByID(s.Endpoints, profile.EndpointID, func(e DecisionEndpointSettings) string { return e.ID })
	if !ok || !boolValue(ep.Enabled, true) {
		return ResolvedDecisionModel{}, false
	}
	address, err := url.Parse(strings.TrimSpace(ep.Endpoint))
	if err != nil || address.Host == "" || (address.Scheme != "https" && address.Scheme != "http") || address.User != nil {
		return ResolvedDecisionModel{}, false
	}
	return ResolvedDecisionModel{
		Endpoint: address.String(), APIKey: strings.TrimSpace(ep.APIKey), Model: strings.TrimSpace(profile.Model),
	}, true
}

func (s *DecisionSettings) Configured() bool {
	_, ok := s.Resolve()
	return ok
}
