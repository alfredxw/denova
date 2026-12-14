package lore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func materialImage(t *testing.T, format string) []byte {
	t.Helper()
	var buf bytes.Buffer
	pic := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	case "jpeg":
		err = jpeg.Encode(&buf, pic, nil)
	case "gif":
		p2 := image.NewPaletted(pic.Rect, pic.Palette)
		p2.SetColorIndex(0, 0, 1)
		err = gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{pic, p2}, Delay: []int{10, 10}})
	case "webp":
		var raw []byte
		raw, err = base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=")
		buf.Write(raw)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func materialWAV() []byte {
	d := make([]byte, 60)
	copy(d, "RIFF")
	binary.LittleEndian.PutUint32(d[4:], 52)
	copy(d[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(d[16:], 16)
	binary.LittleEndian.PutUint16(d[20:], 1)
	binary.LittleEndian.PutUint16(d[22:], 1)
	binary.LittleEndian.PutUint32(d[24:], 8000)
	binary.LittleEndian.PutUint32(d[28:], 16000)
	binary.LittleEndian.PutUint16(d[32:], 2)
	binary.LittleEndian.PutUint16(d[34:], 16)
	copy(d[36:], "data")
	binary.LittleEndian.PutUint32(d[40:], 16)
	return d
}

func TestMaterialsLifecycleSharingCoverAndUploads(t *testing.T) {
	// 1. Legacy image stays read-only until mutated, then promotes cleanly.
	s := NewStore(t.TempDir())
	item, _ := s.Create(ItemInput{ID: "hero", Name: "Hero", Type: "character", Image: &Image{ImagePath: "assets/lore/images/hero/old.png", MIMEType: "image/png"}})
	before, _ := os.ReadFile(s.itemsPath())
	got, err := s.ReadAny(item.ID)
	if err != nil || got.Materials != nil || len(got.ResolvedMaterials) != 1 || got.Image == nil {
		t.Fatalf("legacy read: %+v err=%v", got, err)
	}
	if after, _ := os.ReadFile(s.itemsPath()); !bytes.Equal(before, after) {
		t.Fatal("read mutated disk")
	}
	got, _ = s.MutateMaterial(item.ID, MaterialMutation{Op: "remove", AssetID: got.ResolvedMaterials[0].ID})
	if got.Image != nil || len(got.ResolvedMaterials) != 0 {
		t.Fatalf("remove legacy: %+v", got)
	}

	// 2. Shared asset across items, CoverIfMissing, text update preservation, and image uploads (4 formats + WAV + invalid + canceled).
	s2 := NewStore(t.TempDir())
	a, _ := s2.Create(ItemInput{ID: "a", Name: "A", Content: "Keep"})
	_, _ = s2.Create(ItemInput{ID: "b", Name: "B"})
	for _, fmtName := range []string{"png", "jpeg", "webp", "gif"} {
		data := materialImage(t, fmtName)
		up, err := s2.UploadMaterial(t.Context(), "a", "../ref.jpg", data)
		if err != nil {
			t.Fatal(err)
		}
		mat := up.ResolvedMaterials[len(up.ResolvedMaterials)-1]
		if mat.MIMEType != "image/"+fmtName || filepath.Ext(mat.Path) != "."+fmtName || mat.OriginalName != "ref.jpg" || up.Image != nil {
			t.Fatalf("upload(%s): %+v", fmtName, mat)
		}
		if disk, _ := os.ReadFile(filepath.Join(s2.workspace, filepath.FromSlash(mat.Path))); !bytes.Equal(disk, data) {
			t.Fatalf("stored bytes mismatch for %s", fmtName)
		}
	}
	upWav, err := s2.UploadMaterial(t.Context(), "a", "sound.wav", materialWAV())
	if err != nil {
		t.Fatal(err)
	}
	wavID := upWav.ResolvedMaterials[len(upWav.ResolvedMaterials)-1].ID
	if _, err := s2.MutateMaterial("a", MaterialMutation{Op: "cover", AssetID: wavID}); err == nil {
		t.Fatal("audio accepted as cover")
	}
	firstID := upWav.ResolvedMaterials[0].ID
	secondID := upWav.ResolvedMaterials[1].ID
	a, _ = s2.MutateMaterial("a", MaterialMutation{Op: "cover_if_missing", AssetID: firstID})
	a, _ = s2.MutateMaterial("a", MaterialMutation{Op: "cover_if_missing", AssetID: secondID})
	if a.Image == nil || a.Materials.CoverAssetID != firstID {
		t.Fatalf("cover_if_missing replaced existing: %+v", a)
	}
	_, _ = s2.MutateMaterial("b", MaterialMutation{Op: "link", AssetID: firstID, Description: "BG"})
	a, _ = s2.Update("a", ItemInput{Name: "A2", Content: "Keep2", Image: &Image{ImagePath: "stale.png"}})
	if a.Materials.CoverAssetID != firstID {
		t.Fatalf("text update altered cover: %+v", a)
	}
	_, _ = s2.MutateMaterial("a", MaterialMutation{Op: "remove", AssetID: firstID})
	if bNow, _ := s2.ReadAny("b"); bNow.ResolvedMaterials[0].Description != "BG" {
		t.Fatalf("shared link damaged: %+v", bNow)
	}
	for _, bad := range [][]byte{[]byte("invalid"), materialWAV()[:45]} {
		if _, err := s2.UploadMaterial(context.Background(), "a", "bad.png", bad); !errors.Is(err, ErrMaterialInvalid) {
			t.Fatalf("invalid accepted: %v", err)
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s2.UploadMaterial(canceled, "a", "c.png", materialImage(t, "png")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled upload: %v", err)
	}
	for _, badMat := range []string{`null`, `{}`, `{"entries":[{"asset_id":"missing"}]}`, `{"entries":[],"cover_asset_id":"missing"}`} {
		if _, err := DecodeCollection([]byte(`{"version":2,"items":[{"id":"h","name":"H","image":{"image_path":"o.png"},"materials":` + badMat + `}]}`)); err == nil {
			t.Fatalf("invalid materials accepted: %s", badMat)
		}
	}
}

func TestRemoteMaterialsValidationSharingAndLocalize(t *testing.T) {
	ctx := context.Background()
	s := NewStore(t.TempDir())
	_, _ = s.Create(ItemInput{ID: "a", Name: "a", Content: "Keep"})
	_, _ = s.Create(ItemInput{ID: "b", Name: "b"})
	const remote = "https://images.example.com/portrait?sig=1"
	a, err := s.RemoteMaterial(ctx, "a", MaterialMutation{Op: "remote", URL: remote, Name: "Portrait"})
	if err != nil {
		t.Fatal(err)
	}
	asset := a.ResolvedMaterials[0]
	_, _ = s.MutateMaterial("a", MaterialMutation{Op: "cover", AssetID: asset.ID})
	b, _ := s.MutateMaterial("b", MaterialMutation{Op: "link", AssetID: asset.ID, Name: "Cameo"})
	raw, _ := os.ReadFile(s.itemsPath())
	if paths, err := MaterialFilePaths(raw); err != nil || len(paths) != 0 {
		t.Fatalf("remote became file dep: %v %v", paths, err)
	}
	// URL replacement only changes selected item.
	a, err = s.RemoteMaterial(ctx, "a", MaterialMutation{Op: "remote", AssetID: asset.ID, URL: "https://images.example.com/new.png"})
	if err != nil || a.Image.ImageURL != "https://images.example.com/new.png" {
		t.Fatalf("url replace: %+v err=%v", a, err)
	}
	if bNow, _ := s.ReadAny("b"); !reflect.DeepEqual(b, bNow) {
		t.Fatal("shared item changed")
	}
	// Local copy preserves cover and keeps other item's remote ref intact.
	newID := a.ResolvedMaterials[0].ID
	a, err = s.SaveMaterial(ctx, "a", MaterialFile{Filename: "p.png", Data: materialImage(t, "png"), Source: asset.Source, ReplaceAssetID: newID})
	if err != nil || a.Materials.CoverAssetID != a.ResolvedMaterials[0].ID || a.ResolvedMaterials[0].Path == "" {
		t.Fatalf("localize: %+v err=%v", a, err)
	}
	if _, err := s.SaveMaterial(ctx, "a", MaterialFile{Filename: "late.png", Data: materialImage(t, "png"), Source: asset.Source, ReplaceAssetID: newID}); err == nil {
		t.Fatal("stale replacement succeeded")
	}

	// Download validates image bytes (even with misleading MIME), rejects audio/HTML/oversized/private/non-HTTPS.
	pngData := materialImage(t, "png")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/webp":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(materialImage(t, "webp"))
		case "/image":
			_, _ = w.Write(pngData)
		case "/large":
			w.Header().Set("Content-Length", "67108865")
		case "/audio":
			_, _ = w.Write(materialWAV())
		default:
			_, _ = w.Write([]byte("<html>no</html>"))
		}
	}))
	defer srv.Close()
	if got, err := downloadMaterial(ctx, srv.Client(), srv.URL+"/webp"); err != nil || !bytes.Equal(got, materialImage(t, "webp")) {
		t.Fatalf("webp download: %v", err)
	}
	for _, tc := range []struct {
		p    string
		want error
	}{{"/image", nil}, {"/large", ErrMaterialTooLarge}, {"/audio", ErrMaterialRemoteImage}, {"/page", ErrMaterialRemoteImage}} {
		if _, err := downloadMaterial(ctx, srv.Client(), srv.URL+tc.p); !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v want %v", tc.p, err, tc.want)
		}
	}
	if _, err := downloadMaterial(ctx, materialHTTPClient(), srv.URL+"/image"); !errors.Is(err, ErrMaterialDownload) {
		t.Fatalf("allowed private destination: %v", err)
	}
	for _, badURL := range []string{"http://example.com/a.png", "https://u:p@example.com/a.png", "file:///a.png", "javascript:alert(1)"} {
		if _, err := parseMaterialURL(badURL); !errors.Is(err, ErrMaterialURL) {
			t.Fatalf("accepted %q", badURL)
		}
	}
}
