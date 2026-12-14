package config

import (
	"encoding/json"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// EndpointProfileCatalog unifies endpoint/profile merge, lookup, draft overlay,
// resolution map assembly, environment override, and embedded-route migration
// shared by Language Model and Image API catalogs.
type EndpointProfileCatalog[E, P any] struct {
	DefaultID, DefaultEndpointBase string
	NormalizeEndpoint              func(E) E
	SanitizeEndpoint               func(E, string) E
	MergeProfile                   func(P, P) P
	NormalizeProfile               func(P) P
	MissingEndpoint                func(P) P
	KeepDraft                      func(P) bool
}

var routeMetaFields = map[string]bool{"ID": true, "Name": true, "Enabled": true}

func (c EndpointProfileCatalog[E, P]) EndpointID(e E) string {
	return strings.TrimSpace(strField(e, "ID"))
}
func (c EndpointProfileCatalog[E, P]) ProfileID(p P) string {
	return firstNonEmpty(strField(p, "ID"), strField(p, "Model"))
}

func profileFromEndpoint[E, P any](e E) P {
	var p P
	copyMatchingFields(reflect.ValueOf(&p).Elem(), reflect.ValueOf(&e).Elem(), nil)
	return p
}

func (c EndpointProfileCatalog[E, P]) EndpointFromProfile(p P, id string) E {
	var e E
	ev := reflect.ValueOf(&e).Elem()
	copyMatchingFields(ev, reflect.ValueOf(&p).Elem(), nil)
	setStrField(&e, "ID", id)
	for _, name := range []string{"Name", "Provider", "Protocol", "BaseURL"} {
		if f := ev.FieldByName(name); f.IsValid() && f.Kind() == reflect.String {
			f.SetString(strings.TrimSpace(f.String()))
		}
	}
	if c.NormalizeEndpoint != nil {
		e = c.NormalizeEndpoint(e)
	}
	return e
}

func profileHasRouting[E, P any](p P) bool {
	pv, et := reflect.ValueOf(&p).Elem(), reflect.TypeFor[E]()
	for i := range et.NumField() {
		if name := et.Field(i).Name; !routeMetaFields[name] {
			if f := pv.FieldByName(name); f.IsValid() && !f.IsZero() {
				return true
			}
		}
	}
	return false
}

func (c EndpointProfileCatalog[E, P]) ClearProfileRoute(p P) P {
	pv, et := reflect.ValueOf(&p).Elem(), reflect.TypeFor[E]()
	for i := range pv.NumField() {
		name := pv.Type().Field(i).Name
		if _, inEndpoint := et.FieldByName(name); (!routeMetaFields[name] && inEndpoint) || strings.HasPrefix(name, "LegacyOpenAI") {
			pv.Field(i).SetZero()
		}
	}
	return p
}

func (c EndpointProfileCatalog[E, P]) sanitizeOneEndpoint(ep E, id string) E {
	if c.SanitizeEndpoint != nil {
		return c.SanitizeEndpoint(ep, id)
	}
	p := profileFromEndpoint[E, P](ep)
	if c.NormalizeProfile != nil {
		p = c.NormalizeProfile(p)
	}
	return c.EndpointFromProfile(p, id)
}

func (c EndpointProfileCatalog[E, P]) routeSignature(e E) string {
	norm := c.sanitizeOneEndpoint(e, "")
	ev := reflect.ValueOf(&norm).Elem()
	for _, name := range []string{"ID", "Name", "Enabled", "APIKey"} {
		if f := ev.FieldByName(name); f.IsValid() {
			f.SetZero()
		}
	}
	setStrField(&norm, "BaseURL", strings.TrimRight(strings.TrimSpace(strField(norm, "BaseURL")), "/"))
	encoded, _ := json.Marshal(norm)
	return string(encoded)
}

func (c EndpointProfileCatalog[E, P]) MergeEndpoint(parent, child E) E {
	return c.EndpointFromProfile(c.MergeProfile(profileFromEndpoint[E, P](parent), profileFromEndpoint[E, P](child)), firstNonEmpty(c.EndpointID(child), c.EndpointID(parent)))
}
func (c EndpointProfileCatalog[E, P]) MergeEndpoints(parent, child []E) []E {
	return mergeNamedSlice(parent, child, c.EndpointID, setEndpointID[E], c.MergeEndpoint, nil)
}
func (c EndpointProfileCatalog[E, P]) MergeProfiles(parent, child []P) []P {
	return mergeNamedSlice(parent, child, c.ProfileID, setEndpointID[P], c.MergeProfile, c.KeepDraft)
}

func (c EndpointProfileCatalog[E, P]) SanitizeEndpoints(endpoints []E) []E {
	out, seen := make([]E, 0, len(endpoints)), make(map[string]struct{}, len(endpoints))
	for _, ep := range endpoints {
		if id := c.EndpointID(ep); id != "" && !hasKey(seen, id) {
			seen[id] = struct{}{}
			out = append(out, c.sanitizeOneEndpoint(ep, id))
		}
	}
	return out
}

func (c EndpointProfileCatalog[E, P]) SanitizeProfiles(profiles []P, clean func(*P), isDraft func(P) bool, fillModel func(P) bool) []P {
	if len(profiles) == 0 {
		return profiles
	}
	out := make([]P, 0, len(profiles))
	for _, p := range profiles {
		clean(&p)
		id := c.ProfileID(p)
		setStrField(&p, "ID", id)
		if id == "" {
			if !isDraft(p) {
				continue
			}
			setStrField(&p, "BaseURL", strings.TrimSpace(strField(p, "BaseURL")))
		} else if strField(p, "Model") == "" && id != c.DefaultID && (fillModel == nil || fillModel(p)) {
			setStrField(&p, "Model", id)
		}
		out = append(out, p)
	}
	return out
}

func (c EndpointProfileCatalog[E, P]) FindEndpoint(endpoints []E, id string) (E, bool) {
	return findByID(endpoints, id, c.EndpointID)
}

func (c EndpointProfileCatalog[E, P]) WithEndpoint(endpoints []E, defaultEp func() E, profile P) P {
	epID := strings.TrimSpace(strField(profile, "EndpointID"))
	if epID == "" {
		return profile
	}
	ep, ok := c.FindEndpoint(endpoints, epID)
	if !ok && epID == c.DefaultID && defaultEp != nil {
		ep, ok = defaultEp(), true
	}
	if !ok {
		if c.MissingEndpoint != nil {
			return c.MissingEndpoint(profile)
		}
		return profile
	}
	profile = c.ClearProfileRoute(profile)
	copyMatchingFields(reflect.ValueOf(&profile).Elem(), reflect.ValueOf(&ep).Elem(), routeMetaFields)
	setStrField(&profile, "EndpointID", epID)
	return profile
}

func (c EndpointProfileCatalog[E, P]) BuildProfileMap(endpoints []E, profiles []P, defaultEp func() E, defaultProfile P) map[string]P {
	out := map[string]P{c.DefaultID: defaultProfile}
	for _, p := range profiles {
		if id := c.ProfileID(p); id != "" {
			p = c.WithEndpoint(endpoints, defaultEp, p)
			if c.NormalizeProfile != nil {
				p = c.NormalizeProfile(p)
			}
			setStrField(&p, "ID", id)
			out[id] = c.MergeProfile(out[id], p)
		}
	}
	return out
}

func (c EndpointProfileCatalog[E, P]) PrepareEndpointDraft(endpoints []E, endpoint E, profile *P, draftID string) []E {
	epID := firstNonEmpty(c.EndpointID(endpoint), strField(*profile, "EndpointID"), draftID)
	setStrField(&endpoint, "ID", epID)
	if stored, ok := c.FindEndpoint(endpoints, epID); ok {
		endpoint = c.MergeEndpoint(stored, endpoint)
	}
	setStrField(profile, "EndpointID", epID)
	return upsertByID(slices.Clone(endpoints), endpoint, c.EndpointID, nil)
}

func (c EndpointProfileCatalog[E, P]) ApplyEnvOverride(endpoints *[]E, profiles *[]P, epOverride E, applyEp bool, defaultEp E, profOverride P, applyProf bool, defaultProf P) {
	if applyEp {
		*endpoints = upsertDefault(*endpoints, c.DefaultID, epOverride, defaultEp, c.EndpointID, c.MergeEndpoint)
	}
	if applyProf {
		*profiles = upsertDefault(*profiles, c.DefaultID, profOverride, defaultProf, c.ProfileID, c.MergeProfile)
	}
}

func (c EndpointProfileCatalog[E, P]) MigrateEmbedded(rawEndpoints []E, rawProfiles []P, defaultEp E, preMigrate func(P) P) ([]E, []P, bool) {
	endpoints, profiles, hasDefault := c.SanitizeEndpoints(rawEndpoints), make([]P, 0, len(rawProfiles)+1), false
	ensureEndpoint := func(cand E, base, fallbackName string) string {
		route, key := c.routeSignature(cand), strField(cand, "APIKey")
		for _, ep := range endpoints {
			if c.routeSignature(ep) == route && strField(ep, "APIKey") == key {
				return c.EndpointID(ep)
			}
		}
		used := make(map[string]struct{}, len(endpoints))
		for _, ep := range endpoints {
			used[c.EndpointID(ep)] = struct{}{}
		}
		epID := firstNonEmpty(base, c.DefaultEndpointBase)
		if hasKey(used, epID) {
			for suffix := 2; ; suffix++ {
				if next := epID + "-" + strconv.Itoa(suffix); !hasKey(used, next) {
					epID = next
					break
				}
			}
		}
		setStrField(&cand, "ID", epID)
		setStrField(&cand, "Name", firstNonEmpty(strField(cand, "Name"), fallbackName))
		endpoints = append(endpoints, cand)
		return epID
	}
	for _, p := range rawProfiles {
		if preMigrate != nil {
			p = preMigrate(p)
		}
		id, epID := c.ProfileID(p), strings.TrimSpace(strField(p, "EndpointID"))
		if id == "" {
			if epID == "" && profileHasRouting[E](p) {
				setStrField(&p, "EndpointID", ensureEndpoint(c.EndpointFromProfile(p, ""), c.DefaultEndpointBase, strField(p, "Name")))
			}
			profiles = append(profiles, c.ClearProfileRoute(p))
			continue
		}
		hasDefault = hasDefault || id == c.DefaultID
		if epID == "" {
			cand, base := c.EndpointFromProfile(p, ""), id+"-endpoint"
			if id == c.DefaultID {
				cand = c.MergeEndpoint(defaultEp, cand)
				setStrField(&cand, "ID", c.DefaultID)
				base = c.DefaultID
			}
			epID = ensureEndpoint(cand, base, strField(p, "Name"))
		}
		setStrField(&p, "ID", id)
		setStrField(&p, "EndpointID", epID)
		profiles = append(profiles, c.ClearProfileRoute(p))
	}
	return c.SanitizeEndpoints(endpoints), profiles, hasDefault
}

func upsertDefault[T any](items []T, defaultID string, override, fallback T, idOf func(T) string, merge func(T, T) T) []T {
	if _, found := findByID(items, defaultID, idOf); found {
		return upsertByID(items, override, idOf, merge)
	}
	return append(items, merge(fallback, override))
}

func hasKey[K comparable, V any](m map[K]V, k K) bool { _, ok := m[k]; return ok }
func setEndpointID[T any](item *T, id string)         { setStrField(item, "ID", id) }

func strField(v any, name string) string {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	return rv.FieldByName(name).String()
}
func setStrField(ptr any, name, val string) {
	reflect.ValueOf(ptr).Elem().FieldByName(name).SetString(val)
}

func copyMatchingFields(dst, src reflect.Value, skip map[string]bool) {
	for i := range dst.NumField() {
		name := dst.Type().Field(i).Name
		sf := src.FieldByName(name)
		if skip[name] || !sf.IsValid() || sf.Type() != dst.Field(i).Type() {
			continue
		}
		switch v := sf.Interface().(type) {
		case map[string]string:
			dst.Field(i).Set(reflect.ValueOf(maps.Clone(v)))
		case map[string]any:
			dst.Field(i).Set(reflect.ValueOf(cloneAnyMap(v)))
		default:
			if sf.Kind() == reflect.Pointer && !sf.IsNil() && sf.Type().Elem().Kind() == reflect.Struct {
				cp := reflect.New(sf.Type().Elem())
				cp.Elem().Set(sf.Elem())
				dst.Field(i).Set(cp)
			} else {
				dst.Field(i).Set(sf)
			}
		}
	}
}

func originCredentialScope(baseURL, provider string) string {
	if baseURL = strings.TrimSpace(baseURL); baseURL != "" {
		if parsed, err := url.Parse(baseURL); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			return "origin:" + strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host)
		}
		return "endpoint:" + strings.ToLower(strings.TrimRight(baseURL, "/"))
	}
	return "provider:" + strings.ToLower(strings.TrimSpace(provider))
}

func overrideTrim(dst *string, src string) {
	if src != "" {
		*dst = strings.TrimSpace(src)
	}
}

func cloneAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	return mergeAnyMap(nil, m)
}

func mergeAnyMap(parent, child map[string]any) map[string]any {
	out := make(map[string]any, len(parent)+len(child))
	for _, src := range []map[string]any{parent, child} {
		for k, v := range src {
			if nested, ok := v.(map[string]any); ok {
				base, _ := out[k].(map[string]any)
				out[k] = mergeAnyMap(base, nested)
			} else {
				out[k] = v
			}
		}
	}
	return out
}
