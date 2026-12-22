package config

import (
	"errors"
	"testing"
)

func TestDecisionBailianTemplateDerivesSystemOneEndpoint(t *testing.T) {
	const want = "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone"
	for _, base := range []string{
		DefaultBailianBaseURL,
		DefaultBailianBaseURL + "/",
		DefaultBailianBaseURL + "/compatible-mode/v1",
		DefaultBailianBaseURL + "/compatible-mode/v1/",
	} {
		got, err := BailianSystemOneURL(base)
		if err != nil {
			t.Fatalf("BailianSystemOneURL(%q) error: %v", base, err)
		}
		if got != want {
			t.Fatalf("BailianSystemOneURL(%q) = %q, want %q", base, got, want)
		}
	}
	if DefaultDecisionModel != "decision-model" {
		t.Fatalf("DefaultDecisionModel = %q", DefaultDecisionModel)
	}
	if _, err := BailianSystemOneURL(""); !errors.Is(err, ErrBailianUnconfigured) {
		t.Fatalf("empty base error = %v", err)
	}
	if _, err := BailianSystemOneURL("http://example.com"); !errors.Is(err, ErrBailianInvalidURL) {
		t.Fatalf("invalid base error = %v", err)
	}
	if _, err := BailianSystemOneURL("https://user:secret@example.com"); !errors.Is(err, ErrBailianInvalidURL) {
		t.Fatalf("credentials base error = %v", err)
	}
	settings := &DecisionSettings{
		Enabled: true, DefaultProfileID: "bailian",
		Endpoints: []DecisionEndpointSettings{{ID: "bailian", Endpoint: want, APIKey: "key"}},
		Profiles:  []DecisionProfileSettings{{ID: "bailian", EndpointID: "bailian", Model: DefaultDecisionModel}},
	}
	route, ok := settings.Resolve()
	if !ok || route.Endpoint != want || route.Model != DefaultDecisionModel {
		t.Fatalf("resolved route = %+v, ok=%v", route, ok)
	}
}
