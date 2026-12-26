package lore

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"denova/internal/assetstore"
	"denova/internal/portablepath"
	"denova/internal/publicnet"
	"github.com/google/uuid"
	_ "golang.org/x/image/webp"
)

const MaxMaterialUploadBytes = 64 * 1024 * 1024

var (
	ErrMaterialInvalid     = errors.New("material must contain a valid PNG, JPEG, WebP, GIF, MP3 or PCM WAV file")
	ErrMaterialTooLarge    = errors.New("material exceeds 64 MiB")
	ErrMaterialURL         = errors.New("material URL must be an absolute HTTPS URL without credentials")
	ErrMaterialDownload    = errors.New("could not download remote material")
	ErrMaterialRemoteImage = errors.New("remote material must contain a valid PNG, JPEG, WebP or GIF image")
)

type Materials struct {
	Entries      []MaterialEntry `json:"entries"`
	CoverAssetID string          `json:"cover_asset_id,omitempty"`
}

type MaterialEntry struct {
	AssetID     string `json:"asset_id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type CoverPolicy string

const (
	CoverPreserve  CoverPolicy = ""
	CoverIfMissing CoverPolicy = "if_missing"
)

type materialAttachment struct {
	replaceID string
	cover     CoverPolicy
}

type AssetSource struct {
	Kind     string `json:"kind"`
	MetaPath string `json:"meta_path,omitempty"`
	URL      string `json:"url,omitempty"`
}

type Asset struct {
	ID           string      `json:"id"`
	Path         string      `json:"path,omitempty"`
	URL          string      `json:"url,omitempty"`
	OriginalName string      `json:"original_name"`
	MIMEType     string      `json:"mime_type"`
	SizeBytes    int         `json:"size_bytes"`
	CreatedAt    string      `json:"created_at,omitempty"`
	Source       AssetSource `json:"source"`
}

type Material struct {
	Asset
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type MaterialMutation struct {
	Op          string `json:"op"`
	AssetID     string `json:"asset_id,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
	SaveLocally bool   `json:"save_locally,omitempty"`
}

type MaterialFile struct {
	Filename       string
	Data           []byte
	Source         AssetSource
	Entry          MaterialEntry
	ReplaceAssetID string
	Cover          CoverPolicy
}

func assetFromImage(img *Image) Asset {
	mime := img.MIMEType
	if mime == "" {
		mime = "image/png"
		if ext := strings.ToLower(path.Ext(img.ImagePath)); ext == ".jpg" || ext == ".jpeg" {
			mime = "image/jpeg"
		}
	}
	kind, id := "generated", ""
	if img.Provider == "user_upload" {
		kind = "upload"
	}
	if strings.HasPrefix(img.ImagePath, "assets/lore/media/asset_") {
		id = path.Base(path.Dir(img.ImagePath))
	}
	return Asset{ID: id, Path: img.ImagePath, OriginalName: path.Base(img.ImagePath), MIMEType: mime, SizeBytes: img.SizeBytes, CreatedAt: img.CreatedAt, Source: AssetSource{Kind: kind, MetaPath: img.MetaPath}}
}

func legacyMaterial(item Item) Material {
	a := assetFromImage(item.Image)
	a.ID = "legacy:" + item.ID + ":" + a.Path
	return Material{Asset: a, Name: a.OriginalName, Description: item.Image.AltText}
}

func assetIndex(assets []Asset) map[string]Asset {
	byID := make(map[string]Asset, len(assets))
	for _, a := range assets {
		byID[a.ID] = a
	}
	return byID
}

func resolveItem(item Item, assets []Asset) Item {
	if item.Materials == nil {
		return resolveItemWithIndex(item, nil)
	}
	return resolveItemWithIndex(item, assetIndex(assets))
}

func resolveItemWithIndex(item Item, byID map[string]Asset) Item {
	item.ResolvedMaterials = []Material{}
	if item.Materials == nil {
		if item.Image != nil {
			item.ResolvedMaterials = append(item.ResolvedMaterials, legacyMaterial(item))
		}
		return item
	}
	item.Image = nil
	for _, entry := range item.Materials.Entries {
		a := byID[entry.AssetID]
		name := firstNonEmpty(entry.Name, a.OriginalName)
		item.ResolvedMaterials = append(item.ResolvedMaterials, Material{Asset: a, Name: name, Description: entry.Description})
		if entry.AssetID == item.Materials.CoverAssetID {
			item.Image = &Image{ImagePath: a.Path, ImageURL: a.URL, MetaPath: a.Source.MetaPath, AltText: firstNonEmpty(entry.Description, name), MIMEType: a.MIMEType, SizeBytes: a.SizeBytes, CreatedAt: a.CreatedAt}
		}
	}
	return item
}

func validateMaterials(c Collection) error {
	byID, paths, urls := make(map[string]Asset, len(c.Assets)), map[string]bool{}, map[string]bool{}
	for _, a := range c.Assets {
		if a.ID == "" || strings.HasPrefix(a.ID, "legacy:") || byID[a.ID].ID != "" {
			return fmt.Errorf("invalid or duplicate lore asset ID: %q", a.ID)
		}
		if (a.Path == "") == (a.URL == "") {
			return fmt.Errorf("lore asset must have exactly one location")
		}
		if a.URL != "" {
			if urls[a.URL] {
				return fmt.Errorf("duplicate lore asset URL")
			}
			urls[a.URL] = true
			if _, err := parseMaterialURL(a.URL); err != nil {
				return err
			}
			if !strings.HasPrefix(a.MIMEType, "image/") || a.Source.MetaPath != "" {
				return fmt.Errorf("remote lore material must be an image without local metadata")
			}
		} else {
			if err := portablepath.Validate(a.Path); err != nil {
				return err
			}
			fold := portablepath.FoldKey(a.Path)
			if !strings.HasPrefix(a.Path, "assets/") || paths[fold] {
				return fmt.Errorf("invalid or duplicate lore asset path: %s", a.Path)
			}
			paths[fold] = true
		}
		if a.Source.URL != "" {
			if _, err := parseMaterialURL(a.Source.URL); err != nil {
				return err
			}
		}
		if a.Source.MetaPath != "" {
			if err := portablepath.Validate(a.Source.MetaPath); err != nil || !strings.HasPrefix(a.Source.MetaPath, "assets/") {
				return fmt.Errorf("invalid asset source path")
			}
		}
		if (!strings.HasPrefix(a.MIMEType, "image/") && !strings.HasPrefix(a.MIMEType, "audio/")) || a.SizeBytes < 0 {
			return fmt.Errorf("unsupported lore media type or size: %s", a.MIMEType)
		}
		byID[a.ID] = a
	}
	for _, it := range c.Items {
		if it.Materials == nil {
			continue
		}
		if it.Materials.Entries == nil {
			return fmt.Errorf("lore %s materials.entries must be an array", it.ID)
		}
		seen := map[string]bool{}
		for _, e := range it.Materials.Entries {
			if byID[e.AssetID].ID == "" || seen[e.AssetID] {
				return fmt.Errorf("lore %s has a missing or duplicate asset: %s", it.ID, e.AssetID)
			}
			seen[e.AssetID] = true
		}
		if cover := it.Materials.CoverAssetID; cover != "" && (!seen[cover] || !strings.HasPrefix(byID[cover].MIMEType, "image/")) {
			return fmt.Errorf("lore %s cover must reference a linked image", it.ID)
		}
	}
	return nil
}

func registerAsset(c *Collection, a Asset) Asset {
	for _, ex := range c.Assets {
		if (a.Path != "" && ex.Path == a.Path) || (a.URL != "" && ex.URL == a.URL) {
			return ex
		}
	}
	if a.ID == "" || strings.HasPrefix(a.ID, "legacy:") {
		a.ID = "asset_" + uuid.NewString()
	}
	c.Assets = append(c.Assets, a)
	return a
}

func promoteMaterials(c *Collection, item *Item) (oldID, newID string) {
	if item.Materials != nil {
		return "", ""
	}
	item.Materials = &Materials{Entries: []MaterialEntry{}}
	if item.Image == nil {
		return "", ""
	}
	legacy := legacyMaterial(*item)
	a := registerAsset(c, legacy.Asset)
	item.Materials.Entries = append(item.Materials.Entries, MaterialEntry{AssetID: a.ID, Name: legacy.Name, Description: legacy.Description})
	item.Materials.CoverAssetID = a.ID
	return legacy.ID, a.ID
}

func (s *Store) mutateMaterials(id string, change func(*Collection, *Item) error) (Item, error) {
	var updated Item
	c, err := s.mutate(func(col *Collection) error {
		idx := loreItemIndex(col.Items, id)
		if idx < 0 {
			return fmt.Errorf("lore item not found: %s", id)
		}
		it := &col.Items[idx]
		if err := change(col, it); err != nil {
			return err
		}
		it.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		updated = *it
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return resolveItem(updated, c.Assets), nil
}

func (s *Store) AttachAsset(id string, asset Asset, entry MaterialEntry) (Item, error) {
	return s.attachAsset(id, asset, entry, materialAttachment{})
}

func (s *Store) attachAsset(id string, asset Asset, entry MaterialEntry, options materialAttachment) (Item, error) {
	return s.mutateMaterials(id, func(c *Collection, item *Item) error {
		promoteMaterials(c, item)
		if replaceID := options.replaceID; replaceID != "" {
			idx := slices.IndexFunc(item.Materials.Entries, func(e MaterialEntry) bool { return e.AssetID == replaceID })
			if idx < 0 {
				return fmt.Errorf("material no longer linked: %s", replaceID)
			}
			asset = registerAsset(c, asset)
			for i, e := range item.Materials.Entries {
				if i != idx && e.AssetID == asset.ID {
					return fmt.Errorf("replacement material already linked")
				}
			}
			item.Materials.Entries[idx].AssetID = asset.ID
			if item.Materials.CoverAssetID == replaceID {
				item.Materials.CoverAssetID = asset.ID
			}
			return nil
		}
		asset = registerAsset(c, asset)
		if slices.ContainsFunc(item.Materials.Entries, func(e MaterialEntry) bool { return e.AssetID == asset.ID }) {
			return nil
		}
		entry.AssetID = asset.ID
		item.Materials.Entries = append(item.Materials.Entries, entry)
		if options.cover == CoverIfMissing && item.Materials.CoverAssetID == "" {
			item.Materials.CoverAssetID = asset.ID
		}
		return nil
	})
}

func (s *Store) AppendImage(id string, image *Image) (Item, error) {
	return s.AppendImageWithCover(id, image, CoverPreserve)
}

func (s *Store) AppendImageWithCover(id string, image *Image, cover CoverPolicy) (Item, error) {
	if image == nil {
		return Item{}, fmt.Errorf("image is required")
	}
	if cover != CoverPreserve && cover != CoverIfMissing {
		return Item{}, fmt.Errorf("unknown lore cover policy: %s", cover)
	}
	return s.attachAsset(id, assetFromImage(image), MaterialEntry{Name: image.AltText}, materialAttachment{cover: cover})
}

func (s *Store) MutateMaterial(id string, m MaterialMutation) (Item, error) {
	return s.mutateMaterials(id, func(c *Collection, item *Item) error {
		var source *Asset
		if m.Op == "link" {
			if idx := slices.IndexFunc(c.Assets, func(a Asset) bool { return a.ID == m.AssetID }); idx >= 0 {
				cp := c.Assets[idx]
				source = &cp
			} else {
				for _, other := range c.Items {
					if other.Materials == nil && other.Image != nil {
						if v := legacyMaterial(other); v.ID == m.AssetID {
							source = &v.Asset
							break
						}
					}
				}
			}
			if source == nil {
				return fmt.Errorf("asset not found: %s", m.AssetID)
			}
		}
		if oldID, newID := promoteMaterials(c, item); oldID != "" && m.AssetID == oldID {
			m.AssetID = newID
		}
		entries := item.Materials.Entries
		idx := slices.IndexFunc(entries, func(e MaterialEntry) bool { return e.AssetID == m.AssetID })
		switch m.Op {
		case "link":
			a := registerAsset(c, *source)
			if !slices.ContainsFunc(entries, func(e MaterialEntry) bool { return e.AssetID == a.ID }) {
				item.Materials.Entries = append(entries, MaterialEntry{AssetID: a.ID, Name: strings.TrimSpace(m.Name), Description: strings.TrimSpace(m.Description)})
			}
		case "update":
			if idx < 0 {
				return fmt.Errorf("material not linked: %s", m.AssetID)
			}
			entries[idx].Name, entries[idx].Description = strings.TrimSpace(m.Name), strings.TrimSpace(m.Description)
		case "remove":
			if idx < 0 {
				return fmt.Errorf("material not linked: %s", m.AssetID)
			}
			item.Materials.Entries = slices.Delete(entries, idx, idx+1)
			if item.Materials.CoverAssetID == m.AssetID {
				item.Materials.CoverAssetID = ""
			}
		case "cover", "cover_if_missing":
			if m.AssetID != "" && idx < 0 {
				return fmt.Errorf("cover is not linked: %s", m.AssetID)
			}
			if m.Op == "cover" || item.Materials.CoverAssetID == "" {
				item.Materials.CoverAssetID = m.AssetID
			}
		default:
			return fmt.Errorf("unknown material operation: %s", m.Op)
		}
		return nil
	})
}

func (s *Store) Assets() ([]Asset, error) {
	c, err := s.loadOrCreate()
	if err != nil {
		return nil, err
	}
	out, seen := slices.Clone(c.Assets), make(map[string]bool, len(c.Assets))
	for _, a := range out {
		seen[a.Path] = true
	}
	for _, it := range c.Items {
		if it.Materials == nil && it.Image != nil {
			if a := legacyMaterial(it).Asset; !seen[a.Path] {
				out, seen[a.Path] = append(out, a), true
			}
		}
	}
	return out, nil
}

func MaterialFilePaths(data []byte) ([]string, error) {
	c, err := DecodeCollection(data)
	if err != nil {
		return nil, err
	}
	var paths []string
	seen := map[string]bool{}
	add := func(a Asset) {
		for _, p := range []string{a.Path, a.Source.MetaPath} {
			if p != "" && !seen[p] {
				paths, seen[p] = append(paths, p), true
			}
		}
	}
	for _, a := range c.Assets {
		add(a)
	}
	for _, it := range c.Items {
		if it.Materials == nil && it.Image != nil {
			add(assetFromImage(it.Image))
		}
	}
	return paths, nil
}

func (s *Store) UploadMaterial(ctx context.Context, id, filename string, data []byte) (Item, error) {
	return s.SaveMaterial(ctx, id, MaterialFile{Filename: filename, Data: data, Source: AssetSource{Kind: "upload"}})
}

func (s *Store) SaveMaterial(ctx context.Context, id string, file MaterialFile) (Item, error) {
	if file.Cover != CoverPreserve && file.Cover != CoverIfMissing {
		return Item{}, errors.New("unknown lore cover policy")
	}
	if len(file.Data) > MaxMaterialUploadBytes {
		return Item{}, ErrMaterialTooLarge
	}
	mime, ext, err := MaterialFormat(file.Data)
	if err != nil {
		return Item{}, err
	}
	if file.Cover == CoverIfMissing && !strings.HasPrefix(mime, "image/") {
		return Item{}, errors.New("cover material must be an image")
	}
	if _, err := s.ReadAny(id); err != nil {
		return Item{}, err
	}
	a := Asset{
		ID: "asset_" + uuid.NewString(), Path: assetstore.NewPath(assetstore.Lore, ext),
		OriginalName: path.Base(strings.ReplaceAll(file.Filename, `\`, "/")), MIMEType: mime,
		SizeBytes: len(file.Data), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Source: file.Source,
	}
	if err := assetstore.Save(ctx, s.workspace, assetstore.File{Path: a.Path, Data: file.Data}); err != nil {
		return Item{}, err
	}
	committed := false
	defer func() {
		if !committed {
			if err := s.DiscardUnlinkedMaterial(context.Background(), a.Path); err != nil {
				slog.WarnContext(ctx, "[lore-material] retain file after uncertain association", "path", a.Path, "error", err)
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return Item{}, err
	}
	item, err := s.attachAsset(id, a, file.Entry, materialAttachment{replaceID: file.ReplaceAssetID, cover: file.Cover})
	if err != nil {
		return Item{}, err
	}
	committed = true
	slog.InfoContext(ctx, "[lore-material] saved", "item_id", id, "asset_id", a.ID, "path", a.Path, "source", file.Source.Kind)
	return item, nil
}

func (s *Store) DiscardUnlinkedMaterial(ctx context.Context, name string) error {
	assets, err := s.Assets()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(assets, func(a Asset) bool { return a.Path == name }) {
		return nil
	}
	return assetstore.Discard(ctx, s.workspace, name)
}

func MaterialFormat(data []byte) (mime, ext string, err error) {
	if len(data) == 0 {
		return "", "", ErrMaterialInvalid
	}
	if _, format, e := image.DecodeConfig(bytes.NewReader(data)); e == nil && slices.Contains([]string{"png", "jpeg", "webp", "gif"}, format) {
		return "image/" + format, format, nil
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		end := int64(binary.LittleEndian.Uint32(data[4:8])) + 8
		if end > int64(len(data)) {
			return "", "", ErrMaterialInvalid
		}
		formatOK, audioOK := false, false
		for off := int64(12); off+8 <= end; {
			n, start := int64(binary.LittleEndian.Uint32(data[off+4:off+8])), off+8
			if start+n > end {
				return "", "", ErrMaterialInvalid
			}
			switch string(data[off : off+4]) {
			case "fmt ":
				if n >= 16 {
					f := binary.LittleEndian.Uint16(data[start : start+2])
					formatOK = (f == 1 || f == 3) && binary.LittleEndian.Uint16(data[start+2:start+4]) > 0 && binary.LittleEndian.Uint32(data[start+4:start+8]) > 0
				}
			case "data":
				audioOK = n > 0
			}
			off = start + n + n%2
		}
		if formatOK && audioOK {
			return "audio/wav", "wav", nil
		}
	}
	offset := 0
	if len(data) >= 10 && string(data[:3]) == "ID3" {
		for _, b := range data[6:10] {
			if b&0x80 != 0 {
				return "", "", ErrMaterialInvalid
			}
			offset = (offset << 7) | int(b)
		}
		offset += 10
		if data[5]&0x10 != 0 {
			offset += 10
		}
	}
	if offset+4 <= len(data) {
		h := binary.BigEndian.Uint32(data[offset : offset+4])
		version, bitrate, rate := (h>>19)&3, (h>>12)&15, (h>>10)&3
		if h&0xffe00000 == 0xffe00000 && version != 1 && (h>>17)&3 == 1 && bitrate > 0 && bitrate < 15 && rate < 3 {
			sampleRate, factor := [3]int{44100, 48000, 32000}[rate], 144
			bps := [15]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}
			if version != 3 {
				sampleRate, factor = sampleRate/2, 72
				bps = [15]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}
				if version == 0 {
					sampleRate /= 2
				}
			}
			if size := factor*bps[bitrate]*1000/sampleRate + int((h>>9)&1); size >= 4 && offset+size <= len(data) {
				return "audio/mpeg", "mp3", nil
			}
		}
	}
	return "", "", ErrMaterialInvalid
}

func parseMaterialURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 8192 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || strings.ContainsAny(raw, "\r\n\\") {
		return nil, ErrMaterialURL
	}
	return u, nil
}

func (s *Store) RemoteMaterial(ctx context.Context, id string, m MaterialMutation) (Item, error) {
	item, err := s.ReadAny(id)
	if err != nil {
		return Item{}, err
	}
	if m.Op == "localize" {
		m.URL, m.SaveLocally = "", true
		for _, mat := range item.ResolvedMaterials {
			if mat.ID == m.AssetID {
				m.URL = mat.URL
				break
			}
		}
		if m.URL == "" {
			return Item{}, fmt.Errorf("remote material no longer linked: %s", m.AssetID)
		}
	} else if m.Op != "remote" {
		return Item{}, fmt.Errorf("unknown remote material operation: %s", m.Op)
	}
	raw := strings.TrimSpace(m.URL)
	u, err := parseMaterialURL(raw)
	if err != nil {
		return Item{}, err
	}
	filename := path.Base(u.Path)
	if filename == "." || filename == "/" || filename == "" {
		filename = u.Hostname()
	}
	entry, source := MaterialEntry{Name: strings.TrimSpace(m.Name), Description: strings.TrimSpace(m.Description)}, AssetSource{Kind: "web", URL: raw}
	if m.SaveLocally {
		data, err := downloadMaterial(ctx, materialHTTPClient(), raw)
		if err != nil {
			return Item{}, err
		}
		return s.SaveMaterial(ctx, id, MaterialFile{Filename: filename, Data: data, Source: source, Entry: entry, ReplaceAssetID: m.AssetID})
	}
	if err := ctx.Err(); err != nil {
		return Item{}, err
	}
	asset := Asset{URL: raw, OriginalName: filename, MIMEType: "image/*", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Source: source}
	updated, err := s.attachAsset(id, asset, entry, materialAttachment{replaceID: m.AssetID})
	if err == nil {
		slog.InfoContext(ctx, "[lore-material] linked remote image", "item_id", id, "host", u.Hostname())
	}
	return updated, err
}

func materialHTTPClient() *http.Client {
	client := publicnet.NewHTTPClient()
	client.Timeout = 45 * time.Second
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("material redirect limit exceeded")
		}
		_, err := parseMaterialURL(req.URL.String())
		return err
	}
	return client
}

func downloadMaterial(ctx context.Context, client *http.Client, raw string) ([]byte, error) {
	defer client.CloseIdleConnections()
	if _, err := parseMaterialURL(raw); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, ErrMaterialURL
	}
	req.Header.Set("Accept", "image/png, image/jpeg, image/webp, image/gif")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMaterialDownload, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrMaterialDownload, resp.StatusCode)
	}
	if resp.ContentLength > MaxMaterialUploadBytes {
		return nil, ErrMaterialTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxMaterialUploadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMaterialDownload, err)
	}
	if len(data) > MaxMaterialUploadBytes {
		return nil, ErrMaterialTooLarge
	}
	if mime, _, err := MaterialFormat(data); err != nil || !strings.HasPrefix(mime, "image/") {
		return nil, ErrMaterialRemoteImage
	}
	return data, nil
}
