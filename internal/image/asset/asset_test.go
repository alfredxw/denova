package asset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	"denova/internal/assetstore"
	"denova/internal/book"
	"denova/internal/book/lore"
	imagegen "denova/internal/image/generation"
)

type fakeGenerator struct {
	request imagegen.GenerateRequest
	result  imagegen.Result
	cancel  context.CancelFunc
}

func (g *fakeGenerator) Generate(_ context.Context, _ *config.Config, req imagegen.GenerateRequest) (imagegen.Result, error) {
	g.request = req
	if g.cancel != nil {
		g.cancel()
	}
	return g.result, nil
}

func encodeTestImage(t *testing.T, asJPEG bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	var err error
	if asJPEG {
		err = jpeg.Encode(&buf, img, nil)
	} else {
		err = png.Encode(&buf, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCoverGenerationConversionBackupAndUpload(t *testing.T) {
	ws := t.TempDir()
	bookSvc := book.NewService(ws)
	_ = bookSvc.WriteBinaryFile(CoverPath, []byte("old-cover"))
	gen := &fakeGenerator{result: imagegen.Result{
		ProfileID: "cover-profile", Provider: "openai", Model: "gpt-image-1", Size: "1728x2304", OutputFormat: "png",
		Images: []imagegen.Image{{Data: []byte("new-cover"), MIMEType: "image/png", Extension: "png", RevisedPrompt: "revised"}},
	}}
	svc := newServiceWithGenerator(gen)
	svc.now = func() time.Time { return time.Date(2026, 6, 28, 12, 0, 0, 0, time.UTC) }

	res, err := svc.GenerateCover(context.Background(), &config.Config{}, bookSvc, CoverGenerateRequest{
		Provenance: ProvenanceDirectory, Title: "星河边境", Description: "舰队与边城。", Instruction: "冷色调", ImagePresetID: "realistic", ImagePresetPrompt: "真实光影",
	})
	if err != nil || res.CoverPath != CoverPath || res.MetaPath != "assets/covers/meta.json" || filepath.ToSlash(filepath.Dir(res.BackupPath)) != "assets/covers" {
		t.Fatalf("unexpected cover result: %#v err=%v", res, err)
	}
	if gen.request.Size != "1728x2304" || !strings.Contains(gen.request.Prompt, "星河边境") || buildCoverPrompt(CoverGenerateRequest{Prompt: "custom", Title: "ignored"}) != "custom" {
		t.Fatalf("unexpected cover prompt: %#v", gen.request)
	}
	if raw, _ := os.ReadFile(filepath.Join(ws, filepath.FromSlash(res.BackupPath))); string(raw) != "old-cover" {
		t.Fatalf("backup mismatch: %q", raw)
	}
	metaRaw, _ := os.ReadFile(filepath.Join(ws, filepath.FromSlash(res.MetaPath)))
	meta, err := assetstore.DecodeMetadata(metaRaw)
	var detail generationMeta
	if err != nil || json.Unmarshal(meta.Files[filepath.Base(res.SourcePath)], &detail) != nil || detail.ImagePresetID != "realistic" {
		t.Fatalf("unexpected metadata: %+v err=%v", meta, err)
	}

	// Corrupt provenance metadata prevents overwriting cover; JPEG source converts to canonical PNG; upload skips meta.json.
	corruptWS := t.TempDir()
	corruptBook := book.NewService(corruptWS)
	_ = corruptBook.WriteBinaryFile(CoverPath, []byte("keep"))
	_ = corruptBook.WriteFile("assets/covers/meta.json", "bad")
	if _, err := svc.GenerateCover(context.Background(), &config.Config{}, corruptBook, CoverGenerateRequest{Title: "C", Provenance: ProvenanceDirectory}); err == nil {
		t.Fatal("expected invalid provenance to abort cover write")
	}
	if raw, _ := os.ReadFile(filepath.Join(corruptWS, filepath.FromSlash(CoverPath))); string(raw) != "keep" {
		t.Fatalf("existing cover overwritten: %q", raw)
	}

	jpgWS := t.TempDir()
	jpgGen := &fakeGenerator{result: imagegen.Result{OutputFormat: "jpeg", Images: []imagegen.Image{{Data: encodeTestImage(t, true), MIMEType: "image/jpeg", Extension: "jpeg"}}}}
	if jpgRes, err := newServiceWithGenerator(jpgGen).GenerateCover(context.Background(), &config.Config{}, book.NewService(jpgWS), CoverGenerateRequest{Title: "J"}); err != nil || !strings.HasSuffix(jpgRes.SourcePath, ".jpeg") || jpgRes.BackupPath != "" {
		t.Fatalf("jpeg cover failed: %#v err=%v", jpgRes, err)
	}
	if f, err := os.Open(filepath.Join(jpgWS, filepath.FromSlash(CoverPath))); err != nil {
		t.Fatal(err)
	} else {
		_, decErr := png.Decode(f)
		_ = f.Close()
		if decErr != nil {
			t.Fatalf("display cover not valid PNG: %v", decErr)
		}
	}

	upWS := t.TempDir()
	upBook := book.NewService(upWS)
	_ = upBook.WriteBinaryFile(CoverPath, []byte("old"))
	if upRes, err := newServiceWithGenerator(nil).UploadCover(upBook, CoverUploadRequest{Filename: "c.png", Data: encodeTestImage(t, false)}); err != nil || upRes.MetaPath != "" || upRes.BackupPath == "" {
		t.Fatalf("upload failed: %#v err=%v", upRes, err)
	}
	if _, err := os.Stat(filepath.Join(upWS, "assets/covers/meta.json")); !os.IsNotExist(err) {
		t.Fatal("upload must not create meta.json")
	}
}

func TestLoreIllustrationAndInteractiveAssets(t *testing.T) {
	ws := t.TempDir()
	gen := &fakeGenerator{result: imagegen.Result{
		ProfileID: "default", Provider: "openai", Model: "gpt-image-1", Size: "2048x2048", OutputFormat: "png",
		Images: []imagegen.Image{{Data: []byte("img"), Extension: "png", MIMEType: "image/png", RevisedPrompt: "revised"}},
	}}
	svc := newServiceWithGenerator(gen)
	bookSvc := book.NewService(ws)

	// Lore generation, directory metadata preservation, bounded prompt, and cancellation guard.
	lRes, err := svc.GenerateLore(context.Background(), &config.Config{}, bookSvc, LoreGenerateRequest{
		Provenance: ProvenanceDirectory, Item: lore.Item{ID: "hero", Type: "character", Name: "林川", Tags: []string{"主角"}, BriefDescription: "谨慎", Content: "内容"},
		Instruction: "夜色", ImagePresetID: "game-cg", ImagePresetPrompt: "电影感",
	})
	if err != nil || lRes.Schema != loreResultSchema || lRes.MetaPath != "assets/lore/meta.json" {
		t.Fatalf("lore generation failed: %#v err=%v", lRes, err)
	}
	if _, err := svc.GenerateLore(context.Background(), &config.Config{}, bookSvc, LoreGenerateRequest{Provenance: ProvenanceDirectory, Item: lore.Item{ID: "other", Name: "Other"}, Prompt: "second"}); err != nil {
		t.Fatal(err)
	}
	metaRaw, _ := os.ReadFile(filepath.Join(ws, filepath.FromSlash(lRes.MetaPath)))
	if meta, err := assetstore.DecodeMetadata(metaRaw); err != nil || len(meta.Files) != 2 || strings.Contains(string(metaRaw), `"item_id"`) {
		t.Fatalf("lore metadata corrupted: %+v err=%v", meta, err)
	}
	if bounded := buildLorePrompt(LoreGenerateRequest{Item: lore.Item{ID: "r", Type: "world", Name: "规则", Content: strings.Repeat("正文", 5000)}}); len([]rune(bounded)) > maxPresetChars+maxBriefChars+maxContentChars+maxInstructionChars+600 {
		t.Fatalf("lore prompt unbounded: %d", len([]rune(bounded)))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancelWS := t.TempDir()
	if _, err := newServiceWithGenerator(&fakeGenerator{cancel: cancel, result: gen.result}).GenerateLore(ctx, &config.Config{}, book.NewService(cancelWS), LoreGenerateRequest{Item: lore.Item{ID: "h", Name: "H"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(cancelWS, "assets")); !os.IsNotExist(err) {
		t.Fatal("canceled generation wrote files")
	}

	// Chapter illustration uses assets/writing with journal provenance (no meta.json).
	_ = bookSvc.Create("chapters/ch01.md", "file", "# 第一章")
	illRes, err := svc.GenerateIllustration(context.Background(), &config.Config{Workspace: ws}, bookSvc, IllustrationGenerateRequest{ChapterPath: "chapters/ch01.md", Prompt: "rain", AltText: "雨夜"})
	if err != nil || filepath.ToSlash(filepath.Dir(illRes.ImagePath)) != "assets/writing" || illRes.MetaPath != "" || illRes.Markdown != "![雨夜]("+illRes.ImagePath+")" {
		t.Fatalf("illustration failed: %#v err=%v", illRes, err)
	}

	// Interactive game image isolates by story ID and rejects traversal.
	intRes, err := svc.GenerateInteractive(context.Background(), &config.Config{}, bookSvc, InteractiveGenerateRequest{StoryID: "story-one", BranchID: "main", TurnID: "turn-1", Prompt: "scene"})
	if err != nil || filepath.ToSlash(filepath.Dir(intRes.ImagePath)) != "assets/game/story-one" || intRes.MetaPath != "" {
		t.Fatalf("interactive image failed: %#v err=%v", intRes, err)
	}
	if _, err := svc.GenerateInteractive(context.Background(), &config.Config{}, bookSvc, InteractiveGenerateRequest{StoryID: "../writing", BranchID: "main", TurnID: "turn-1", Prompt: "escape"}); err == nil {
		t.Fatal("expected traversal rejection")
	}
}
