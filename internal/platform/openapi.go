package platform

import "strings"

// OpenAPI describes implemented consumer routes using a static OpenAPI 3.1
// table rather than runtime reflection. Management APIs and host internals are
// deliberately absent from scoped discovery.
func OpenAPI() map[string]any {
	ref := func(name string) map[string]any { return map[string]any{"$ref": "#/components/schemas/" + name} }
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer", "minimum": 0}
	boolean := map[string]any{"type": "boolean"}
	jsonObject := map[string]any{"type": "object", "additionalProperties": true}
	array := func(items any) map[string]any { return map[string]any{"type": "array", "items": items} }
	object := func(props map[string]any, required ...string) map[string]any {
		out := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			out["required"] = required
		}
		return out
	}

	schemas := map[string]any{
		"Error":                 object(map[string]any{"code": str, "messageKey": str, "diagnostic": str, "retryAt": str, "fields": array(jsonObject)}, "code", "messageKey"),
		"AssetRef":              object(map[string]any{"kind": map[string]any{"type": "string", "enum": []string{"project", "generated", "shared"}}, "path": str}, "kind", "path"),
		"File":                  object(map[string]any{"content": str, "revision": str}, "content", "revision"),
		"FileMutation":          object(map[string]any{"path": str, "content": str, "expectedRevision": map[string]any{"type": []string{"string", "null"}}}, "path"),
		"ToolResult":            object(map[string]any{"content": str, "data": jsonObject}, "content"),
		"Capabilities":          jsonObject,
		"Context":               jsonObject,
		"ConfigurationDocument": jsonObject,
		"ConfigurationInput":    object(map[string]any{"expectedRevision": str, "releaseId": str, "overrides": jsonObject}, "expectedRevision", "releaseId", "overrides"),
		"EnsureSession":         object(map[string]any{"projectId": str, "definition": str, "key": str}, "projectId", "definition", "key"),
		"AgentSession":          jsonObject,
		"RunInput":              object(map[string]any{"commandId": str, "input": object(map[string]any{"text": str, "context": jsonObject}, "text")}, "commandId", "input"),
		"RunResult":             jsonObject,
		"History":               object(map[string]any{"items": array(object(map[string]any{"recordId": str, "role": str, "text": str, "createdAt": str}, "recordId", "role", "text", "createdAt")), "cursor": str}, "items", "cursor"),
		"LibraryItem":           jsonObject,
		"LibraryPage":           object(map[string]any{"items": array(ref("LibraryItem")), "total": integer, "nextOffset": integer}, "items", "total"),
		"LibraryWrite":          object(map[string]any{"item": ref("LibraryItem"), "baseRevision": str, "sourceName": str, "sourceId": str, "sourceHash": str}, "item"),
		"LibraryCategory":       object(map[string]any{"id": str, "name": str}, "id", "name"),
		"ContentSource":         object(map[string]any{"url": str, "ref": str, "path": str, "commit": str, "sha256": str}, "url"),
		"ImageRequest": object(map[string]any{
			"source": ref("AssetRef"), "references": array(ref("AssetRef")), "mask": ref("AssetRef"), "selection": jsonObject,
			"commandId": str, "modelSlot": str, "modelId": str, "prompt": str,
			"size": str, "aspectRatio": str, "resolution": str, "quality": str, "outputFormat": str,
		}, "commandId", "prompt"),
		"GeneratedImage":     object(map[string]any{"asset": ref("AssetRef"), "mimeType": str, "sizeBytes": integer, "revisedPrompt": str}, "asset", "mimeType", "sizeBytes"),
		"ImageResult":        object(map[string]any{"commandId": str, "modelId": str, "status": str, "images": array(ref("GeneratedImage")), "error": ref("Error")}, "commandId", "status", "images"),
		"StoryInstanceInput": object(map[string]any{"commandId": str, "title": str, "setup": jsonObject}, "commandId", "title"),
		"StoryInstance":      jsonObject,
		"StorySnapshot":      jsonObject,
		"StoryState":         jsonObject,
		"StoryScene":         object(map[string]any{"turn": jsonObject, "previousTurn": jsonObject, "state": ref("StoryState")}, "turn", "state"),
		"StoryHistory":       object(map[string]any{"turns": array(jsonObject), "beforeCursor": str, "hasMore": boolean}, "turns", "hasMore"),
		"StoryConfiguration": jsonObject,
		"StoryPreset":        object(map[string]any{"kind": str, "id": str, "name": str, "description": str, "revision": str, "content": jsonObject}, "kind", "id", "name"),
		"StoryPresetImport":  object(map[string]any{"kind": str, "name": str, "description": str, "content": jsonObject}, "kind", "name", "content"),
		"StoryCommand":       object(map[string]any{"kind": str, "commandId": str, "message": str, "locale": str, "operationId": str, "interruptionId": str, "branchId": str, "turnId": str, "versionTurnId": str, "title": str}, "kind", "commandId"),
		"StoryRecord":        object(map[string]any{"revision": integer, "schemaVersion": integer, "value": jsonObject}, "revision", "schemaVersion", "value"),
		"StoryRecordRequest": object(map[string]any{"key": str, "branchId": str, "turnId": str, "sourceRevision": str, "expectedRevision": integer, "schemaVersion": integer, "value": jsonObject}, "key"),
	}

	type routeSpec struct {
		method, path, summary, success string
		req, resp                      any
		query                          []string
		requiredQuery                  bool
	}
	routes := []routeSpec{
		{"get", "/context", "Read the bound runtime context", "200", nil, ref("Context"), nil, false},
		{"get", "/settings", "Read settings for the owning installed release", "200", nil, ref("ConfigurationDocument"), nil, false},
		{"put", "/settings", "Save owning extension preferences through native revision checks", "200", ref("ConfigurationInput"), ref("ConfigurationDocument"), nil, false},
		{"get", "/capabilities", "Read capability admission conditions and capacity limits", "200", nil, ref("Capabilities"), nil, false},
		{"get", "/openapi.json", "Read this API description", "200", nil, jsonObject, nil, false},
		{"get", "/contributions", "List visible pinned capabilities", "200", nil, array(jsonObject), nil, false},
		{"get", "/agents/definitions", "List allowed Agent definitions", "200", nil, object(map[string]any{"items": array(str)}, "items"), nil, false},
		{"post", "/agents/sessions", "Ensure an immutable Agent configuration under a stable key", "201", ref("EnsureSession"), ref("AgentSession"), nil, false},
		{"get", "/agents/sessions/{sessionId}", "Read a session binding", "200", nil, ref("AgentSession"), nil, false},
		{"get", "/agents/sessions/{sessionId}/history", "Read a bounded history page", "200", nil, ref("History"), []string{"cursor", "limit"}, false},
		{"post", "/agents/sessions/{sessionId}/runs", "Durably admit or recover one commandId", "202", ref("RunInput"), ref("RunResult"), nil, false},
		{"get", "/agents/sessions/{sessionId}/runs", "Find a command after refresh or restart", "200", nil, ref("RunResult"), []string{"commandId"}, false},
		{"get", "/agents/runs/{runId}", "Read a current or durable result", "200", nil, ref("RunResult"), nil, false},
		{"get", "/agents/runs/{runId}/events", "Subscribe to run events", "200", nil, str, nil, false},
		{"post", "/agents/runs/{runId}/cancel", "Request cancellation without deleting history", "200", nil, ref("RunResult"), nil, false},
		{"post", "/agents/runs/{runId}/interactions/{interactionId}/responses", "Answer an ordinary question; permission approval is forbidden", "204", jsonObject, nil, nil, false},
		{"post", "/tools/{providerId}/{toolId}/invoke", "Invoke a selected tool with its validated input", "200", object(map[string]any{"input": jsonObject}, "input"), ref("ToolResult"), nil, false},
		{"get", "/library/items", "Read a page from the bound Project library", "200", nil, ref("LibraryPage"), []string{"query", "offset", "limit"}, false},
		{"get", "/library/categories", "Read valid category IDs and names for the bound Project", "200", nil, array(ref("LibraryCategory")), nil, false},
		{"get", "/library/items/{id}", "Read one library item including its full content", "200", nil, ref("LibraryItem"), nil, false},
		{"post", "/library/items", "Save an explicitly adopted item through the native library", "200", ref("LibraryWrite"), ref("LibraryItem"), nil, false},
		{"get", "/project-content/file", "Read bounded text in a declared Project content directory", "200", nil, ref("File"), []string{"path"}, false},
		{"put", "/project-content/file", "Save text using compare-and-swap", "200", ref("FileMutation"), object(map[string]any{"revision": str}, "revision"), nil, false},
		{"post", "/project-content/adopt", "Copy authorized raster bytes into a new Project file", "200", object(map[string]any{"path": str, "asset": ref("AssetRef")}, "path", "asset"), ref("GeneratedImage"), nil, false},
		{"post", "/project-content/assets", "Create an immutable raster file in a declared Project directory", "200", str, ref("GeneratedImage"), []string{"path"}, false},
		{"get", "/assets/content", "Read authorized raster or audio bytes using a portable asset reference", "200", nil, nil, []string{"kind", "path"}, false},
		{"post", "/assets/upload", "Adopt raster or audio bytes into shared extension content", "200", str, ref("GeneratedImage"), nil, false},
		{"get", "/assets/documents", "List this Project and extension's JSON authoring content", "200", nil, object(map[string]any{"items": array(str)}, "items"), nil, false},
		{"get", "/assets/document", "Read a JSON authoring document and its revision", "200", nil, ref("File"), []string{"path"}, false},
		{"put", "/assets/document", "Save a JSON authoring document with compare-and-swap", "200", ref("FileMutation"), object(map[string]any{"revision": str}, "revision"), nil, false},
		{"post", "/assets/source", "Download a public GitHub source archive or checksum-pinned release ZIP", "200", ref("ContentSource"), nil, nil, false},
		{"get", "/images/models", "List configured image models for the bound Project", "200", nil, array(jsonObject), nil, false},
		{"post", "/images/generations", "Start or recover an image request without replaying a paid operation", "202", ref("ImageRequest"), ref("ImageResult"), nil, false},
		{"get", "/images/generations/{commandId}", "Find this scope's image request after reconnection", "200", nil, ref("ImageResult"), nil, false},
		{"post", "/images/generations/{commandId}/cancel", "Cancel this scope's image request", "200", nil, ref("ImageResult"), nil, false},
		{"get", "/story/events", "Follow provisional prose for the observed Story operation", "200", nil, str, []string{"operationId", "includeActivity"}, false},
		{"get", "/story", "Read the linked Story's player-visible snapshot", "200", nil, ref("StorySnapshot"), nil, false},
		{"post", "/story/instances", "Create an independent play with this view's bound Project and engine release", "201", ref("StoryInstanceInput"), ref("StoryInstance"), nil, false},
		{"get", "/story/state", "Read committed current state or a historical turn", "200", nil, ref("StoryState"), []string{"branchId", "turnId"}, false},
		{"get", "/story/scene", "Inspect one exact recorded turn version without changing the current Story path", "200", nil, ref("StoryScene"), []string{"branchId", "turnId", "sourceRevision"}, true},
		{"get", "/story/presets", "Discover portable content from the six native Story preset libraries", "200", nil, array(ref("StoryPreset")), nil, false},
		{"post", "/story/presets/import", "Create or verify a native content-addressed preset copy", "200", ref("StoryPresetImport"), ref("StoryPreset"), nil, false},
		{"put", "/story/pacing", "Update native target character count for future turns", "200", object(map[string]any{"replyTargetChars": integer}, "replyTargetChars"), ref("StorySnapshot"), nil, false},
		{"put", "/story/configuration", "Configure native modules and Story-local initial Actors before the first turn", "200", ref("StoryConfiguration"), ref("StorySnapshot"), nil, false},
		{"get", "/story/history", "Read earlier turns in an authorized Story branch", "200", nil, ref("StoryHistory"), []string{"branchId", "beforeCursor", "limit"}, false},
		{"post", "/story/commands", "Perform an existing Story operation through its canonical command path", "200", ref("StoryCommand"), ref("StorySnapshot"), nil, false},
		{"get", "/story/records", "Read extension JSON bound to a Story or exact turn revision", "200", nil, ref("StoryRecord"), []string{"key", "branchId", "turnId", "sourceRevision"}, false},
		{"put", "/story/records", "Commit extension JSON to the same Story journal with revision protection", "200", ref("StoryRecordRequest"), ref("StoryRecord"), nil, false},
	}
	for _, prefix := range []string{"/game-data", "/plugin-data"} {
		routes = append(routes,
			routeSpec{"get", prefix + "/files", "List this scope's portable files", "200", nil, object(map[string]any{"items": array(jsonObject)}, "items"), []string{"directory"}, false},
			routeSpec{"get", prefix + "/file", "Read a UTF-8 file and its revision", "200", nil, ref("File"), []string{"path"}, false},
			routeSpec{"put", prefix + "/file", "Write a file with compare-and-swap", "200", ref("FileMutation"), object(map[string]any{"revision": str}, "revision"), nil, false},
			routeSpec{"delete", prefix + "/file", "Delete a file with compare-and-swap", "204", ref("FileMutation"), nil, nil, false},
		)
	}

	paths := map[string]any{}
	for _, spec := range routes {
		resp := map[string]any{"description": "Operation completed"}
		if strings.HasSuffix(spec.path, "/events") {
			resp["content"] = map[string]any{"text/event-stream": map[string]any{"schema": str}}
		} else if spec.resp != nil {
			resp["content"] = map[string]any{"application/json": map[string]any{"schema": spec.resp}}
		}
		op := map[string]any{
			"summary": spec.summary,
			"responses": map[string]any{
				spec.success: resp,
				"default":    map[string]any{"description": "Localized error", "content": map[string]any{"application/json": map[string]any{"schema": ref("Error")}}},
			},
		}
		params := []map[string]any{}
		for _, seg := range strings.Split(spec.path, "/") {
			if strings.HasPrefix(seg, "{") {
				params = append(params, map[string]any{"name": strings.Trim(seg, "{}"), "in": "path", "required": true, "schema": str})
			}
		}
		for _, q := range spec.query {
			p := map[string]any{"name": q, "in": "query", "schema": str}
			if spec.requiredQuery {
				p["required"] = true
			}
			params = append(params, p)
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if spec.req != nil {
			op["requestBody"] = map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": spec.req}}}
		}
		item, _ := paths[spec.path].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[spec.path] = item
		}
		item[spec.method] = op
	}
	return map[string]any{
		"openapi":    "3.1.0",
		"info":       map[string]string{"title": "Denova Platform", "version": "1.0.0"},
		"servers":    []map[string]string{{"url": "/api/platform/v1"}},
		"security":   []map[string]any{{"bearerAuth": []string{}}},
		"components": map[string]any{"schemas": schemas, "securitySchemes": map[string]any{"bearerAuth": map[string]string{"type": "http", "scheme": "bearer"}}},
		"paths":      paths,
	}
}
