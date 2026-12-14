package resourceexchange

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"denova/config"
	"denova/internal/agents/skills"
	"denova/internal/app/resourcecatalog"
	"denova/internal/book"
	"denova/internal/book/character"
	"denova/internal/book/lore"
	"denova/internal/buildinfo"
	"denova/internal/platform"
	"denova/internal/portablepath"
	"denova/internal/revisionfile"
	"denova/internal/style"
	"github.com/Masterminds/semver/v3"
	"github.com/google/uuid"
)

func (s *Service) previewPath(id string) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", fmt.Errorf("invalid preview ID")
	}
	return filepath.Join(s.root, "resource-exchange", "previews", id), nil
}

func findOwnedExtension(items []Installation, kind, id string) (Installation, bool) {
	for _, it := range items {
		if it.Tracking == "tracked" && slices.ContainsFunc(it.Bindings, func(b Binding) bool {
			return b.Ownership == "owned" && b.Local.Kind == kind && b.Local.ID == id
		}) {
			return it, true
		}
	}
	return Installation{}, false
}

func (s *Service) Preview(ctx context.Context, source Source, data []byte) (Preview, error) {
	var files map[string][]byte
	var err error
	if source.Kind == "file" {
		if files, err = platform.ArchiveFiles(data); err != nil {
			return s.PreviewCharacter(ctx, source, data, character.ImportOptions{ClassificationMode: lore.ClassificationModeHeuristic}, lore.DefaultCategories())
		}
		files, source = unwrapArchive(files), Source{Kind: "file", Filename: filepath.Base(source.Filename)}
	} else {
		if err := validateSource(source); err != nil {
			return Preview{}, err
		}
		if source.Kind == "github" {
			resolved, downloaded, dlErr := s.platform.SourceFiles(ctx, platform.GitHubSource{URL: source.URL, Ref: source.Ref, Path: source.Path, Commit: source.Commit})
			if dlErr != nil {
				return Preview{}, dlErr
			}
			source.Ref, source.Commit, files = resolved.Ref, resolved.Commit, subtree(downloaded, source.Path)
		} else {
			if data, err = skills.DownloadRemoteArchive(ctx, source.URL); err != nil {
				return Preview{}, err
			}
			if files, err = platform.ArchiveFiles(data); err != nil {
				return Preview{}, err
			}
			files = subtree(unwrapArchive(files), source.Path)
		}
	}
	if len(files) == 0 {
		return Preview{}, fmt.Errorf("source contains no package files")
	}
	if source.Kind == "github" && (files["denova.plugin.json"] != nil || files["denova.game.json"] != nil) {
		kind := platform.Plugin
		if files["denova.game.json"] != nil {
			kind = platform.Game
		}
		cand, filtered, err := s.platform.PreviewFiles(kind, files, true)
		if err != nil {
			return Preview{}, err
		}
		s.platform.DiscardCandidate(cand.ID)
		files = filtered
	}
	return s.previewFiles(ctx, source, files)
}

func (s *Service) previewFiles(ctx context.Context, source Source, files map[string][]byte) (result Preview, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	active, err := pruneExpiredUUIDDirs(filepath.Join(s.root, "resource-exchange", "previews"), 24*time.Hour)
	if err != nil {
		return Preview{}, err
	}
	if active >= 32 {
		return Preview{}, fmt.Errorf("close unused import previews before opening another")
	}
	result = Preview{ID: uuid.NewString(), Source: source, ExpiresAt: time.Now().UTC().Add(24 * time.Hour), Candidates: []PackagePreview{}}
	dir, _ := s.previewPath(result.ID)
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	if err = writeFiles(filepath.Join(dir, "files"), files); err != nil {
		return Preview{}, err
	}
	var roots []string
	if _, ok := files["denova-pack.json"]; ok {
		roots = []string{"."}
	} else {
		for name := range files {
			if path.Base(name) == "denova-pack.json" {
				roots = append(roots, path.Dir(name))
			}
		}
		slices.Sort(roots)
	}
	switch {
	case len(roots) > 0:
		for _, root := range roots {
			var manifest Manifest
			if err = decode(subtree(files, root)["denova-pack.json"], &manifest); err != nil {
				return Preview{}, err
			}
			cand, prepErr := s.preparePackage(ctx, dir, root, manifest)
			if prepErr != nil {
				return Preview{}, prepErr
			}
			result.Candidates = append(result.Candidates, cand)
		}
	case files["denova.plugin.json"] != nil || files["denova.game.json"] != nil:
		if files["denova.plugin.json"] != nil && files["denova.game.json"] != nil {
			return Preview{}, fmt.Errorf("ambiguous extension manifests")
		}
		kind := "extension.plugin"
		if files["denova.game.json"] != nil {
			kind = "extension.game"
		}
		cand, prepErr := s.preparePackage(ctx, dir, ".", Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "native", Name: "Extension"}, Resources: []Resource{{ID: "extension", Kind: kind, Path: "."}}})
		if prepErr != nil {
			return Preview{}, prepErr
		}
		ext := cand.Resources[0].Extension
		cand.Format, cand.Package = kind, PackageInfo{ID: "ext-" + strings.ReplaceAll(ext.Manifest.ID, ".", "-"), Name: ext.Manifest.Name.English, Version: ext.Manifest.Version}
		result.Candidates = append(result.Candidates, cand)
	default:
		skPreview, prepErr := skills.PreviewDirectory(ctx, nil, skills.ScopeUser, filepath.Join(dir, "files"))
		if prepErr != nil {
			return Preview{}, prepErr
		}
		for _, sk := range skPreview.Candidates {
			if sk.InvalidReason != "" {
				return Preview{}, fmt.Errorf("invalid Skill %s: %s", sk.Name, sk.InvalidReason)
			}
			cand, prepErr := s.preparePackage(ctx, dir, ".", Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "skill-" + sk.Name, Name: sk.Name, Description: sk.Description}, Resources: []Resource{{ID: "skill", Kind: "skill", Path: sk.SourcePath}}})
			if prepErr != nil {
				return Preview{}, prepErr
			}
			cand.ID, cand.Format = sk.ID, "skill"
			result.Candidates = append(result.Candidates, cand)
		}
	}
	if len(result.Candidates) == 0 {
		return Preview{}, fmt.Errorf("no supported package found")
	}
	_, err = writeJSONFile(ctx, filepath.Join(dir, "preview.json"), "", result)
	return result, err
}

func (s *Service) preparePackage(ctx context.Context, dir, root string, manifest Manifest) (PackagePreview, error) {
	if manifest.Format != "denova.resource-pack" || manifest.SchemaVersion != 1 || !resourceID.MatchString(manifest.Package.ID) || strings.TrimSpace(manifest.Package.Name) == "" || len(manifest.Resources) == 0 || len(manifest.Resources) > 256 {
		return PackagePreview{}, fmt.Errorf("invalid package manifest")
	}
	if manifest.Package.MinVersion != "" {
		minimum, err := semver.StrictNewVersion(manifest.Package.MinVersion)
		if err != nil {
			return PackagePreview{}, err
		}
		if buildinfo.Version != "dev" {
			if cur, err := semver.NewVersion(buildinfo.Version); err != nil || cur.LessThan(minimum) {
				return PackagePreview{}, fmt.Errorf("package requires Denova %s", minimum)
			}
		}
	}
	if err := validateResourcePaths(manifest.Resources); err != nil {
		return PackagePreview{}, err
	}
	result, seen := PackagePreview{ID: root, Package: manifest.Package, Format: manifest.Format, Resources: []PreviewResource{}, GameDefaults: manifest.GameDefaults}, map[string]bool{}
	for _, res := range manifest.Resources {
		if !resourceID.MatchString(res.ID) || seen[res.ID] || !validKind(res.Kind) {
			return result, fmt.Errorf("invalid resource identity or kind")
		}
		seen[res.ID] = true
		if res.Path != "." {
			if err := portablepath.Validate(res.Path); err != nil {
				return result, err
			}
		}
		res.Path = path.Join(root, res.Path)
		for i, asset := range res.Assets {
			if err := portablepath.Validate(asset); err != nil {
				return result, err
			}
			res.Assets[i] = path.Join(root, asset)
			if info, err := os.Stat(filepath.Join(dir, "files", filepath.FromSlash(res.Assets[i]))); err != nil {
				return result, err
			} else if !info.Mode().IsRegular() {
				return result, fmt.Errorf("asset must be a regular file")
			}
		}
		item, location := PreviewResource{Resource: res, Root: root}, filepath.Join(dir, "files", filepath.FromSlash(res.Path))
		var raw []byte
		switch res.Kind {
		case "extension.plugin", "extension.game":
			extFiles, err := readFiles(location)
			if err != nil {
				return result, err
			}
			for name := range extFiles {
				if path.Base(name) == "denova-pack.json" {
					return result, fmt.Errorf("nested package manifest in extension")
				}
			}
			ext, _, err := s.platform.PreviewFiles(extKind(res.Kind), extFiles, false)
			if err != nil {
				return result, err
			}
			s.platform.DiscardCandidate(ext.ID)
			item.Extension, item.Name, item.Digest = &ext, ext.Manifest.Name.English, ext.Digest
		case "skill":
			skPrev, err := skills.PreviewDirectory(ctx, nil, skills.ScopeUser, location)
			if err != nil {
				return result, err
			}
			if len(skPrev.Candidates) != 1 || skPrev.Candidates[0].InvalidReason != "" {
				return result, fmt.Errorf("resource must contain exactly one valid Skill")
			}
			item.Name, item.Description = skPrev.Candidates[0].Name, skPrev.Candidates[0].Description
			skFiles, err := readFiles(location)
			if err != nil {
				return result, err
			}
			if raw, err = archiveBytes(skFiles); err != nil {
				return result, err
			}
		default:
			var err error
			if raw, err = os.ReadFile(location); err != nil {
				return result, err
			}
			if res.Kind != "style.reference" {
				if err := validatePayload(res.Kind, raw); err != nil {
					return result, err
				}
			}
			switch {
			case collectionPath(res.Kind) != "":
				var col portableCollection[json.RawMessage]
				if err := json.Unmarshal(raw, &col); err != nil {
					return result, err
				}
				item.Name, item.ItemCount = manifest.Package.Name, len(col.Items)
			case res.Kind == "project.cover":
				item.Name = "Cover"
			case res.Kind == "project.creator":
				item.Name = "CREATOR.md"
			case res.Kind == "style.reference":
				item.Name = path.Base(res.Path)
			default:
				var meta struct {
					Name             string `json:"name"`
					Title            string `json:"title"`
					Description      string `json:"description"`
					BriefDescription string `json:"brief_description"`
				}
				if err := json.Unmarshal(raw, &meta); err != nil {
					return result, err
				}
				item.Name, item.Description = firstNonEmpty(meta.Name, meta.Title), firstNonEmpty(meta.Description, meta.BriefDescription)
			}
		}
		if item.Extension == nil {
			if len(res.Assets) > 0 {
				digestFiles := map[string][]byte{"resource": raw}
				for _, asset := range res.Assets {
					data, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(asset)))
					if err != nil {
						return result, err
					}
					digestFiles[asset] = data
				}
				payload, err := archiveBytes(digestFiles)
				if err != nil {
					return result, err
				}
				item.Digest = revisionfile.Revision(payload)
			} else {
				item.Digest = revisionfile.Revision(raw)
			}
		}
		result.Resources = append(result.Resources, item)
	}
	for i := range result.Resources {
		if item := &result.Resources[i]; item.Extension != nil {
			for _, dep := range item.Extension.Manifest.Requires {
				for _, p := range result.Resources {
					if p.Kind == "extension.plugin" && p.Extension.Manifest.ID == dep.PluginID && !slices.Contains(item.Requires, p.ID) {
						item.Requires = append(item.Requires, p.ID)
					}
				}
			}
		}
	}
	if _, err := selectResources(result.Resources, []string{result.Resources[0].ID}); err != nil {
		return result, err
	}
	if err := inferReferences(dir, &result); err != nil {
		return result, err
	}
	for _, r := range result.Resources {
		if _, err := selectResources(result.Resources, []string{r.ID}); err != nil {
			return result, err
		}
	}
	return result, validatePackageGameDefaults(dir, result)
}

func selectResources(resources []PreviewResource, selected []string) ([]PreviewResource, error) {
	byID := make(map[string]PreviewResource, len(resources))
	for _, r := range resources {
		byID[r.ID] = r
	}
	state, result := map[string]int{}, []PreviewResource{}
	var visit func(string) error
	visit = func(id string) error {
		if state[id] == 1 {
			return fmt.Errorf("resource dependency cycle")
		}
		if state[id] == 2 {
			return nil
		}
		r, ok := byID[id]
		if !ok {
			return fmt.Errorf("missing resource dependency %s", id)
		}
		state[id] = 1
		for _, dep := range r.Requires {
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[id], result = 2, append(result, r)
		return nil
	}
	for _, id := range selected {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("select at least one resource")
	}
	return result, nil
}

func (s *Service) loadPreview(id string) (Preview, string, error) {
	dir, err := s.previewPath(id)
	if err != nil {
		return Preview{}, "", err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "preview.json"))
	if err != nil {
		return Preview{}, "", err
	}
	var preview Preview
	if err := json.Unmarshal(raw, &preview); err != nil {
		return Preview{}, "", err
	}
	if preview.ID != id || time.Now().After(preview.ExpiresAt) {
		return Preview{}, "", fmt.Errorf("import preview expired")
	}
	return preview, dir, nil
}

func (s *Service) ReadPreview(_ context.Context, id string) (Preview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	preview, _, err := s.loadPreview(id)
	return preview, err
}

func (s *Service) DiscardPreview(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.installations(context.Background())
	if err != nil {
		return err
	}
	if slices.ContainsFunc(items, func(it Installation) bool {
		return it.Tracking == "tracked" && it.UpdateMode == "auto_apply" && it.PendingPreviewID == id
	}) {
		return nil
	}
	dir, err := s.previewPath(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func (s *Service) PreviewFiles(ctx context.Context, previewID, candidateID, resID, selected, itemID string) (ResourceFiles, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	preview, dir, err := s.loadPreview(previewID)
	if err != nil {
		return ResourceFiles{}, err
	}
	var resource *PreviewResource
	for _, cand := range preview.Candidates {
		if cand.ID == candidateID {
			if idx := slices.IndexFunc(cand.Resources, func(r PreviewResource) bool { return r.ID == resID }); idx >= 0 {
				resource = &cand.Resources[idx]
			}
		}
	}
	if resource == nil {
		return ResourceFiles{}, fmt.Errorf("resource candidate unavailable")
	}
	files, location := map[string][]byte{}, filepath.Join(dir, "files", filepath.FromSlash(resource.Path))
	if isDirKind(resource.Kind) {
		if files, err = readFiles(location); err != nil {
			return ResourceFiles{}, err
		}
	} else {
		raw, err := os.ReadFile(location)
		if err != nil {
			return ResourceFiles{}, err
		}
		files[resource.Path] = raw
	}
	result := ResourceFiles{Files: make([]PreviewFile, 0, len(files))}
	for name, raw := range files {
		result.Files = append(result.Files, PreviewFile{Path: name, Bytes: len(raw)})
	}
	slices.SortFunc(result.Files, func(a, b PreviewFile) int { return strings.Compare(a.Path, b.Path) })
	var itemContent []byte
	if collectionPath(resource.Kind) != "" {
		var col portableCollection[json.RawMessage]
		if err := json.Unmarshal(files[resource.Path], &col); err != nil {
			return ResourceFiles{}, err
		}
		for _, raw := range col.Items {
			var it struct {
				CollectionPreviewItem
				Title string `json:"title"`
			}
			if err := json.Unmarshal(raw, &it); err != nil {
				return ResourceFiles{}, err
			}
			if resource.Kind == "game.openings" {
				it.Name = it.Title
			}
			result.Items = append(result.Items, it.CollectionPreviewItem)
			if it.ID == itemID {
				itemContent = raw
			}
		}
	}
	if itemID != "" && itemContent == nil {
		return ResourceFiles{}, fmt.Errorf("item not in collection")
	}
	if selected != "" {
		raw, ok := files[selected]
		if !ok {
			return ResourceFiles{}, fmt.Errorf("file not in resource")
		}
		if itemContent != nil {
			raw = itemContent
		}
		result.Path, result.Binary = selected, !utf8.Valid(raw) || strings.ContainsRune(string(raw), '\x00')
		if !result.Binary {
			if len(raw) > 64*1024 && resource.Kind != "project.creator" {
				result.Truncated, raw = true, raw[:64*1024]
				for !utf8.Valid(raw) {
					raw = raw[:len(raw)-1]
				}
			}
			result.Content = string(raw)
		}
	}
	return result, ctx.Err()
}

func (s *Service) PreviewCharacter(ctx context.Context, source Source, data []byte, options character.ImportOptions, categories []lore.Category) (Preview, error) {
	dir, err := os.MkdirTemp("", "denova-card-")
	if err != nil {
		return Preview{}, err
	}
	defer os.RemoveAll(dir)
	seed, err := json.Marshal(lore.Collection{Version: 3, Categories: categories, Items: []lore.Item{}})
	if err != nil {
		return Preview{}, err
	}
	if err := writeFiles(dir, map[string][]byte{lore.ItemsRelativePath: seed}); err != nil {
		return Preview{}, err
	}
	result, err := character.NewService(dir).ImportTavernCard(source.Filename, data, options)
	if err != nil {
		return Preview{}, err
	}
	items, err := lore.NewStore(dir).ListAll()
	if err != nil {
		return Preview{}, err
	}
	manifest := Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: PackageInfo{ID: "character-card", Name: result.Name}}
	files, col := map[string][]byte{}, portableCollection[json.RawMessage]{Version: 1, Categories: categories, Items: []json.RawMessage{}}
	var loreAssets []string
	for _, item := range items {
		raw, err := portableJSON("lore.entry", item)
		if err != nil {
			return Preview{}, err
		}
		if item.Image != nil {
			var body map[string]json.RawMessage
			if err := json.Unmarshal(raw, &body); err != nil {
				return Preview{}, err
			}
			delete(body, "image")
			if body["materials"], err = json.Marshal(portableMaterials{Entries: []portableMaterial{{AssetPath: "cover.png", OriginalName: source.Filename, Name: item.Name}}, CoverPath: "cover.png"}); err != nil {
				return Preview{}, err
			}
			if raw, err = json.Marshal(body); err != nil {
				return Preview{}, err
			}
			loreAssets = append(loreAssets, "cover.png")
		}
		col.Items = append(col.Items, raw)
	}
	if len(col.Items) > 0 {
		if files["lore.json"], err = json.Marshal(col); err != nil {
			return Preview{}, err
		}
		manifest.Resources = append(manifest.Resources, Resource{ID: "lore", Kind: "lore.collection", Path: "lore.json", Assets: loreAssets})
	}
	if result.OpeningPresetCount > 0 {
		raw, err := os.ReadFile(filepath.Join(dir, "setting", "interactive-openings.json"))
		if err != nil {
			return Preview{}, err
		}
		var native openings
		if err := json.Unmarshal(raw, &native); err != nil {
			return Preview{}, err
		}
		if files["openings.json"], err = json.Marshal(portableCollection[opening]{Version: 1, Items: native.Presets}); err != nil {
			return Preview{}, err
		}
		manifest.Resources = append(manifest.Resources, Resource{ID: "openings", Kind: "game.openings", Path: "openings.json"})
	}
	if result.CoverPath != "" {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(result.CoverPath)))
		if err != nil {
			return Preview{}, err
		}
		files["cover.png"], files["cover.json"] = raw, []byte(`{"asset_path":"cover.png"}`)
		manifest.Resources = append(manifest.Resources, Resource{ID: "cover", Kind: "project.cover", Path: "cover.json", Assets: []string{"cover.png"}})
	}
	if files["denova-pack.json"], err = json.Marshal(manifest); err != nil {
		return Preview{}, err
	}
	preview, err := s.previewFiles(ctx, Source{Kind: "file", Filename: filepath.Base(source.Filename)}, files)
	if err != nil {
		return Preview{}, err
	}
	result.Workspace, result.TargetPath, result.ProjectID, result.ItemIDs = "", "", "", nil
	preview.Character = &result
	pDir, _ := s.previewPath(preview.ID)
	_, err = writeJSONFile(ctx, filepath.Join(pDir, "preview.json"), "", preview)
	return preview, err
}

func (s *Service) PreviewExtension(ctx context.Context, id string) (Preview, error) {
	cand, err := s.platform.CandidateInfo(id)
	if err != nil {
		return Preview{}, err
	}
	files, err := s.platform.CandidateFiles(id)
	if err != nil {
		return Preview{}, err
	}
	source := Source{Kind: "file", Filename: cand.Manifest.ID + ".zip"}
	if o := cand.Source; o != nil {
		source = Source{Kind: "github", URL: o.URL, Ref: o.Ref, Path: strings.TrimPrefix(o.Path, "."), Commit: o.Commit}
	}
	return s.previewFiles(ctx, source, files)
}

func (s *Service) PlanExtension(ctx context.Context, id string, grants []string) (Plan, error) {
	preview, err := s.PreviewExtension(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	cand, res := preview.Candidates[0], preview.Candidates[0].Resources[0]
	items, err := s.Installations(ctx)
	if err != nil {
		return Plan{}, err
	}
	req := PlanRequest{PreviewID: preview.ID, CandidateID: cand.ID, Resources: []string{res.ID}, Grants: map[string][]string{res.ID: grants}}
	if it, ok := findOwnedExtension(items, res.Kind, res.Extension.Manifest.ID); ok {
		if len(it.Bindings) != 1 {
			return Plan{}, ErrBundleOwned
		}
		if it.Bindings[0].ResourceID != res.ID {
			return Plan{}, fmt.Errorf("extension binding differs; update its original installation")
		}
		req.InstallationID, req.UpdateMode, req.Resources = it.ID, it.UpdateMode, []string{it.Bindings[0].ResourceID}
	}
	return s.Plan(ctx, req)
}

func (s *Service) ExtensionOwner(ctx context.Context, ref platform.PackageRef) (Installation, error) {
	items, err := s.Installations(ctx)
	if err != nil {
		return Installation{}, err
	}
	if it, ok := findOwnedExtension(items, "extension."+string(ref.Kind), ref.ID); ok {
		return it, nil
	}
	return Installation{}, fmt.Errorf("extension has no tracked installation")
}

func (s *Service) ExtensionCatalog(ctx context.Context) ([]platform.CatalogEntry, error) {
	entries, err := s.platform.Catalog()
	if err != nil {
		return nil, err
	}
	items, err := s.installations(ctx)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if it, ok := findOwnedExtension(items, "extension."+string(entries[i].Kind), entries[i].ID); ok && it.Source.Kind == "github" {
			src := it.Source
			entries[i].Source = &platform.GitHubSource{URL: src.URL, Ref: src.Ref, Path: src.Path, Commit: src.Commit}
		}
	}
	return entries, nil
}

func (s *Service) CheckExtensionUpdate(ctx context.Context, ref platform.PackageRef) (platform.GitHubUpdate, error) {
	item, err := s.ExtensionOwner(ctx, ref)
	if err != nil {
		return platform.GitHubUpdate{}, err
	}
	preview, err := s.CheckUpdate(ctx, item.ID)
	if err != nil {
		return platform.GitHubUpdate{}, err
	}
	defer s.DiscardPreview(preview.ID)
	cur, _, err := s.loadInstallation(ctx, item.ID)
	if err != nil {
		return platform.GitHubUpdate{}, err
	}
	status := "current"
	if cur.RemoteState == "update_available" {
		status = "available"
	} else if cur.RemoteState != "unchanged" {
		return platform.GitHubUpdate{}, fmt.Errorf("upstream package identity changed")
	}
	src := preview.Source
	return platform.GitHubUpdate{Status: status, Source: platform.GitHubSource{URL: src.URL, Ref: src.Ref, Path: src.Path, Commit: src.Commit}}, nil
}

func (s *Service) PreviewExtensionUpdate(ctx context.Context, ref platform.PackageRef, commit string) (platform.Candidate, error) {
	item, err := s.ExtensionOwner(ctx, ref)
	if err != nil {
		return platform.Candidate{}, err
	}
	if len(item.Bindings) != 1 {
		return platform.Candidate{}, fmt.Errorf("update this extension through its resource bundle")
	}
	if item.Source.Kind != "github" {
		return platform.Candidate{}, fmt.Errorf("extension has no GitHub source")
	}
	cand, err := s.platform.PreviewGitHub(ctx, platform.GitHubSource{URL: item.Source.URL, Ref: item.Source.Ref, Path: item.Source.Path, Commit: commit})
	if err != nil {
		return cand, err
	}
	if cand.Kind != ref.Kind || cand.Manifest.ID != ref.ID {
		s.platform.DiscardCandidate(cand.ID)
		return platform.Candidate{}, fmt.Errorf("upstream extension identity changed")
	}
	return cand, nil
}

func (s *Service) ExportResources(ctx context.Context, projectID string) ([]ExportResource, error) {
	result := []ExportResource{}
	for _, adapter := range presetAdapters {
		items, err := adapter.list(s.catalog)
		if err != nil {
			return nil, err
		}
		result = append(result, items...)
	}
	refs, err := s.catalog.StyleReferences()
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if !ref.Missing {
			result = append(result, ExportResource{Local: LocalRef{Kind: "style.reference", Scope: "global", ID: filepath.Base(ref.Path)}, Name: ref.Name, Description: ref.Description})
		}
	}
	skSnap, err := s.catalog.SkillSnapshot(ctx, resourcecatalog.ProjectSkills(projectID))
	if err != nil {
		return nil, err
	}
	for _, sk := range skSnap.Skills {
		if sk.Scope == skills.ScopeBuiltin || (sk.Scope == skills.ScopeShared && (!sk.Active || !sk.Enabled)) {
			continue
		}
		local := LocalRef{Kind: "skill", Scope: string(sk.Scope), ID: sk.Name}
		if sk.Scope == skills.ScopeWorkspace {
			local.ProjectID = projectID
		}
		result = append(result, ExportResource{Local: local, Name: sk.Name, Description: sk.Description})
	}
	for _, kind := range []platform.Kind{platform.Plugin, platform.Game} {
		items, err := s.platform.List(kind)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.Removed {
				continue
			}
			for _, rel := range it.Releases {
				if rel.Digest == it.CurrentRelease {
					result = append(result, ExportResource{Local: LocalRef{Kind: "extension." + string(kind), Scope: "global", ID: it.ID}, Name: rel.Manifest.Name.English})
				}
			}
		}
	}
	if projectID == "" {
		return result, nil
	}
	_, layout, err := s.registry.Resolve(projectID, true)
	if err != nil {
		return nil, err
	}
	if items, err := lore.NewStore(layout.ContentRoot).ListAll(); err != nil {
		return nil, err
	} else if len(items) > 0 {
		result = append(result, ExportResource{Local: LocalRef{Kind: "lore.collection", Scope: "project", ProjectID: projectID, ID: "all"}, Name: "Lore", ItemCount: len(items)})
	}
	installs, err := s.installations(ctx)
	if err != nil {
		return nil, err
	}
	for _, inst := range installs {
		for _, b := range inst.Bindings {
			if collectionPath(b.Local.Kind) != "" && b.Local.ProjectID == projectID {
				result = append(result, ExportResource{Local: b.Local, Name: inst.Package.Name, ItemCount: len(b.Members)})
			}
		}
	}
	if snap, err := s.snapshot(ctx, FileTarget{ProjectID: projectID, Path: openingPath}); err != nil {
		return nil, err
	} else if snap.Exists {
		var col openings
		if err := json.Unmarshal(snap.Content, &col); err != nil {
			return nil, err
		}
		if len(col.Presets) > 0 {
			result = append(result, ExportResource{Local: LocalRef{Kind: "game.openings", Scope: "project", ProjectID: projectID, ID: "all"}, Name: "Openings", ItemCount: len(col.Presets)})
		}
	}
	if snap, err := s.snapshot(ctx, FileTarget{ProjectID: projectID, Path: book.CreatorFileName}); err != nil {
		return nil, err
	} else if snap.Exists && len(bytes.TrimSpace(snap.Content)) > 0 {
		result = append(result, ExportResource{Local: LocalRef{Kind: "project.creator", Scope: "project", ProjectID: projectID, ID: "creator"}, Name: book.CreatorFileName})
	}
	if snap, err := s.snapshot(ctx, FileTarget{ProjectID: projectID, Path: coverPath}); err != nil {
		return nil, err
	} else if snap.Exists {
		result = append(result, ExportResource{Local: LocalRef{Kind: "project.cover", Scope: "project", ProjectID: projectID, ID: "cover"}, Name: "Cover"})
	}
	return result, nil
}

func (s *Service) exportResource(ctx context.Context, ref LocalRef) (map[string][]byte, error) {
	if err := validateLocalRef(ref); err != nil {
		return nil, fmt.Errorf("invalid export resource")
	}
	if adapter, ok := presetAdapterByKind[ref.Kind]; ok {
		val, err := adapter.get(s.catalog, ref.ID)
		if err != nil {
			return nil, err
		}
		raw, err := portableJSON(ref.Kind, val)
		return map[string][]byte{"resource.json": raw}, err
	}
	switch ref.Kind {
	case "style.reference":
		doc, err := s.catalog.StyleReferenceFile(style.StoragePath(ref.ID))
		return map[string][]byte{"resource.md": []byte(doc.Content)}, err
	case "skill":
		snap, err := s.catalog.SkillSnapshot(ctx, resourcecatalog.ProjectSkills(ref.ProjectID))
		if err != nil {
			return nil, err
		}
		idx := slices.IndexFunc(snap.Skills, func(sk skills.SkillSummary) bool { return sk.Name == ref.ID && string(sk.Scope) == ref.Scope })
		if idx < 0 {
			return nil, fmt.Errorf("Skill not found")
		}
		files, err := readFiles(filepath.Dir(snap.Skills[idx].Path))
		delete(files, ".denova-source.json")
		return files, err
	case "extension.plugin", "extension.game":
		kind := extKind(ref.Kind)
		items, err := s.platform.List(kind)
		if err != nil {
			return nil, err
		}
		idx := slices.IndexFunc(items, func(it platform.Installed) bool { return it.ID == ref.ID && !it.Removed })
		if idx < 0 {
			return nil, fmt.Errorf("extension not found")
		}
		var buf bytes.Buffer
		if err := s.platform.ExportInstalled(platform.ReleaseRef{Package: platform.PackageRef{Kind: kind, ID: ref.ID}, ReleaseID: items[idx].CurrentRelease}, &buf); err != nil {
			return nil, err
		}
		return platform.ArchiveFiles(buf.Bytes())
	case "lore.collection":
		return s.exportLoreCollection(ctx, ref)
	case "game.openings":
		return s.exportOpeningCollection(ctx, ref)
	case "project.creator":
		snap, err := s.snapshot(ctx, FileTarget{ProjectID: ref.ProjectID, Path: book.CreatorFileName})
		if err != nil {
			return nil, err
		}
		return map[string][]byte{book.CreatorFileName: snap.Content}, validateCreator(snap.Content)
	case "project.cover":
		snap, err := s.snapshot(ctx, FileTarget{ProjectID: ref.ProjectID, Path: coverPath})
		if err != nil {
			return nil, err
		}
		if !snap.Exists {
			return nil, fmt.Errorf("cover missing")
		}
		raw, err := json.Marshal(portableImage{AssetPath: "image.png"})
		return map[string][]byte{"resource.json": raw, "image.png": snap.Content}, err
	}
	return nil, fmt.Errorf("unsupported export resource kind %s", ref.Kind)
}

func (s *Service) Export(ctx context.Context, request ExportRequest) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(request.Resources) == 0 || len(request.Resources) > 256 {
		return nil, fmt.Errorf("select between 1 and 256 resources")
	}
	if request.Native {
		if len(request.Resources) != 1 || !isDirKind(request.Resources[0].Kind) {
			return nil, fmt.Errorf("native export supports one Skill or extension")
		}
		files, err := s.exportResource(ctx, request.Resources[0])
		if err != nil {
			return nil, err
		}
		return archiveBytes(files)
	}
	if request.Package.ID == "" {
		request.Package.ID = uuid.NewString()
	}
	if !resourceID.MatchString(request.Package.ID) || strings.TrimSpace(request.Package.Name) == "" {
		return nil, fmt.Errorf("package name and portable ID required")
	}
	resourceIDs, dependencies := map[LocalRef]string{}, map[LocalRef][]LocalRef{}
	var gameDefaults *config.GameCreationDefaults
	if request.InstallationID != "" {
		inst, _, err := s.loadInstallation(ctx, request.InstallationID)
		if err != nil {
			return nil, err
		}
		gameDefaults = inst.GameDefaults
		for _, b := range inst.Bindings {
			for _, id := range b.Requires {
				at := slices.IndexFunc(inst.Bindings, func(o Binding) bool { return o.ResourceID == id })
				if at < 0 {
					return nil, fmt.Errorf("installed dependency missing: %s", id)
				}
				dependencies[b.Local] = append(dependencies[b.Local], inst.Bindings[at].Local)
			}
			if request.Package.ID == inst.Package.ID {
				resourceIDs[b.Local] = b.ResourceID
			}
		}
	}
	platformState, err := s.platform.InstallState()
	if err != nil {
		return nil, err
	}
	manifest := Manifest{Format: "denova.resource-pack", SchemaVersion: 1, Package: request.Package, Resources: []Resource{}}
	files, seen, collectionScopes := map[string][]byte{}, map[LocalRef]string{}, map[string]string{}
	var add func(LocalRef) (string, error)
	add = func(ref LocalRef) (string, error) {
		if id, ok := seen[ref]; ok {
			return id, nil
		}
		if collectionPath(ref.Kind) != "" {
			key := ref.Kind + ":" + ref.ProjectID
			if prev := collectionScopes[key]; prev != "" && (prev == "all" || ref.ID == "all") {
				return "", fmt.Errorf("project and installed collections overlap; select one scope")
			}
			collectionScopes[key] = ref.ID
		}
		if len(seen) >= 256 {
			return "", fmt.Errorf("too many dependencies")
		}
		content, err := s.exportResource(ctx, ref)
		if err != nil {
			return "", err
		}
		identity, _ := json.Marshal(ref)
		id := firstNonEmpty(resourceIDs[ref], uuid.NewSHA1(uuid.NameSpaceURL, append([]byte(request.Package.ID+":"), identity...)).String())
		seen[ref] = id
		prefix := "resources/" + id
		res := Resource{ID: id, Kind: ref.Kind, Path: prefix}
		addDep := func(dep LocalRef) (string, error) {
			depID, err := add(dep)
			if err != nil {
				return "", err
			}
			if !slices.Contains(res.Requires, depID) {
				res.Requires = append(res.Requires, depID)
			}
			return depID, nil
		}
		for _, dep := range dependencies[ref] {
			if _, err := addDep(dep); err != nil {
				return "", err
			}
		}
		if strings.HasPrefix(ref.Kind, "extension.") {
			mFile := "denova.plugin.json"
			if ref.Kind == "extension.game" {
				mFile = "denova.game.json"
			}
			var ext platform.Manifest
			if err := json.Unmarshal(content[mFile], &ext); err != nil {
				return "", err
			}
			deps, err := s.platform.ExportDependencies(ext)
			if err != nil {
				return "", err
			}
			for _, dep := range deps {
				if _, err := addDep(LocalRef{Kind: "extension.plugin", Scope: "global", ID: dep.PluginID}); err != nil {
					return "", err
				}
			}
		}
		if raw, ok := content["resource.json"]; ok && !isDirKind(ref.Kind) {
			res.Path = path.Join(prefix, "resource.json")
			var body map[string]json.RawMessage
			if err := json.Unmarshal(raw, &body); err != nil {
				return "", err
			}
			switch ref.Kind {
			case "project.cover":
				var img portableImage
				if err := json.Unmarshal(raw, &img); err != nil {
					return "", err
				}
				img.AssetPath = path.Join(prefix, img.AssetPath)
				res.Assets = []string{img.AssetPath}
				body["asset_path"], _ = json.Marshal(img.AssetPath)
			case "preset.rules":
				var key string
				_ = json.Unmarshal(body["actor_state_id"], &key)
				if key != "" {
					depID, err := addDep(LocalRef{Kind: "preset.actor_state", Scope: "global", ID: key})
					if err != nil {
						return "", err
					}
					body["actor_state_ref"], _ = json.Marshal(depID)
					delete(body, "actor_state_id")
				}
			case "preset.narrative":
				rewrite := func(raw json.RawMessage) (json.RawMessage, error) {
					if len(raw) == 0 {
						return raw, nil
					}
					var keys []string
					if err := json.Unmarshal(raw, &keys); err != nil {
						return nil, err
					}
					for i, k := range keys {
						if keys[i], err = addDep(LocalRef{Kind: "style.reference", Scope: "global", ID: filepath.Base(k)}); err != nil {
							return nil, err
						}
					}
					return json.Marshal(keys)
				}
				if body["style_refs"], err = rewrite(body["style_refs"]); err != nil {
					return "", err
				}
				if len(body["style_refs"]) == 0 {
					delete(body, "style_refs")
				}
				if len(body["style_rules"]) > 0 {
					var rules []map[string]json.RawMessage
					if err := json.Unmarshal(body["style_rules"], &rules); err != nil {
						return "", err
					}
					for _, rule := range rules {
						if rule["style_refs"], err = rewrite(rule["style_refs"]); err != nil {
							return "", err
						}
						if len(rule["style_refs"]) == 0 {
							delete(rule, "style_refs")
						}
					}
					body["style_rules"], _ = json.Marshal(rules)
				}
			}
			if content["resource.json"], err = json.MarshalIndent(body, "", "  "); err != nil {
				return "", err
			}
		} else if ref.Kind == "project.creator" {
			res.Path = path.Join(prefix, book.CreatorFileName)
		} else if ref.Kind == "style.reference" {
			res.Path = path.Join(prefix, "resource.md")
		} else if ref.Kind == "project.cover" {
			res.Path = path.Join(prefix, "resource.png")
		}
		if ref.Kind == "lore.collection" {
			for name, data := range content {
				if name != "resource.json" {
					files[name], res.Assets = data, append(res.Assets, name)
					delete(content, name)
				}
			}
			slices.Sort(res.Assets)
		}
		for name, raw := range content {
			files[path.Join(prefix, name)] = raw
		}
		manifest.Resources = append(manifest.Resources, res)
		return id, nil
	}
	for _, ref := range request.Resources {
		if _, err := add(ref); err != nil {
			return nil, err
		}
	}
	if err := validateResourcePaths(manifest.Resources); err != nil {
		return nil, err
	}
	if manifest.GameDefaults, err = s.exportGameDefaults(ctx, gameDefaults, seen); err != nil {
		return nil, err
	}
	if curState, err := s.platform.InstallState(); err != nil {
		return nil, err
	} else if curState != platformState {
		return nil, fmt.Errorf("extensions changed during export; preview again")
	}
	if files["denova-pack.json"], err = json.MarshalIndent(manifest, "", "  "); err != nil {
		return nil, err
	}
	result, err := archiveBytes(files)
	if err != nil {
		return nil, err
	}
	_, err = platform.ArchiveFiles(result)
	return result, err
}

func (s *Service) exportDefinitionPath(id string) (string, error) {
	if !resourceID.MatchString(id) || portablepath.ValidateComponent(id) != nil {
		return "", fmt.Errorf("invalid export definition ID")
	}
	return resolveTarget(s.root, s.registry, FileTarget{Path: "resource-exchange/exports/definitions/" + id + ".json"})
}

func (s *Service) ExportDefinitions(ctx context.Context) ([]ExportDefinition, error) {
	dir := filepath.Join(s.root, "resource-exchange", "exports", "definitions")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []ExportDefinition{}, nil
	}
	if err != nil {
		return nil, err
	}
	result := []ExportDefinition{}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		snap, err := revisionfile.Read(ctx, filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var item ExportDefinition
		if err := json.Unmarshal(snap.Content, &item); err != nil {
			return nil, err
		}
		item.Revision = snap.Revision
		result = append(result, item)
	}
	return result, nil
}

func (s *Service) SaveExportDefinition(ctx context.Context, def ExportDefinition) (ExportDefinition, error) {
	file, err := s.exportDefinitionPath(def.Package.ID)
	if err != nil {
		return ExportDefinition{}, err
	}
	if len(def.Resources) == 0 || len(def.Resources) > 256 {
		return ExportDefinition{}, fmt.Errorf("select between 1 and 256 resources")
	}
	for _, ref := range def.Resources {
		if err := validateLocalRef(ref); err != nil {
			return ExportDefinition{}, fmt.Errorf("invalid resource selection")
		}
	}
	expected := firstNonEmpty(def.Revision, revisionfile.MissingRevision)
	def.Revision = ""
	snap, err := writeJSONFile(ctx, file, expected, def)
	def.Revision = snap.Revision
	return def, err
}

func (s *Service) DeleteExportDefinition(ctx context.Context, id, revision string) error {
	file, err := s.exportDefinitionPath(id)
	if err != nil {
		return err
	}
	if revision == "" {
		return fmt.Errorf("definition revision required")
	}
	return revisionfile.WithFiles(ctx, []string{file}, func(files *revisionfile.LockedFiles) error {
		cur, err := files.Snapshot(file)
		if err != nil {
			return err
		}
		if cur.Revision != revision {
			return &revisionfile.ConflictError{Path: file, Expected: revision, Actual: cur.Revision}
		}
		return files.Replace(file, nil, false)
	})
}

func (s *Service) PrepareExport(ctx context.Context, request ExportRequest) (ExportPlan, error) {
	raw, err := s.Export(ctx, request)
	if err != nil {
		return ExportPlan{}, err
	}
	files, err := platform.ArchiveFiles(raw)
	if err != nil {
		return ExportPlan{}, err
	}
	plan := ExportPlan{ID: uuid.NewString(), Package: request.Package, Resources: []Resource{}, Files: len(files), Bytes: len(raw), ExpiresAt: time.Now().UTC().Add(time.Hour)}
	if mRaw, ok := files["denova-pack.json"]; ok {
		var m Manifest
		if err := json.Unmarshal(mRaw, &m); err != nil {
			return ExportPlan{}, err
		}
		plan.Package, plan.Resources = m.Package, m.Resources
	}
	base := filepath.Join(s.root, "resource-exchange", "exports", "previews")
	if _, err := pruneExpiredUUIDDirs(base, time.Hour); err != nil {
		return ExportPlan{}, err
	}
	meta, err := json.Marshal(plan)
	if err != nil {
		return ExportPlan{}, err
	}
	return plan, writeFiles(filepath.Join(base, plan.ID), map[string][]byte{"package.zip": raw, "preview.json": meta})
}

func (s *Service) ReadExport(ctx context.Context, id string) ([]byte, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.root, "resource-exchange", "exports", "previews", id)
	meta, err := revisionfile.Read(ctx, filepath.Join(dir, "preview.json"))
	if err != nil {
		return nil, err
	}
	var plan ExportPlan
	if err := json.Unmarshal(meta.Content, &plan); err != nil {
		return nil, err
	}
	if time.Now().After(plan.ExpiresAt) {
		return nil, fmt.Errorf("export preview expired")
	}
	snap, err := revisionfile.Read(ctx, filepath.Join(dir, "package.zip"))
	return slices.Clone(snap.Content), err
}
