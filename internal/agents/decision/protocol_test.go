package decision

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"denova/config"
)

func floatPtr(value float64) *float64 { return &value }

func TestQuestionJSONMatchesSystemOneShapes(t *testing.T) {
	cases := []struct {
		name      string
		question  Question
		want      string
		roundTrip Question
	}{
		{
			name:     "choice",
			question: Choice("Pick one", map[string]string{"a": "Alpha", "b": "Beta"}),
			want:     `{"type":"choice","instructions":"Pick one","criteria":{"a":"Alpha","b":"Beta"}}`,
			roundTrip: Question{
				Type: "choice", Instructions: "Pick one",
				Criteria: map[string]string{"a": "Alpha", "b": "Beta"},
			},
		},
		{
			name:      "noul without criteria",
			question:  Noul("Is it ready?"),
			want:      `{"type":"noul","instructions":"Is it ready?"}`,
			roundTrip: Question{Type: "noul", Instructions: "Is it ready?"},
		},
		{
			name:     "noul with criteria",
			question: Noul("Is it ready?", map[string]string{"true": "Ready", "false": "Not ready"}),
			want:     `{"type":"noul","instructions":"Is it ready?","criteria":{"false":"Not ready","true":"Ready"}}`,
			roundTrip: Question{
				Type: "noul", Instructions: "Is it ready?",
				Criteria: map[string]string{"true": "Ready", "false": "Not ready"},
			},
		},
		{
			name:      "score",
			question:  Score("Rate the scene", []string{"Low", "Medium", "High"}),
			want:      `{"type":"score","instructions":"Rate the scene","criteria":["Low","Medium","High"]}`,
			roundTrip: Question{Type: "score", Instructions: "Rate the scene", Levels: []string{"Low", "Medium", "High"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.question)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != tc.want {
				// Map key ordering can differ; compare canonical JSON instead.
				var gotValue, wantValue any
				if err := json.Unmarshal(encoded, &gotValue); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(tc.want), &wantValue); err != nil {
					t.Fatal(err)
				}
				gotCanonical, _ := json.Marshal(gotValue)
				wantCanonical, _ := json.Marshal(wantValue)
				if string(gotCanonical) != string(wantCanonical) {
					t.Fatalf("JSON = %s, want %s", encoded, tc.want)
				}
			}
			var decoded Question
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Type != tc.roundTrip.Type || decoded.Instructions != tc.roundTrip.Instructions ||
				!jsonEqual(t, decoded, tc.roundTrip) {
				t.Fatalf("round trip = %#v, want %#v", decoded, tc.roundTrip)
			}
			reencoded, err := json.Marshal(decoded)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(reencoded, &want); err != nil {
				t.Fatal(err)
			}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("re-encoded JSON = %s, want %s", reencoded, encoded)
			}
		})
	}
}

func jsonEqual(t *testing.T, left, right Question) bool {
	t.Helper()
	leftJSON, err := json.Marshal(left)
	if err != nil {
		t.Fatal(err)
	}
	rightJSON, err := json.Marshal(right)
	if err != nil {
		t.Fatal(err)
	}
	var leftValue, rightValue any
	if err := json.Unmarshal(leftJSON, &leftValue); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rightJSON, &rightValue); err != nil {
		t.Fatal(err)
	}
	leftCanonical, _ := json.Marshal(leftValue)
	rightCanonical, _ := json.Marshal(rightValue)
	return string(leftCanonical) == string(rightCanonical)
}

func TestEvaluateSendsAndParsesAllQuestionTypes(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path != "/compatible-mode/v1/systemone" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer bailian-key" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		var request struct {
			Model     string                     `json:"model"`
			State     map[string]any             `json:"state"`
			Questions map[string]json.RawMessage `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Model != config.DefaultDecisionModel {
			t.Errorf("model = %q", request.Model)
		}
		if request.State["scene"] != "finale" {
			t.Errorf("state = %#v", request.State)
		}
		if string(request.Questions["pick"]) != `{"type":"choice","instructions":"Pick one","criteria":{"a":"Alpha","b":"Beta"}}` &&
			!strings.Contains(string(request.Questions["pick"]), `"criteria":{`) {
			t.Errorf("choice question = %s", request.Questions["pick"])
		}
		if string(request.Questions["flag"]) != `{"type":"noul","instructions":"Is it ready?"}` {
			t.Errorf("noul question = %s", request.Questions["flag"])
		}
		if !strings.Contains(string(request.Questions["mood"]), `"criteria":["Low","High"]`) {
			t.Errorf("score question = %s", request.Questions["mood"])
		}
		_, _ = w.Write([]byte(`{"model":"decision-model","answers":{
			"pick":{"type":"choice","choice":"a","confidence":0.9,"probabilities":{"a":0.9,"b":0.1}},
			"flag":{"type":"noul","noul":0.75},
			"mood":{"type":"score","score":1,"confidence":0.88,"probabilities":{"0":0,"1":1},"legend":{"0":"Low","1":"High"}}
		},"usage":{"input_tokens":10,"output_tokens":2}}`))
	}))
	defer server.Close()
	settings := &config.DecisionSettings{
		Enabled: true, DefaultProfileID: "bailian",
		Endpoints: []config.DecisionEndpointSettings{{ID: "bailian", Endpoint: server.URL + "/compatible-mode/v1/systemone", APIKey: "bailian-key"}},
		Profiles:  []config.DecisionProfileSettings{{ID: "bailian", EndpointID: "bailian", Model: config.DefaultDecisionModel}},
	}
	questions := map[string]Question{
		"pick": Choice("Pick one", map[string]string{"a": "Alpha", "b": "Beta"}),
		"flag": Noul("Is it ready?"),
		"mood": Score("Rate the scene", []string{"Low", "High"}),
	}
	answers, err := Evaluate(context.Background(), settings, "protocol-test", map[string]any{"scene": "finale"}, questions)
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d", requests.Load())
	}
	if !answers["pick"].Accepted(questions["pick"], 0.8) || answers["pick"].Choice != "a" {
		t.Fatalf("choice answer = %+v", answers["pick"])
	}
	if !answers["flag"].Accepted(questions["flag"], 0.8) || answers["flag"].Noul == nil || *answers["flag"].Noul != 0.75 {
		t.Fatalf("noul answer = %+v", answers["flag"])
	}
	score := answers["mood"]
	if !score.Accepted(questions["mood"], 0.8) || score.Score == nil || *score.Score != 1 ||
		score.Legend["0"] != "Low" || score.Legend["1"] != "High" || len(score.Probabilities) != 2 {
		t.Fatalf("score answer = %+v", score)
	}
}

func TestAcceptedValidatesChoiceNoulAndScore(t *testing.T) {
	choiceQuestion := Choice("Pick", map[string]string{"yes": "Yes", "no": "No"})
	choices := []struct {
		name   string
		answer Answer
		min    float64
		want   bool
	}{
		{"choice accepted", Answer{Type: "choice", Choice: "yes", Confidence: floatPtr(0.9), Probabilities: map[string]float64{"yes": 0.9, "no": 0.1}}, 0.8, true},
		{"choice low confidence", Answer{Type: "choice", Choice: "yes", Confidence: floatPtr(0.5), Probabilities: map[string]float64{"yes": 0.9}}, 0.8, false},
		{"choice missing confidence", Answer{Type: "choice", Choice: "yes", Probabilities: map[string]float64{"yes": 0.9}}, 0.8, false},
		{"choice unknown", Answer{Type: "choice", Choice: "maybe", Confidence: floatPtr(0.9), Probabilities: map[string]float64{"maybe": 0.9}}, 0.8, false},
		{"choice probability exceeds selected", Answer{Type: "choice", Choice: "yes", Confidence: floatPtr(0.9), Probabilities: map[string]float64{"yes": 0.5, "no": 0.6}}, 0.8, false},
		{"choice unknown probability key", Answer{Type: "choice", Choice: "yes", Confidence: floatPtr(0.9), Probabilities: map[string]float64{"yes": 0.9, "extra": 0.01}}, 0.8, false},
		{"choice wrong type", Answer{Type: "noul", Choice: "yes", Confidence: floatPtr(0.9), Probabilities: map[string]float64{"yes": 0.9}}, 0.8, false},
	}
	for _, tc := range choices {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.answer.Accepted(choiceQuestion, tc.min); got != tc.want {
				t.Fatalf("Accepted() = %v, want %v", got, tc.want)
			}
		})
	}

	noulQuestion := Noul("Ready?")
	nouls := []struct {
		name   string
		answer Answer
		want   bool
	}{
		{"noul accepted", Answer{Type: "noul", Noul: floatPtr(0)}, true},
		{"noul full probability", Answer{Type: "noul", Noul: floatPtr(1)}, true},
		{"noul optional confidence", Answer{Type: "noul", Noul: floatPtr(0.7), Confidence: floatPtr(0.6)}, true},
		{"noul missing", Answer{Type: "noul"}, false},
		{"noul negative", Answer{Type: "noul", Noul: floatPtr(-0.01)}, false},
		{"noul above one", Answer{Type: "noul", Noul: floatPtr(1.01)}, false},
		{"noul invalid confidence", Answer{Type: "noul", Noul: floatPtr(0.7), Confidence: floatPtr(1.1)}, false},
		{"noul wrong type", Answer{Type: "choice", Noul: floatPtr(0.7)}, false},
	}
	for _, tc := range nouls {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.answer.Accepted(noulQuestion, 0.8); got != tc.want {
				t.Fatalf("Accepted() = %v, want %v", got, tc.want)
			}
		})
	}

	scoreQuestion := Score("Rate", []string{"Low", "Medium", "High"})
	validScore := func() Answer {
		return Answer{
			Type: "score", Score: floatPtr(1), Confidence: floatPtr(0.9),
			Probabilities: map[string]float64{"0": 0.2, "1": 0.6, "2": 0.2},
			Legend:        map[string]string{"0": "Low", "1": "Medium", "2": "High"},
		}
	}
	scores := []struct {
		name   string
		mutate func(*Answer)
		min    float64
		want   bool
	}{
		{"score accepted", func(*Answer) {}, 0.8, true},
		{"score weighted boundary", func(a *Answer) {
			a.Score = floatPtr(1.8)
			a.Probabilities = map[string]float64{"1": 0.2, "2": 0.8}
		}, 0.8, true},
		{"score low confidence", func(a *Answer) { a.Confidence = floatPtr(0.5) }, 0.8, false},
		{"score missing confidence", func(a *Answer) { a.Confidence = nil }, 0.8, false},
		{"score missing score", func(a *Answer) { a.Score = nil }, 0.8, false},
		{"score out of range", func(a *Answer) { a.Score = floatPtr(2.5) }, 0.8, false},
		{"score negative", func(a *Answer) { a.Score = floatPtr(-0.1) }, 0.8, false},
		{"score invalid probability key", func(a *Answer) {
			a.Probabilities = map[string]float64{"0": 0.2, "3": 0.6, "2": 0.2}
		}, 0.8, false},
		{"score noncanonical probability key", func(a *Answer) {
			a.Probabilities = map[string]float64{"01": 0.2, "1": 0.6, "2": 0.2}
		}, 0.8, false},
		{"score probability out of range", func(a *Answer) {
			a.Probabilities = map[string]float64{"0": -0.2, "1": 1.4, "2": -0.2}
		}, 0.8, false},
		{"score probabilities do not sum", func(a *Answer) {
			a.Probabilities = map[string]float64{"0": 0.2, "1": 0.2, "2": 0.2}
		}, 0.8, false},
		{"score inconsistent weighted value", func(a *Answer) { a.Score = floatPtr(1.4) }, 0.8, false},
		{"score missing legend", func(a *Answer) { a.Legend = nil }, 0.8, false},
		{"score incomplete legend", func(a *Answer) { delete(a.Legend, "2") }, 0.8, false},
		{"score unknown legend key", func(a *Answer) {
			a.Legend = map[string]string{"0": "Low", "1": "Medium", "3": "Extra"}
		}, 0.8, false},
		{"score wrong type", func(a *Answer) { a.Type = "choice" }, 0.8, false},
	}
	for _, tc := range scores {
		t.Run(tc.name, func(t *testing.T) {
			answer := validScore()
			tc.mutate(&answer)
			if got := answer.Accepted(scoreQuestion, tc.min); got != tc.want {
				t.Fatalf("Accepted() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEvaluateRejectsInvalidQuestionsAndOversizedPayloads(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"answers":{}}`))
	}))
	defer server.Close()
	settings := &config.DecisionSettings{
		Enabled: true, DefaultProfileID: "test",
		Endpoints: []config.DecisionEndpointSettings{{ID: "test", Endpoint: server.URL, APIKey: "secret-key"}},
		Profiles:  []config.DecisionProfileSettings{{ID: "test", EndpointID: "test", Model: "decision-model"}},
	}
	tooManyChoices := map[string]string{}
	for i := 0; i < 256; i++ {
		tooManyChoices[string(rune('a'+i%26))+string(rune('0'+i/26))] = "Description"
	}
	cases := []struct {
		name      string
		questions map[string]Question
		wantError string
	}{
		{"empty choice", map[string]Question{"q": Choice("Pick", nil)}, "requires 1 to 255 choices"},
		{"too many choices", map[string]Question{"q": Choice("Pick", tooManyChoices)}, "requires 1 to 255 choices"},
		{"unsupported type", map[string]Question{"q": {Type: "freeform", Instructions: "Write"}}, "unsupported type"},
		{"noul invalid key", map[string]Question{"q": Noul("Ready?", map[string]string{"yes": "Yes"})}, "true and false"},
		{"noul empty description", map[string]Question{"q": Noul("Ready?", map[string]string{"true": " "})}, "criteria descriptions"},
		{"score too few levels", map[string]Question{"q": Score("Rate", []string{"Only"})}, "2 to 10 score levels"},
		{"score too many levels", map[string]Question{"q": Score("Rate", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"})}, "2 to 10 score levels"},
		{"score empty level", map[string]Question{"q": Score("Rate", []string{"Low", " "})}, "non-empty score levels"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Evaluate(context.Background(), settings, "validation-test", "state", tc.questions); err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("Evaluate() error = %v, want %q", err, tc.wantError)
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid questions reached upstream %d times", requests.Load())
	}
	if _, err := Evaluate(context.Background(), settings, "size-test", strings.Repeat("x", MaxRequestBytes), map[string]Question{"q": Noul("Ready?")}); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized request error = %v", err)
	}
	largeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", maxResponseBytes+1)))
	}))
	defer largeServer.Close()
	settings.Endpoints[0].Endpoint = largeServer.URL
	if _, err := Evaluate(context.Background(), settings, "response-size-test", "state", map[string]Question{"q": Noul("Ready?")}); err == nil || !strings.Contains(err.Error(), "byte limit") || strings.Contains(err.Error(), "secret-key") || strings.Contains(err.Error(), largeServer.URL) {
		t.Fatalf("oversized response error = %v", err)
	}
	malformedServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"answers":invalid}`))
	}))
	defer malformedServer.Close()
	settings.Endpoints[0].Endpoint = malformedServer.URL
	if _, err := Evaluate(context.Background(), settings, "malformed-response-test", "state", map[string]Question{"q": Noul("Ready?")}); err == nil || !strings.Contains(err.Error(), "invalid decision response") || strings.Contains(err.Error(), "secret-key") {
		t.Fatalf("malformed response error = %v", err)
	}
}
